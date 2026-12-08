// Package redact masks secrets and personal data in text that kubemon hands
// to AI agents (and through them to a model provider): log lines, event and
// container messages.
//
// It is a pattern list, best effort, not a guarantee: secrets in a custom
// format, base64 blobs or values split across lines are not caught.
package redact

import (
	"regexp"
	"strings"
)

// Redactor replaces matches with "[REDACTED]", or "[REDACTED:<kind>]" when
// Kinds is set, and counts them.
type Redactor struct {
	Off   bool // --no-redact: pass text through unchanged
	Kinds bool // name the kind of each redacted value
	Count int  // values redacted so far
}

type rule struct {
	kind string
	re   *regexp.Regexp
	// group is the submatch to replace; 0 is the whole match.
	group int
	// check, when set, must accept the match (Luhn for card numbers).
	check func(string) bool
}

var rules = []rule{
	// "Authorization: Bearer abc", "bearer abc"
	{kind: "token", re: regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+([A-Za-z0-9\-._~+/]{8,}=*)`), group: 1},
	// JWTs anywhere: three base64url parts, the first two JSON objects.
	{kind: "jwt", re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}`)},
	// scheme://user:pass@host: the password only.
	{kind: "password", re: regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s:/@]+:([^\s@/]+)@`), group: 1},
	// key=value / key: value / "key": "value" for secret-looking keys.
	{kind: "secret", re: regexp.MustCompile(`(?i)(?:password|passwd|pwd|secret|token|api[_-]?key|apikey|access[_-]?key|client[_-]?secret|private[_-]?key|aws_secret_access_key)["']?\s*[:=]\s*["']?([^\s"',;&}]{3,})`), group: 1},
	// AWS access key ids.
	{kind: "aws-key", re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	// E-mail addresses.
	{kind: "email", re: regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)},
	// Card-like numbers: 13 to 19 digits with optional spaces or dashes, Luhn-valid.
	{kind: "card", re: regexp.MustCompile(`\b\d(?:[ -]?\d){12,18}\b`), check: luhn},
}

// Redact returns s with every match masked.
func (r *Redactor) Redact(s string) string {
	if r == nil || r.Off || s == "" {
		return s
	}
	for _, ru := range rules {
		s = r.apply(ru, s)
	}
	return s
}

func (r *Redactor) mask(kind string) string {
	if r.Kinds {
		return "[REDACTED:" + kind + "]"
	}
	return "[REDACTED]"
}

func (r *Redactor) apply(ru rule, s string) string {
	locs := ru.re.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		start, end := loc[2*ru.group], loc[2*ru.group+1]
		if start < 0 {
			continue
		}
		v := s[start:end]
		if strings.HasPrefix(v, "[REDACTED") {
			continue // already masked by an earlier rule
		}
		if ru.check != nil && !ru.check(v) {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(r.mask(ru.kind))
		last = end
		r.Count++
	}
	b.WriteString(s[last:])
	return b.String()
}

// luhn reports whether the digits of s pass the Luhn checksum.
func luhn(s string) bool {
	sum, n := 0, 0
	for i := len(s) - 1; i >= 0; i-- {
		c := s[i]
		if c < '0' || c > '9' {
			continue
		}
		d := int(c - '0')
		if n%2 == 1 {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		n++
	}
	return n >= 13 && sum%10 == 0
}
