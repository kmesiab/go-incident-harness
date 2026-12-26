package engine

import (
	"encoding/json"
	"io"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

const redacted = "[REDACTED]"

type redactor struct {
	secrets          []string
	uriPasswords     []string
	compositeSecrets []string
}

var sensitiveKey = regexp.MustCompile(`(?i)(api[_-]?key|password|passwd|secret|token|credential|authorization|private[_-]?key)`)

// Match key/value fragments in non-JSON output as well.
// Match complete quoted fragments or a final unterminated fragment.
var jsonStringFragment = regexp.MustCompile(`"(?:[^"\\]|\\.)*(?:"|$)`)
var jsonSecret = regexp.MustCompile(`(?i)("(?:[a-z0-9_-]*(?:api[_-]?key|password|passwd|secret|token|credential|authorization|private[_-]?key)[a-z0-9_-]*)"\s*:\s*)"(?:[^"\\]|\\.)*"`)
var quotedSecret = regexp.MustCompile(`(?i)(\b[a-z0-9_-]*(?:api[_-]?key|password|passwd|secret|token|credential|authorization|private[_-]?key)[a-z0-9_-]*\s*[:=]\s*)(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*')`)
var jsonAssignmentPrefix = regexp.MustCompile(`(?i)\b[a-z0-9_-]*(?:api[_-]?key|password|passwd|secret|token|credential|authorization|private[_-]?key)[a-z0-9_-]*\s*[:=]\s*$`)
var keyPattern = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*(?:bearer|basic)\s+|\b[a-z0-9_-]*(?:api[_-]?key|password|passwd|secret|token|credential|private[_-]?key)[a-z0-9_-]*\s*[:=]\s*)[^\s"'\x60,;]+`)
var awsKey = regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`)
var privateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)
var uriCredentials = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/@?#\s"']*:[^/@?#\s"']+@`)

func newRedactor(secrets []string, env map[string]string, publicEnvKeys []string) redactor {
	r := redactor{}
	for _, v := range secrets {
		if v != "" {
			r.secrets = append(r.secrets, v)
		}
	}
	public := make(map[string]bool, len(publicEnvKeys))
	for _, key := range publicEnvKeys {
		public[key] = true
	}
	for key, v := range env {
		if v != "" && !public[key] {
			r.secrets = append(r.secrets, v)
			passwords := databaseURIPasswords(v)
			r.secrets = append(r.secrets, passwords...)
			if len(passwords) > 0 {
				r.uriPasswords = append(r.uriPasswords, passwords[len(passwords)-1])
			}
		}
	}
	// Shell variable listings use concatenated single-quoted fragments
	// for embedded quotes. Register the complete known representation
	// before generic assignment matching can mask only its first fragment.
	for _, secret := range r.secrets {
		if strings.ContainsRune(secret, '\'') {
			r.secrets = append(r.secrets, "'"+strings.ReplaceAll(secret, "'", `'\''`)+"'")
		}
	}
	sort.Slice(r.secrets, func(i, j int) bool { return len(r.secrets[i]) > len(r.secrets[j]) })
	sort.Slice(r.uriPasswords, func(i, j int) bool { return len(r.uriPasswords[i]) > len(r.uriPasswords[j]) })
	// A configured credential may itself be a JSON object or array. Identify
	// complete values once so the structured walk can mask an exact nested
	// occurrence without replacing its individual keys or numbers.
	for _, secret := range r.secrets {
		value := strings.TrimSpace(secret)
		if len(value) > 0 && (value[0] == '{' || value[0] == '[') && json.Valid([]byte(value)) {
			r.compositeSecrets = append(r.compositeSecrets, value)
		}
	}
	return r
}

