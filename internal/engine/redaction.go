package engine

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	c "github.com/kmesiab/go-incident-harness/internal/contract"
)

const redacted = "[REDACTED]"
const key = `(?i)(?:api[_-]?key|password|passwd|secret|token|credential|authorization|private[_-]?key)`
const assign = `(?i)\b[\w-]*` + key + `[\w-]*\s*[:=]\s*`

var sensitive = regexp.MustCompile(key)
var uri = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/@?#\s"']*:([^/@?#\s"']+)@`)
var quoted = regexp.MustCompile(`(` + assign + `)(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*')`)
var field = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*(?:bearer|basic)\s+|` + assign + `)[^\s"'\x60,;]+`)
var private = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----|\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`)
var atom = regexp.MustCompile(`"(?:[^"\\]|\\.)*(?:"|$)|` + assign + `[\[{]|[\[{]|[\w.+-]+`)

type redactor struct {
	secrets   []string
	passwords []*regexp.Regexp
}

func newRedactor(host []string, env map[string]string, public []string) redactor {
	var r redactor
	secrets := slices.Clone(host)
	for k, v := range env {
		if slices.Contains(public, k) || v == "" {
			continue
		}
		secrets = append(secrets, v)
		if parts := uri.FindStringSubmatch(v); parts != nil {
			decoded, _ := url.PathUnescape(parts[2])
			password := cmp.Or(decoded, parts[2])
			// Match any mix of literal and percent-encoded bytes without rewriting other escapes.
			var pattern strings.Builder
			for _, ch := range password {
				encoded := strings.ReplaceAll(fmt.Sprintf("% X", string(ch)), " ", "%")
				fmt.Fprintf(&pattern, `(?:%s|(?i:%%%s))`, regexp.QuoteMeta(string(ch)), encoded)
			}
			if re, err := regexp.Compile(pattern.String()); err == nil {
				r.passwords = append(r.passwords, re)
			}
			secrets = append(secrets, password, parts[2])
		}
	}
	for _, v := range secrets {
		if strings.Contains(v, "'") {
			secrets = append(secrets, "'"+strings.ReplaceAll(v, "'", `'\''`)+"'")
		}
	}
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	for _, v := range secrets {
		if v != "" {
			encoded, _ := json.Marshal(v)
			r.secrets = append(r.secrets, string(encoded[1:len(encoded)-1]), v)
		}
	}
	r.secrets = slices.Compact(r.secrets)
	return r
}

func (r redactor) plain(s string) string {
	for _, v := range r.secrets {
		s = strings.ReplaceAll(s, v, redacted)
	}
	for _, re := range r.passwords {
		s = re.ReplaceAllString(s, redacted)
	}
	s = private.ReplaceAllString(s, redacted)
	if !strings.ContainsAny(s, "=:") {
		return s
	}
	s = quoted.ReplaceAllString(s, `${1}"[REDACTED]"`)
	s = field.ReplaceAllString(s, "${1}"+redacted)
	return uri.ReplaceAllString(s, "${1}"+redacted+"@")
}

// Consume one sensitive value, withholding the remainder if malformed.
func valueEnd(s string, i int) int {
	d := json.NewDecoder(strings.NewReader(s[i:]))
	if d.Decode(new(json.RawMessage)) != nil {
		return len(s)
	}
	return i + int(d.InputOffset())
}

// Splice only changed tokens to preserve duplicate keys, numeric precision
// and original escapes, including JSON fragments embedded in logs.
func (r redactor) text(s string) string {
	if !strings.ContainsAny(s, "{[\"") {
		return r.plain(s)
	}
	var out strings.Builder
	start := 0
	for _, span := range atom.FindAllStringIndex(s, -1) {
		i, end := span[0], span[1]
		if i < start {
			continue
		}
		token := s[i:end]
		replacement := []byte(`"[REDACTED]"`)
		switch {
		case token[0] == '"':
			open := len(token) == 1 || token[len(token)-1] != '"'
			if open {
				token += `"`
			}
			var decoded string
			if json.Unmarshal([]byte(token), &decoded) != nil {
				if !strings.Contains(token, `\u`) {
					continue
				}
			} else if rest := strings.TrimLeft(s[end:], " \t\r\n"); sensitive.MatchString(decoded) && strings.HasPrefix(rest, ":") {
				i = len(s) - len(strings.TrimLeft(rest[1:], " \t\r\n"))
				end = valueEnd(s, i)
			} else {
				clean := r.text(decoded)
				if clean == decoded {
					continue
				}
				replacement, _ = json.Marshal(clean)
			}
			if open {
				replacement = replacement[:len(replacement)-1]
			}
		case token == "{" || token == "[":
			n := slices.IndexFunc(r.secrets, func(v string) bool { return strings.HasPrefix(s[i:], v) && json.Valid([]byte(v)) })
			if n < 0 {
				continue
			}
			end = i + len(r.secrets[n])
		case strings.ContainsAny(token, "[{"):
			i = end - 1
			end = valueEnd(s, i)
			replacement = []byte(redacted)
		default:
			if i == 0 || !json.Valid([]byte(token)) || !strings.ContainsAny(s[i-1:i], " ,:[\t\n\r") {
				continue
			}
			clean := r.plain(token)
			if clean == token {
				continue
			}
			replacement, _ = json.Marshal(clean)
		}
		out.WriteString(r.plain(s[start:i]))
		out.Write(replacement)
		start = end
	}
	out.WriteString(r.plain(s[start:]))
	return out.String()
}

func (r redactor) metadata(m *c.RunMetadata) *c.RunMetadata {
	if m == nil {
		return nil
	}
	v := *m
	v.ModelID, v.ConfiguredImage = r.text(v.ModelID), r.text(v.ConfiguredImage)
	v.Repositories = slices.Clone(m.Repositories)
	for i, repo := range v.Repositories {
		v.Repositories[i].Name, v.Repositories[i].Revision = r.text(repo.Name), r.text(repo.Revision)
	}
	return &v
}

func (r redactor) inv(v c.Inventory) c.Inventory {
	clean := func(in map[string]string) map[string]string {
		out := map[string]string{}
		for k, x := range in {
			out[r.text(k)] = r.text(x)
		}
		return out
	}
	v.Tools, v.Revisions, v.RepositoryDescriptions = clean(v.Tools), clean(v.Revisions), clean(v.RepositoryDescriptions)
	v.Workspace = r.text(v.Workspace)
	v.Environment, v.Access = r.text(v.Environment), slices.Clone(v.Access)
	for i, x := range v.Access {
		v.Access[i] = r.text(x)
	}
	return v
}

func bounded(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	return strings.ToValidUTF8(s[:n], ""), true
}

func (r redactor) cleanResult(v *c.Result, n int) {
	if v.Truncated {
		v.Stdout, v.Stderr = "[output withheld: worker truncated stream before redaction; rerun a narrower query]", ""
	}
	a, b := false, false
	v.Stdout, a = bounded(r.text(v.Stdout), n)
	v.Stderr, b = bounded(r.text(v.Stderr), n-len(v.Stdout))
	v.Truncated = v.Truncated || a || b
	v.JobDirectory = r.text(v.JobDirectory)
}
