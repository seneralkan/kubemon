package toon

import (
	"reflect"
	"testing"

	ref "github.com/toon-format/toon-go"
)

// Decode is the reference decoder's view of s, as plain maps and slices.
func Decode(t *testing.T, s string) map[string]any {
	t.Helper()
	v, err := ref.DecodeString(s, ref.WithStrictMode(true))
	if err != nil {
		t.Fatalf("reference decoder rejects:\n%s\nerror: %v", s, err)
	}
	m, ok := plain(v).(map[string]any)
	if !ok {
		t.Fatalf("decoded %T, want an object", v)
	}
	return m
}

// plain turns the reference decoder's ordered objects into maps.
func plain(v any) any {
	switch x := v.(type) {
	case ref.Object:
		m := map[string]any{}
		for _, f := range x.Fields {
			m[f.Key] = plain(f.Value)
		}
		return m
	case map[string]any:
		m := map[string]any{}
		for k, e := range x {
			m[k] = plain(e)
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = plain(e)
		}
		return out
	}
	return v
}

func TestQuotingRoundTrips(t *testing.T) {
	values := []string{
		"", " lead", "trail ", "a,b", "k: v", `say "hi"`, `back\slash`, "-dash", "-",
		"007", "6d8f9c5b7", "1e5", "42", "3.14", "true", "false", "null",
		"step 2/5 · 20%", "line\nbreak", "tab\there", "[x]", "{y}", "pipe|", "ok", "ro/checkout",
		"12:04:31.207", "Back-off restarting failed container",
	}
	for _, v := range values {
		d := New().Field("v", v).Table("t", []string{"a", "b"}, [][]any{{v, "x"}}).List("l", []string{v})
		got := Decode(t, d.String())
		if got["v"] != v {
			t.Errorf("field %q decoded as %#v", v, got["v"])
		}
		row := got["t"].([]any)[0].(map[string]any)
		if row["a"] != v {
			t.Errorf("table cell %q decoded as %#v", v, row["a"])
		}
		if l := got["l"].([]any); l[0] != v {
			t.Errorf("list item %q decoded as %#v", v, l[0])
		}
	}
}

func TestDocument(t *testing.T) {
	d := New().
		Field("workload", "ro/checkout").
		Field("releasing", true).
		Field("restarts", 3).
		Field("ratio", 0.5).
		Field("none", nil).
		Object("nested", New().Field("a", "b")).
		Table("pods", []string{"pod", "status", "restarts"}, [][]any{
			{"checkout-x", "CrashLoopBackOff", 3},
			{"checkout-y", "Running", 0},
		}).
		Table("empty", []string{"a"}, nil).
		List("help", []string{"Run `kubemon rollout x -n y -o toon`", "Run `kubemon -n y`"})
	want := `workload: ro/checkout
releasing: true
restarts: 3
ratio: 0.5
none: null
nested:
  a: b
pods[2]{pod,status,restarts}:
  checkout-x,CrashLoopBackOff,3
  checkout-y,Running,0
empty[0]:
help[2]:
  - Run ` + "`kubemon rollout x -n y -o toon`" + `
  - Run ` + "`kubemon -n y`" + `
`
	if got := d.String(); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	got := Decode(t, d.String())
	wantDecoded := map[string]any{
		"workload":  "ro/checkout",
		"releasing": true,
		"restarts":  float64(3),
		"ratio":     0.5,
		"none":      nil,
		"nested":    map[string]any{"a": "b"},
		"pods": []any{
			map[string]any{"pod": "checkout-x", "status": "CrashLoopBackOff", "restarts": float64(3)},
			map[string]any{"pod": "checkout-y", "status": "Running", "restarts": float64(0)},
		},
		"empty": []any{},
		"help":  []any{"Run `kubemon rollout x -n y -o toon`", "Run `kubemon -n y`"},
	}
	if !reflect.DeepEqual(normalize(got), normalize(wantDecoded)) {
		t.Errorf("decoded %#v\nwant %#v", got, wantDecoded)
	}
}

// normalize makes numbers comparable whatever type the decoder picked.
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		m := map[string]any{}
		for k, e := range x {
			m[k] = normalize(e)
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normalize(e)
		}
		return out
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case float32:
		return float64(x)
	}
	return v
}

func TestKeys(t *testing.T) {
	if got := Key("a.b_c1"); got != "a.b_c1" {
		t.Errorf("Key = %s", got)
	}
	if got := Key("pod/container"); got != `"pod/container"` {
		t.Errorf("Key = %s", got)
	}
	Decode(t, New().Field("pod/container", "x").String())
}
