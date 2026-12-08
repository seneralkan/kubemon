package logs

import (
	"regexp"
	"strings"
)

// Log levels Level detects.
const (
	LevelError = "error"
	LevelWarn  = "warn"
	LevelInfo  = ""
)

var (
	jsonLevel = regexp.MustCompile(`(?i)"(?:level|severity|lvl)"\s*:\s*"([a-z]+)"`)
	kvLevel   = regexp.MustCompile(`(?i)\b(?:level|severity|lvl)=([a-z]+)`)
	errWord   = regexp.MustCompile(`\b(?:ERROR|FATAL|PANIC|CRITICAL|ERR|Exception|Traceback)\b|(?:^|\s)(?:Error|panic|fatal error):`)
	warnWord  = regexp.MustCompile(`\b(?:WARN|WARNING)\b`)
)

// Level guesses a line's level from a JSON or logfmt level field, else
// from ERROR/WARN-like words.
func Level(text string) string {
	if m := jsonLevel.FindStringSubmatch(text); m != nil {
		return levelName(m[1])
	}
	if m := kvLevel.FindStringSubmatch(text); m != nil {
		return levelName(m[1])
	}
	switch {
	case errWord.MatchString(text):
		return LevelError
	case warnWord.MatchString(text):
		return LevelWarn
	}
	return LevelInfo
}

func levelName(s string) string {
	switch strings.ToLower(s) {
	case "error", "err", "fatal", "panic", "critical", "crit", "alert", "emerg", "emergency", "dpanic":
		return LevelError
	case "warn", "warning":
		return LevelWarn
	}
	return LevelInfo
}

var normalizers = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?`), "<ts>"},
	{regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`), "<id>"},
	{regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`), "<ip>"},
	{regexp.MustCompile(`(?i)\b(?:[0-9a-f]*\d[0-9a-f]*[a-f][0-9a-f]*|[0-9a-f]*[a-f][0-9a-f]*\d[0-9a-f]*)\b`), "<id>"},
	{regexp.MustCompile(`\b[A-Za-z]+_[A-Za-z0-9]{3,}\b`), "<id>"},
	{regexp.MustCompile(`\d+(?:\.\d+)?`), "<n>"},
}

// Normalize masks the parts of a line that vary between otherwise equal
// lines (timestamps, ids, IPs, numbers), so repeats can be grouped.
func Normalize(text string) string {
	for _, n := range normalizers {
		text = n.re.ReplaceAllString(text, n.with)
	}
	return text
}
