package redact

import (
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	cases := []struct {
		in, want string
		count    int
	}{
		{"Authorization: Bearer abcdef123456789", "Authorization: Bearer [REDACTED]", 1},
		{"got token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U ok",
			"got token [REDACTED] ok", 1},
		{"login failed password=hunter2 user=bob", "login failed password=[REDACTED] user=bob", 1},
		{`{"secret": "s3cr3t-value", "x": 1}`, `{"secret": "[REDACTED]", "x": 1}`, 1},
		{"api_key: 9f8e7d6c5b", "api_key: [REDACTED]", 1},
		{"key AKIAIOSFODNN7EXAMPLE used", "key [REDACTED] used", 1},
		{"aws_secret_access_key=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "aws_secret_access_key=[REDACTED]", 1},
		{"user jane.doe@example.com signed in", "user [REDACTED] signed in", 1},
		{"card 4111 1111 1111 1111 charged", "card [REDACTED] charged", 1},
		{"card 4111-1111-1111-1111 charged", "card [REDACTED] charged", 1},
		{"order 1234567890123 shipped", "order 1234567890123 shipped", 0}, // not Luhn-valid
		{"dial postgres://app:pa55word@db:5432/orders", "dial postgres://app:[REDACTED]@db:5432/orders", 1},
		{"GET /healthz 200 1ms", "GET /healthz 200 1ms", 0},
	}
	for _, c := range cases {
		r := &Redactor{}
		if got := r.Redact(c.in); got != c.want || r.Count != c.count {
			t.Errorf("Redact(%q) = %q (%d), want %q (%d)", c.in, got, r.Count, c.want, c.count)
		}
	}
}

func TestKindsAndOff(t *testing.T) {
	r := &Redactor{Kinds: true}
	if got := r.Redact("password=hunter2"); got != "password=[REDACTED:secret]" {
		t.Errorf("Kinds: %q", got)
	}
	off := &Redactor{Off: true}
	if got := off.Redact("password=hunter2"); got != "password=hunter2" || off.Count != 0 {
		t.Errorf("Off: %q", got)
	}
	var nilR *Redactor
	if got := nilR.Redact("x"); got != "x" {
		t.Errorf("nil: %q", got)
	}
}

func TestNoDoubleMask(t *testing.T) {
	r := &Redactor{}
	got := r.Redact("Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U")
	if strings.Count(got, "[REDACTED") != 1 {
		t.Errorf("got %q", got)
	}
}
