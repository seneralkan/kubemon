package agent

import (
	"fmt"

	"github.com/seneralkan/kubemon/internal/redact"
)

// redactionText is the header line that says whether text was masked.
func redactionText(r *redact.Redactor) string {
	if r == nil || r.Off {
		return "OFF (--no-redact)"
	}
	return fmt.Sprintf("on (%s)", plural(r.Count, "%d value redacted", "%d values redacted"))
}