// databaseURIPasswords extracts password variants from a configured connection
// URI. The hostname is irrelevant, and MongoDB permits multiple hosts (including
// multiple IP literals), so parse only the escaped userinfo within its authority.
func databaseURIPasswords(value string) []string {
	scheme, authority, ok := strings.Cut(value, "://")
	if !ok {
		return nil
	}
	switch strings.ToLower(scheme) {
	case "mongodb", "mongodb+srv", "postgres", "postgresql":
	default:
		return nil
	}
	if end := strings.IndexAny(authority, "/?#"); end >= 0 {
		authority = authority[:end]
	}
	at := strings.LastIndexByte(authority, '@')
	if at < 0 {
		return nil
	}
	_, encoded, ok := strings.Cut(authority[:at], ":")
	if !ok || encoded == "" {
		return nil
	}
	decoded, err := url.PathUnescape(encoded)
	if err != nil || decoded == encoded {
		return []string{encoded}
	}
	return []string{encoded, decoded}
}

// redactPercentPassword finds a known URI password in percent-decoded
// text, replacing its original span without changing unrelated URI escapes.
func redactPercentPassword(s, password string) string {
	if !strings.ContainsRune(s, '%') {
		return s
	}
	var decoded strings.Builder
	positions := make([]int, 0, len(s)+1)
	for i := 0; i < len(s); {
		positions = append(positions, i)
		if s[i] == '%' && i+2 < len(s) {
			if b, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				decoded.WriteByte(byte(b))
				i += 3
				continue
			}
		}
		decoded.WriteByte(s[i])
		i++
	}
	positions = append(positions, len(s))
	var out strings.Builder
	start := 0
	for {
		offset := strings.Index(decoded.String()[start:], password)
		if offset < 0 {
			break
		}
		index := start + offset
		out.WriteString(s[positions[start]:positions[index]])
		out.WriteString(redacted)
		start = index + len(password)
	}
	if start == 0 {
		return s
	}
	out.WriteString(s[positions[start]:])
	return out.String()
}

// crossingSecret finds configured credentials interrupted by a JSON/plain
// boundary. Redact the entire intersecting JSON span rather than leave a
// portion of the credential exposed or splice an invalid JSON fragment.
func (r redactor) crossingSecret(s string, start, begin, end int) (int, int, bool) {
	lo, hi := begin, end
	covered := false
	for _, secret := range r.secrets {
		for _, boundary := range []int{begin, end} {
			left := max(start, boundary-len(secret)+1)
			right := min(len(s), boundary+len(secret)-1)
			if offset := strings.Index(s[left:right], secret); offset >= 0 {
				at := left + offset
				lo, hi = min(lo, at), max(hi, at+len(secret))
				covered = true
			}
		}
	}
	return lo, hi, covered
}

func (r redactor) text(s string) string {
	// Decode a complete quoted JSON value even when there is no object/array.
	if trimmed := strings.TrimSpace(s); strings.HasPrefix(trimmed, `"`) && json.Valid([]byte(trimmed)) {
		return r.jsonText(s)
	}
	if !strings.ContainsAny(s, "{[") {
		return r.plain(s)
	}
	// Logs may embed complete JSON objects or arrays in non-JSON text.
	// Redact each original span once, never run raw-text patterns over
	// serialized structured output.
	var out strings.Builder
	start, scan := 0, 0
	// Plain-text quoted assignments can themselves contain JSON. Such a
	// credential must be redacted as a whole before scanning its contents.
	quoted := quotedSecret.FindAllStringIndex(s, -1)
	quoteIndex := 0
	for scan < len(s) {
		offset := strings.IndexAny(s[scan:], "{[")
		if offset < 0 {
			break
		}
		i := scan + offset
		for quoteIndex < len(quoted) && (quoted[quoteIndex][0] < start || quoted[quoteIndex][1] <= i) {
			quoteIndex++
		}
		if quoteIndex < len(quoted) && quoted[quoteIndex][0] < i {
			scan = quoted[quoteIndex][1]
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(s[i:]))
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			// Skip malformed prefixes already consumed by the JSON scanner.
			// Leave these bytes in the adjacent plain-text span for redaction.
			scan = i + 1
			if syntax, ok := err.(*json.SyntaxError); ok && syntax.Offset > 1 {
				scan = i + int(syntax.Offset) - 1
			} else if err == io.ErrUnexpectedEOF {
				// No complete value at this point. Avoid retrying every
				// character of an unterminated document.
				break
			}
			continue
		}
		end := i + int(decoder.InputOffset())
		if lo, hi, covered := r.crossingSecret(s, start, i, end); covered {
			out.WriteString(r.plain(s[start:lo]))
			out.WriteString(redacted)
			start, scan = hi, hi
			continue
		}
		out.WriteString(r.plain(s[start:i]))
		if jsonAssignmentPrefix.MatchString(s[start:i]) {
			out.WriteString(redacted)
		} else {
			out.WriteString(r.jsonText(string(raw)))
		}
		start = end
		scan = start
	}
	if start == 0 {
		return r.plain(s)
	}
	out.WriteString(r.plain(s[start:]))
	return out.String()
}

