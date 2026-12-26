package config

import "testing"

func TestResolveRunRejectsEscapedHostKey(t *testing.T) {
	cfg, err := Load(fixture(t, valid+"credentials: {mongodb: {env: {MONGODB_URI: INCIDENT_URI}}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, uri string
		reject    bool
	}{
		{"literal", "mongodb://u:fixture/key@db/app", true},
		{"uppercase escape", "mongodb://u:fixture%2Fkey@db/app", true},
		{"lowercase escape", "mongodb://u:fixture%2fkey@db/app", true},
		{"ordinary scoped reference", "mongodb://u:worker%2Fkey@db/app", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, key, err := cfg.resolveRun(func(name string) (string, bool) {
				v, ok := map[string]string{"OPENAI_API_KEY": "fixture/key", "INCIDENT_URI": tc.uri}[name]
				return v, ok
			})
			if tc.reject {
				if err == nil || key != "" || len(w.Env) != 0 {
					t.Fatal("host credential was accepted or returned")
				}
			} else if err != nil || w.Env["MONGODB_URI"] != tc.uri || key != "fixture/key" {
				t.Fatalf("valid scoped credential rejected: %v", err)
			}
		})
	}
}
