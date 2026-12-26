package contract

import (
	"net/url"
	"strings"
)

// ContainsHostSecret checks the literal and percent-decoded forms of a
// worker setting before provisioning. URI-escaped credentials must not
// carry the host-only model key into the worker.
func ContainsHostSecret(value, secret string) bool {
	if secret == "" {
		return false
	}
	if strings.Contains(value, secret) {
		return true
	}
	// Decode valid escapes individually: ordinary shell text can also
	// contain literal percent sequences (e.g. printf "%s").
	var decoded strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] == '%' && i+2 < len(value) {
			if part, err := url.PathUnescape(value[i : i+3]); err == nil {
				decoded.WriteString(part)
				i += 2
				continue
			}
		}
		decoded.WriteByte(value[i])
	}
	return strings.Contains(decoded.String(), secret)
}