func (r redactor) plain(s string) string {
	// A malformed or incomplete JSON container may leave valid escaped
	// string fragments in a plain span. Decode those fragments before the
	// literal pass, preserving their spelling when no credential matches.
	if strings.Contains(s, `\u`) {
		s = jsonStringFragment.ReplaceAllStringFunc(s, func(fragment string) string {
			if !strings.Contains(fragment, `\u`) {
				return fragment
			}
			closed := strings.HasSuffix(fragment, `"`)
			candidate := fragment
			if !closed {
				candidate += `"`
			}
			var value string
			if json.Unmarshal([]byte(candidate), &value) != nil {
				// An undecodable escaped fragment cannot be checked safely.
				return `"` + redacted + `"`
			}
			clean := r.text(value)
			if clean == value {
				return fragment
			}
			encoded, _ := json.Marshal(clean)
			if !closed {
				encoded = encoded[:len(encoded)-1]
			}
			return string(encoded)
		})
	}
	// Match literal and JSON-escaped forms in non-JSON command output.
	for _, secret := range r.secrets {
		raw, _ := json.Marshal(secret)
		s = strings.ReplaceAll(s, string(raw[1:len(raw)-1]), redacted)
		s = strings.ReplaceAll(s, secret, redacted)
	}
	for _, password := range r.uriPasswords {
		s = redactPercentPassword(s, password)
	}
	s = jsonSecret.ReplaceAllString(s, `${1}"`+redacted+`"`)
	s = quotedSecret.ReplaceAllString(s, `${1}"`+redacted+`"`)
	s = keyPattern.ReplaceAllString(s, "${1}"+redacted)
	s = awsKey.ReplaceAllString(s, redacted)
	s = privateKey.ReplaceAllString(s, redacted)
	return uriCredentials.ReplaceAllString(s, "${1}"+redacted+"@")
}

