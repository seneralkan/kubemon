package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/text"
)

// MaxEventsDuration caps how long an -o events stream may run.
const MaxEventsDuration = 60 * time.Minute

// Stream event types besides the Change types.
const (
	EventStart     = "start"
	EventLogSpike  = "logspike"
	EventCoalesced = "coalesced"
	EventEnd       = "end"
)

// Events writes the -o events stream: one self-contained JSON object per
// line (NDJSON), rate limited. Raw log lines are never written.
type Events struct {
	Ctx Ctx
	W   io.Writer
	Now func() time.Time
	Lim *Limiter

	mu    sync.Mutex // writes
	limMu sync.Mutex // the limiter
}

// line writes {"v":1,"t":...,"type":...,"ctx":...,"ns":...,"workload":...,<kvs>}.
func (e *Events) line(typ, workload string, kvs []KV) {
	now := time.Now
	if e.Now != nil {
		now = e.Now
	}
	all := []KV{{"v", 1}, {"t", now().UTC().Format(time.RFC3339)}, {"type", typ}, {"ctx", e.Ctx.Context}, {"ns", e.Ctx.Namespace}}
	if workload != "" {
		all = append(all, KV{"workload", workload})
	}
	all = append(all, kvs...)
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	for _, kv := range all {
		if s, ok := kv.V.(string); ok && s == "" && kv.K != "ctx" {
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		b.Write(marshal(kv.K))
		b.WriteByte(':')
		b.Write(marshal(kv.V))
	}
	b.WriteString("}\n")
	e.mu.Lock()
	defer e.mu.Unlock()
	_, _ = e.W.Write(b.Bytes())
}

// marshal encodes v as JSON without escaping <, > and &, which agents read
// literally.
func marshal(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte("null")
	}
	return bytes.TrimRight(b.Bytes(), "\n")
}

// Start is always the first line.
func (e *Events) Start(workload string, maxDuration time.Duration) {
	e.line(EventStart, workload, []KV{
		{"cluster", e.Ctx.Cluster},
		{"redaction", redactionWord(e)},
		{"maxDuration", Duration(maxDuration)},
	})
}

func redactionWord(e *Events) string {
	if e.Ctx.Redact == nil || e.Ctx.Redact.Off {
		return "off"
	}
	return "on"
}

// Change writes a change unless the limiter suppresses it.
func (e *Events) Change(c Change) {
	key := c.Type + "\x00" + c.Workload + "\x00" + c.Pod
	status := ""
	if c.Type == ChangePod {
		for _, kv := range c.Data {
			if kv.K == "status" {
				status, _ = kv.V.(string)
			}
		}
	}
	extra, ok := e.allow(c.Type, key, status)
	if !ok {
		return
	}
	data := make([]KV, 0, len(c.Data)+1)
	for _, kv := range c.Data {
		if s, isStr := kv.V.(string); isStr {
			kv.V = e.Ctx.Redact.Redact(text.Sanitize(s))
			if len(kv.V.(string)) > 600 {
				kv.V, _ = text.Truncate(kv.V.(string), 300)
			}
		}
		data = append(data, kv)
	}
	e.line(c.Type, c.Workload, append(data, extra...))
}

// Spike writes a log-error spike.
func (e *Events) Spike(s Spike) {
	extra, ok := e.allow(EventLogSpike, EventLogSpike+"\x00"+s.Workload, "")
	if !ok {
		return
	}
	top, _ := text.Truncate(e.Ctx.Redact.Redact(text.Sanitize(s.Top)), maxGroupText)
	e.line(EventLogSpike, s.Workload, append([]KV{
		{"count", s.Count}, {"level", "ERROR"}, {"window", Duration(s.Window)}, {"pods", s.Pods}, {"top", top},
	}, extra...))
}

// Note writes a one-off informational line, e.g. logs not readable.
func (e *Events) Note(workload, msg string) {
	if _, ok := e.allow("note", "note\x00"+msg, ""); ok {
		e.line("note", workload, []KV{{"message", msg}})
	}
}

// End is always the last line.
func (e *Events) End(workload, outcome string, exit int, phase string, took time.Duration, help, code, msg string) {
	e.Flush()
	e.line(EventEnd, workload, []KV{
		{"outcome", outcome}, {"exit", exit}, {"phase", phase}, {"duration", Duration(took)},
		{"code", code}, {"error", msg}, {"help", help},
	})
}

func (e *Events) allow(typ, key, status string) ([]KV, bool) {
	if e.Lim == nil {
		return nil, true
	}
	now := time.Now()
	if e.Now != nil {
		now = e.Now()
	}
	e.limMu.Lock()
	c := e.Lim.coalesced(now)
	extra, ok := e.Lim.Allow(now, typ, key, status)
	e.limMu.Unlock()
	if c != nil {
		e.line(EventCoalesced, "", []KV{{"suppressed", c}})
	}
	return extra, ok
}

// Flush writes a pending coalesced line.
func (e *Events) Flush() {
	if e.Lim == nil {
		return
	}
	e.limMu.Lock()
	c := e.Lim.flush()
	e.limMu.Unlock()
	if c != nil {
		e.line(EventCoalesced, "", []KV{{"suppressed", c}})
	}
}

