package logs

import "testing"

func TestLevel(t *testing.T) {
	cases := map[string]string{
		`{"level":"error","msg":"x"}`:                  LevelError,
		`{"severity": "WARNING"}`:                      LevelWarn,
		`ts=1 level=info msg=ok`:                       LevelInfo,
		`level=error msg="db down"`:                    LevelError,
		`ERROR db: dial tcp 10.0.0.1:5432`:             LevelError,
		`fatal error: runtime: out of memory`:          LevelError,
		`WARN cache miss ratio 0.4`:                    LevelWarn,
		`GET /healthz 200 1ms`:                         LevelInfo,
		`POST /v1/orders 502 3012ms error="timeout"`:   LevelInfo,
		`panic: runtime error: index out of range [3]`: LevelError,
	}
	for in, want := range cases {
		if got := Level(in); got != want {
			t.Errorf("Level(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalize(t *testing.T) {
	a := Normalize("ERROR db: dial tcp 10.2.3.4:5432: connect: connection refused")
	b := Normalize("ERROR db: dial tcp 10.2.3.9:5432: connect: connection refused")
	if a != b || a != "ERROR db: dial tcp <ip>:<n>: connect: connection refused" {
		t.Errorf("got %q and %q", a, b)
	}
	if got := Normalize("POST /v1/orders 201 38ms order_id=ord_8KD2"); got != "POST /v<n>/orders <n> <n>ms order_id=<id>" {
		t.Errorf("got %q", got)
	}
	if got := Normalize("request 3f2a9c1d-1111-2222-3333-444455556666 took 12ms"); got != "request <id> took <n>ms" {
		t.Errorf("got %q", got)
	}
}