// jsonText preserves the spelling/order of untouched JSON, including repeated
// keys and numbers. Decode each string and inspect sensitive object keys before
// redacting their values. Only changed spans are re-encoded.
func (r redactor) jsonText(s string) string {
	trimmed := strings.TrimSpace(s)
	for _, secret := range r.secrets {
		if trimmed == secret {
			return strings.Replace(s, secret, `"[REDACTED]"`, 1)
		}
	}
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var out strings.Builder
	last := 0
	replace := func(start, end int, value string) {
		out.WriteString(s[last:start])
		encoded, _ := json.Marshal(value)
		out.Write(encoded)
		last = end
	}
	startOf := func(offset int) int {
		for offset < len(s) && strings.ContainsRune(" \t\r\n,:", rune(s[offset])) {
			offset++
		}
		return offset
	}
	cleanString := func(start, end int, value string) {
		if clean := r.text(value); clean != value {
			replace(start, end, clean)
		}
	}
	var walk func()
	walk = func() {
		start := startOf(int(d.InputOffset()))
		if s[start] == '{' || s[start] == '[' {
			for _, secret := range r.compositeSecrets {
				if strings.HasPrefix(s[start:], secret) {
					// A complete composite can end only at its matching
					// delimiter. Consume exactly that value in the decoder.
					var hidden json.RawMessage
					_ = d.Decode(&hidden)
					replace(start, int(d.InputOffset()), redacted)
					return
				}
			}
		}
		token, _ := d.Token() // The input is already validated JSON.
		switch value := token.(type) {
		case string:
			cleanString(start, int(d.InputOffset()), value)
		case json.Number, bool, nil:
			end := int(d.InputOffset())
			if clean := r.plain(s[start:end]); clean != s[start:end] {
				replace(start, end, clean)
			}
		case json.Delim:
			switch value {
			case '{':
				for d.More() {
					keyStart := startOf(int(d.InputOffset()))
					key, _ := d.Token()
					name := key.(string)
					cleanString(keyStart, int(d.InputOffset()), name)
					if sensitiveKey.MatchString(name) {
						valueStart := startOf(int(d.InputOffset()))
						var hidden json.RawMessage
						_ = d.Decode(&hidden)
						replace(valueStart, int(d.InputOffset()), redacted)
					} else {
						walk()
					}
				}
				_, _ = d.Token()
			case '[':
				for d.More() {
					walk()
				}
				_, _ = d.Token()
			}
		}
	}
	walk()
	out.WriteString(s[last:])
	return out.String()
}

// metadata copies and redacts caller-supplied launch descriptions. The
// instructions digest and numeric limits are generated provenance, not text.
func (r redactor) metadata(v contract.RunMetadata) contract.RunMetadata {
	v.ModelID = r.text(v.ModelID)
	v.ConfiguredImage = r.text(v.ConfiguredImage)
	if v.Repositories != nil {
		v.Repositories = append([]contract.ConfiguredRevision(nil), v.Repositories...)
		for i := range v.Repositories {
			v.Repositories[i].Name = r.text(v.Repositories[i].Name)
			v.Repositories[i].Revision = r.text(v.Repositories[i].Revision)
		}
	}
	return v
}
func (r redactor) inv(v contract.Inventory) contract.Inventory {
	out := contract.Inventory{Environment: r.text(v.Environment), Tools: map[string]string{}, Revisions: map[string]string{}}
	for k, x := range v.Tools {
		out.Tools[r.text(k)] = r.text(x)
	}
	for k, x := range v.Revisions {
		out.Revisions[r.text(k)] = r.text(x)
	}
	if len(v.RepositoryDescriptions) > 0 {
		out.RepositoryDescriptions = make(map[string]string, len(v.RepositoryDescriptions))
		for k, x := range v.RepositoryDescriptions {
			out.RepositoryDescriptions[r.text(k)] = r.text(x)
		}
	}
	for _, x := range v.Access {
		out.Access = append(out.Access, r.text(x))
	}
	return out
}
func bounded(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	// Invalid UTF-8 is not meaningful to the model or JSON durable record.
	return strings.ToValidUTF8(s[:n], ""), true
}

// result protects captured output before it enters either the event store or history.
func (r redactor) result(result contract.Result, limit int) contract.Result {
	// A worker-side byte cap may have split a secret before redaction.
	if result.Truncated {
		result.Stdout = "[output withheld: worker truncated stream before redaction; rerun a narrower query]"
		result.Stderr = ""
	} else {
		result.Stdout = r.text(result.Stdout)
		result.Stderr = r.text(result.Stderr)
	}
	var a, b bool
	result.Stdout, a = bounded(result.Stdout, limit)
	result.Stderr, b = bounded(result.Stderr, limit-len(result.Stdout))
	result.Truncated = result.Truncated || a || b
	result.JobDirectory = r.text(result.JobDirectory)
	return result
}