// Limiter keeps a stream from flooding an agent: at most one line per key
// every Interval, a pod's repeated status once per Repeat, and at most
// Budget lines a minute overall. Suppressed lines are counted and reported
// in one coalesced line a minute. Phase and end lines always pass.
type Limiter struct {
	Interval time.Duration // per key (0 = 10s)
	Repeat   time.Duration // same pod status again (0 = 60s)
	Budget   int           // lines per minute (0 = 30)

	last       map[string]time.Time
	lastStatus map[string]string
	repeats    map[string]int
	window     time.Time
	used       int
	suppressed map[string]int
	reported   time.Time
}

func (l *Limiter) init() {
	if l.last == nil {
		l.last, l.lastStatus, l.repeats, l.suppressed = map[string]time.Time{}, map[string]string{}, map[string]int{}, map[string]int{}
	}
}

// Allow decides whether a line of typ under key may be written now. For pod
// lines status is the pod status; a repeat carries "repeats".
func (l *Limiter) Allow(now time.Time, typ, key, status string) ([]KV, bool) {
	l.init()
	if l.reported.IsZero() {
		l.reported = now // the first coalesced line comes a minute in
	}
	if typ == ChangePhase || typ == EventEnd || typ == EventStart {
		l.count(now)
		return nil, true
	}
	if typ != ChangePod && typ != EventLogSpike && typ != "note" {
		// steps, revisions and analysis results are rare and each one
		// matters: only the overall budget applies.
		if now.Sub(l.window) >= time.Minute {
			l.window, l.used = now, 0
		}
		if l.used >= l.budget() {
			return l.suppress(typ)
		}
		l.used++
		return nil, true
	}
	interval := l.Interval
	if interval == 0 {
		interval = 10 * time.Second
	}
	repeat := l.Repeat
	if repeat == 0 {
		repeat = 60 * time.Second
	}
	budget := l.budget()
	var extra []KV
	if t, ok := l.last[key]; ok {
		if now.Sub(t) < interval {
			return l.suppress(typ)
		}
		if status != "" && l.lastStatus[key] == status {
			if now.Sub(t) < repeat {
				l.repeats[key]++
				return l.suppress(typ)
			}
			if n := l.repeats[key]; n > 0 {
				extra = []KV{{"repeats", n}}
			}
		}
	}
	if now.Sub(l.window) >= time.Minute {
		l.window, l.used = now, 0
	}
	if l.used >= budget {
		return l.suppress(typ)
	}
	l.used++
	l.last[key], l.lastStatus[key], l.repeats[key] = now, status, 0
	return extra, true
}

func (l *Limiter) budget() int {
	if l.Budget == 0 {
		return 30
	}
	return l.Budget
}

func (l *Limiter) count(now time.Time) {
	if now.Sub(l.window) >= time.Minute {
		l.window, l.used = now, 0
	}
	l.used++
}

func (l *Limiter) suppress(typ string) ([]KV, bool) {
	l.suppressed[typ]++
	return nil, false
}

// coalesced returns the suppressed counts once a minute.
func (l *Limiter) coalesced(now time.Time) map[string]int {
	l.init()
	if len(l.suppressed) == 0 || now.Sub(l.reported) < time.Minute {
		return nil
	}
	l.reported = now
	return l.flush()
}

func (l *Limiter) flush() map[string]int {
	if len(l.suppressed) == 0 {
		return nil
	}
	c := maps.Clone(l.suppressed)
	clear(l.suppressed)
	return c
}

// Spike is a burst of error lines from one workload's pods.
type Spike struct {
	Workload string
	Count    int
	Window   time.Duration
	Pods     int
	Top      string // most frequent normalized message
}

// SpikeDetector counts error-level log lines per workload in a sliding
// window and fires once when the count reaches Threshold, re-arming after
// it falls below half of it.
type SpikeDetector struct {
	Threshold int           // 0 = 50
	Window    time.Duration // 0 = 30s

	mu   sync.Mutex
	hits map[string][]hit
	off  map[string]bool // fired, waiting to re-arm
}

type hit struct {
	t   time.Time
	pod string
	msg string
}

// Observe counts a line and returns a spike when one fires.
func (s *SpikeDetector) Observe(now time.Time, workload string, l logs.Line) *Spike {
	threshold, window := s.Threshold, s.Window
	if threshold == 0 {
		threshold = 50
	}
	if window == 0 {
		window = 30 * time.Second
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hits == nil {
		s.hits, s.off = map[string][]hit{}, map[string]bool{}
	}
	hs := s.hits[workload]
	cut := 0
	for cut < len(hs) && now.Sub(hs[cut].t) > window {
		cut++
	}
	hs = hs[cut:]
	if !l.Err && logs.Level(l.Text) == logs.LevelError {
		hs = append(hs, hit{now, l.Pod, logs.Normalize(l.Text)})
	}
	s.hits[workload] = hs
	if s.off[workload] {
		if len(hs) < threshold/2 {
			s.off[workload] = false
		}
		return nil
	}
	if len(hs) < threshold {
		return nil
	}
	s.off[workload] = true
	pods := map[string]bool{}
	msgs := map[string]int{}
	for _, h := range hs {
		pods[h.pod] = true
		msgs[h.msg]++
	}
	keys := slices.Collect(maps.Keys(msgs))
	slices.SortFunc(keys, func(a, b string) int {
		if msgs[a] != msgs[b] {
			return msgs[b] - msgs[a]
		}
		if a < b {
			return -1
		}
		return 1
	})
	return &Spike{Workload: workload, Count: len(hs), Window: window, Pods: len(pods), Top: keys[0]}
}

// String is "120 ERROR in 30s".
func (s Spike) String() string { return fmt.Sprintf("%d ERROR in %s", s.Count, Duration(s.Window)) }
