package config

import "testing"

func TestCredentialIsolation(t *testing.T) {
	c, err := Load("../../harness.example.yaml")
	if err != nil || c.Agent.Endpoint != "https://openrouter.ai/api/v1/chat/completions" || c.Agent.APIKeyEnv != "OPENROUTER_API_KEY" {
		t.Fatalf("unexpected provider %q %q: %v", c.Agent.Endpoint, c.Agent.APIKeyEnv, err)
	}
	c.Credentials["mongodb"] = Credential{Env: map[string]string{"MONGODB_URI": "TEST_URI"}}
	t.Setenv(c.Agent.APIKeyEnv, "key/value")
	for _, v := range []string{"", "key/value", "%s key%2fvalue", "db\nOTHER=bad"} {
		t.Setenv("TEST_URI", v)
		if w, k, e := c.ResolveRun(); e == nil || k != "" || len(w.Env) != 0 {
			t.Fatal("accepted or returned unsafe credentials")
		}
	}
	t.Setenv("TEST_URI", "mongodb://worker/db")
	if w, _, e := c.ResolveRun(); e != nil || len(w.Env) != 1 || w.Env["MONGODB_URI"] != "mongodb://worker/db" || len(w.PublicEnvKeys) != 0 {
		t.Fatalf("worker credential isolation: %v", e)
	}
	c.Agent.Endpoint, c.Agent.APIKeyEnv = "https://example.invalid/chat", ""
	if c.validate() == nil {
		t.Fatal("custom endpoint inherited the OpenRouter key")
	}
}
