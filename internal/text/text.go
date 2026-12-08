// Package text holds helpers for untrusted text from the cluster: container
// logs, event and container messages.
package text

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Sanitize makes untrusted text (container logs, event and container
// messages) safe to print on a terminal: it drops escape sequences (CSI, OSC
// and other ESC forms) and C0/C1 control characters, expands tabs to four
// spaces and turns newlines into spaces.
func Sanitize(s string) string {
	clean := true
	for i := 0; i < len(s) && clean; i++ {
		clean = s[i] >= 0x20 && s[i] < 0x7f
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == 0x1b:
			i = skipEscape(s, i)
		case c == '\t':
			b.WriteString("    ")
			i++
		case c == '\n':
			b.WriteByte(' ')
			i++
		case c < 0x20 || c == 0x7f:
			i++
		case c < utf8.RuneSelf:
			b.WriteByte(c)
			i++
		default:
			r, n := utf8.DecodeRuneInString(s[i:])
			if r < 0x80 || r > 0x9f { // C1 controls (e.g. U+009B CSI) are dropped
				b.WriteRune(r) // invalid bytes become U+FFFD
			}
			i += n
		}
	}
	return b.String()
}

// skipEscape returns the index just past the escape sequence starting at s[i] (an ESC).
func skipEscape(s string, i int) int {
	i++
	if i >= len(s) {
		return i
	}
	switch s[i] {
	case '[': // CSI: parameter and intermediate bytes, then one final byte
		i++
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x3f {
			i++
		}
		if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
			i++
		}
		return i
	case ']', 'P', 'X', '^', '_': // OSC, DCS, SOS, PM, APC: a string ended by BEL or ST (ESC \)
		for i++; i < len(s); i++ {
			if s[i] == 0x07 {
				return i + 1
			}
			if s[i] == 0x1b {
				if i+1 < len(s) && s[i+1] == '\\' {
					return i + 2
				}
				return i // an unterminated string: let the next ESC start over
			}
		}
		return i
	default: // two-byte (or intermediate + final) sequences like ESC c, ESC ( B
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
			i++
		}
		if i < len(s) && s[i] >= 0x30 && s[i] <= 0x7e {
			i++
		}
		return i
	}
}

// Truncate cuts s to at most n runes. When it cuts, it adds
// "… (truncated, N chars)" with the full length, and reports true.
func Truncate(s string, n int) (string, bool) {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s, false
	}
	total := utf8.RuneCountInString(s)
	r := []rune(s)
	return strings.TrimRight(string(r[:n]), " ") + fmt.Sprintf("… (truncated, %d chars)", total), true
}
