package engine

import "testing"

func TestRedactOnlySensitiveFields(t *testing.T) {
	r := newRedactor([]string{"host-key"}, map[string]string{"MONGODB_URI": "mongodb://u:a%3Ab@host/db"}, nil)
	for raw, want := range map[string]string{
		"host-key":                               "[REDACTED]",
		"password=foo rows=42":                   "password=[REDACTED] rows=42",
		`{"rows":1e2,"rows":773,"status":"ok"}`:  `{"rows":1e2,"rows":773,"status":"ok"}`,
		`{"p":"host-\u006bey","rows":1e2}`:       `{"p":"[REDACTED]","rows":1e2}`,
		`{"pass\u0077ord":{"inner":1},"rows":2}`: `{"pass\u0077ord":"[REDACTED]","rows":2}`,
		`{"log":"{\"secret\":\"unknown\"}"}`:     `{"log":"{\"secret\":\"[REDACTED]\"}"}`,
		"a%3ab %61:b a:b rows=1":                 "[REDACTED] [REDACTED] [REDACTED] rows=1",
	} {
		if got := r.text(raw); got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}
