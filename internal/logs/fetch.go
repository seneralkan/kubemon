package logs

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/seneralkan/kubemon/internal/model"
)

// FetchOptions configure a one-shot read of container logs.
type FetchOptions struct {
	Container string    // only this container; "" = all app containers
	Since     time.Time // read lines from here when the cursor does not say otherwise
	// TailLines keeps the last n lines per container (0 = no limit).
	TailLines int64
	// MaxBytes caps the bytes read over all containers (0 = 2 MiB).
	MaxBytes int64
}

// DefaultMaxBytes is the read cap of a Fetch.
const DefaultMaxBytes = 2 << 20

// Mark is where a container's log was read up to: the timestamp of the
// last line returned and how many returned lines carried exactly it.
type Mark struct {
	T time.Time `json:"t"`
	N int       `json:"n"`
}

// Cursor is an opaque resume point for Fetch: lines after it come back
// exactly once. It is bound to a context, namespace and target.
type Cursor struct {
	V      int             `json:"v"`
	Ctx    string          `json:"ctx"`
	NS     string          `json:"ns"`
	Target string          `json:"target"`
	At     time.Time       `json:"at"` // when it was made: containers not in C are read from here
	C      map[string]Mark `json:"c"`  // "pod/container" → mark
}

// Encode makes the cursor text an agent passes back with --after.
func (c Cursor) Encode() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeCursor parses Encode's output.
func DecodeCursor(s string) (Cursor, error) {
	var c Cursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil || c.V != 1 {
		return Cursor{}, fmt.Errorf("invalid cursor: pass the cursor value of a previous kubemon logs call")
	}
	return c, nil
}

// Fetch reads the logs of pods once, without following. With a cursor it
// returns only lines after it; the returned marks make the next cursor.
// Containers that restarted also get their previous instance's last lines
// (when there is no cursor), because that is where a crash is explained.
func Fetch(ctx context.Context, c kubernetes.Interface, namespace string, pods []model.Pod, o FetchOptions, cur *Cursor) ([]Line, map[string]Mark, error) {
	open := func(ctx context.Context, pod string, lo *corev1.PodLogOptions) (io.ReadCloser, error) {
		return c.CoreV1().Pods(namespace).GetLogs(pod, lo).Stream(ctx)
	}
	return fetch(ctx, open, pods, o, cur)
}

type target struct {
	pod string
	c   model.Container
}

func fetch(ctx context.Context, open openFunc, pods []model.Pod, o FetchOptions, cur *Cursor) ([]Line, map[string]Mark, error) {
	var targets []target
	for _, p := range pods {
		for _, c := range p.Containers {
			if c.Init || (o.Container != "" && c.Name != o.Container) {
				continue
			}
			targets = append(targets, target{p.Name, c})
		}
	}
	marks := map[string]Mark{}
	if len(targets) == 0 {
		return nil, marks, nil
	}
	budget := o.MaxBytes
	if budget <= 0 {
		budget = DefaultMaxBytes
	}
	per := max(budget/int64(len(targets)), 64<<10)

	var out []Line
	var firstErr error
	for _, t := range targets {
		key := t.pod + "/" + t.c.Name
		since := o.Since
		mark, marked := Mark{}, false
		if cur != nil {
			mark, marked = cur.C[key]
			since = cur.At
			if marked {
				since = mark.T
			}
		}

		if cur == nil && t.c.Last != nil && t.c.RestartCount > 0 {
			prev := &corev1.PodLogOptions{Container: t.c.Name, Previous: true, Timestamps: true, LimitBytes: &per}
			tail := int64(maxPrevious)
			prev.TailLines = &tail
			lines, err := read(ctx, open, t.pod, prev, time.Time{}, Mark{}, false)
			if err != nil && firstErr == nil && !apierrors.IsBadRequest(err) {
				firstErr = err
			}
			out = append(out, lines...)
		}

		lo := &corev1.PodLogOptions{Container: t.c.Name, Timestamps: true, LimitBytes: &per}
		if !since.IsZero() {
			// The API takes whole seconds; lines before since are dropped below.
			st := metav1.NewTime(since.Truncate(time.Second))
			lo.SinceTime = &st
		}
		if o.TailLines > 0 && cur == nil {
			n := o.TailLines
			lo.TailLines = &n
		}
		if t.c.State != "Running" && t.c.State != "Terminated" {
			if marked {
				marks[key] = mark
			}
			continue // waiting: no log yet
		}
		lines, err := read(ctx, open, t.pod, lo, since, mark, marked)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			if marked {
				marks[key] = mark
			}
			continue
		}
		out = append(out, lines...)
		next := mark
		for _, l := range lines {
			switch {
			case l.Time.Equal(next.T):
				next.N++
			case l.Time.After(next.T):
				next = Mark{T: l.Time, N: 1}
			}
		}
		if !next.T.IsZero() {
			marks[key] = next
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	if len(out) == 0 && firstErr != nil {
		return nil, marks, firstErr
	}
	return out, marks, nil
}

// maxPrevious is how many lines of a crashed instance are read.
const maxPrevious = 50

// read returns the lines of one request. Lines before since are dropped;
// with a mark, so are lines at exactly mark.T up to mark.N of them, which
// the previous call already returned.
func read(ctx context.Context, open openFunc, pod string, lo *corev1.PodLogOptions, since time.Time, mark Mark, marked bool) ([]Line, error) {
	rc, err := open(ctx, pod, lo)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	var out []Line
	equal := 0
	r := bufio.NewReader(rc)
	for {
		s, rerr := r.ReadString('\n')
		if s != "" {
			t, text, ok := parseLine(s)
			keep := true
			if ok {
				switch {
				case marked && t.Before(mark.T):
					keep = false
				case marked && t.Equal(mark.T):
					equal++
					keep = equal > mark.N
				case !marked && !since.IsZero() && t.Before(since):
					keep = false
				}
			}
			if keep {
				out = append(out, Line{Time: t, Pod: pod, Container: lo.Container, Text: text, Previous: lo.Previous})
			}
		}
		if rerr != nil {
			return out, nil
		}
	}
}
