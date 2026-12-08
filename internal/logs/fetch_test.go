package logs

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/seneralkan/kubemon/internal/model"
)

// fakeLog serves timestamped lines per pod, honoring SinceTime at second
// precision like the API server does.
type fakeLog struct {
	mu    sync.Mutex
	lines map[string][]string // pod → "RFC3339Nano text"
	reqs  []corev1.PodLogOptions
}

func (f *fakeLog) open(_ context.Context, pod string, o *corev1.PodLogOptions) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, *o)
	var b strings.Builder
	for _, l := range f.lines[pod] {
		ts, _, _ := strings.Cut(l, " ")
		t, _ := time.Parse(time.RFC3339Nano, ts)
		if o.SinceTime != nil && t.Before(o.SinceTime.Time) {
			continue
		}
		b.WriteString(l + "\n")
	}
	return io.NopCloser(strings.NewReader(b.String())), nil
}

func runningPod(name string) model.Pod {
	return model.Pod{Name: name, Containers: []model.Container{{Name: "app", State: "Running"}}}
}

func TestCursorReturnsEveryLineOnce(t *testing.T) {
	base := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	same := base.Add(2*time.Second + 500*time.Millisecond).Format(time.RFC3339Nano)
	f := &fakeLog{lines: map[string][]string{"a": {
		base.Add(time.Second).Format(time.RFC3339Nano) + " one",
		same + " two",
		same + " three",
	}}}
	since := base
	lines, marks, err := fetch(context.Background(), f.open, []model.Pod{runningPod("a")}, FetchOptions{Since: since}, nil)
	if err != nil || len(lines) != 3 {
		t.Fatalf("first call: %d lines, %v", len(lines), err)
	}
	// Two lines share a timestamp; the first call saw only one of them... and
	// a third arrives with the same timestamp before the next call.
	f.lines["a"] = append(f.lines["a"], same+" four", base.Add(4*time.Second).Format(time.RFC3339Nano)+" five")
	cur := &Cursor{V: 1, At: base.Add(3 * time.Second), C: marks}
	lines, marks, err = fetch(context.Background(), f.open, []model.Pod{runningPod("a"), runningPod("b")}, FetchOptions{}, cur)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range lines {
		got = append(got, l.Text)
	}
	if strings.Join(got, ",") != "four,five" {
		t.Errorf("second call = %v, want four,five", got)
	}
	if m := marks["a/app"]; m.N != 1 || !m.T.Equal(base.Add(4*time.Second)) {
		t.Errorf("mark = %+v", m)
	}
	last := f.reqs[len(f.reqs)-2] // pod a's request
	if st := last.SinceTime.Time; !st.Equal(st.Truncate(time.Second)) {
		t.Errorf("sinceTime %v is not whole seconds", st)
	}

	// A third call with nothing new returns nothing and keeps the mark.
	cur = &Cursor{V: 1, At: base.Add(5 * time.Second), C: marks}
	lines, marks, _ = fetch(context.Background(), f.open, []model.Pod{runningPod("a")}, FetchOptions{}, cur)
	if len(lines) != 0 || marks["a/app"].N != 1 {
		t.Errorf("third call: %d lines, mark %+v", len(lines), marks["a/app"])
	}
}

func TestCursorEncoding(t *testing.T) {
	c := Cursor{V: 1, Ctx: "kind-x", NS: "ns", Target: "ro/a", At: time.Unix(10, 0).UTC(), C: map[string]Mark{"p/app": {T: time.Unix(9, 5).UTC(), N: 2}}}
	got, err := DecodeCursor(c.Encode())
	if err != nil || got.Ctx != "kind-x" || got.C["p/app"].N != 2 {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if _, err := DecodeCursor("garbage!"); err == nil {
		t.Error("garbage cursor accepted")
	}
}

func TestPreviousInstance(t *testing.T) {
	base := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	f := &fakeLog{lines: map[string][]string{"a": {base.Format(time.RFC3339Nano) + " fatal: out of memory"}}}
	p := runningPod("a")
	p.Containers[0].RestartCount = 1
	p.Containers[0].Last = &model.Termination{Reason: "OOMKilled", ExitCode: 137}
	lines, _, _ := fetch(context.Background(), f.open, []model.Pod{p}, FetchOptions{}, nil)
	if len(lines) != 2 || !lines[0].Previous {
		t.Fatalf("lines = %+v", lines)
	}
}
