package config

import (
	"slices"
	"testing"
)

func TestResolveWorkerSpecClassifiesOnlyExplicitPublicMetadata(t *testing.T) {
	yamlText := valid + `credentials:
  aws:
    env:
      AWS_REGION: REGION
      AWS_ACCESS_KEY_ID: ACCESS_KEY
      AWS_SECRET_ACCESS_KEY: SECRET
  postgres:
    env:
      PGHOST: DB_HOST
      PGPORT: DB_PORT
      PGUSER: DB_USER
      PGPASSWORD: DB_SECRET
  mongodb:
    env:
      MONGODB_URI: MONGO_URI
  github:
    env:
      GH_TOKEN: GITHUB_CREDENTIAL
`
	c, err := Load(fixture(t, yamlText))
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{
		"REGION": "us-east-1", "ACCESS_KEY": "fixture-access-id", "SECRET": "fixture-secret",
		"DB_HOST": "db.internal", "DB_PORT": "1", "DB_USER": "postgres", "DB_SECRET": "private-password",
		"MONGO_URI": "mongodb://fixture:private@db.internal/data", "GITHUB_CREDENTIAL": "scoped-token",
	}
	w, err := c.ResolveWorkerSpec(func(ref string) (string, bool) {
		v, ok := values[ref]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(w.PublicEnvKeys)
	expected := []string{"AWS_REGION", "PGHOST", "PGPORT", "PGUSER"}
	if !slices.Equal(w.PublicEnvKeys, expected) || len(w.Env) != 9 {
		t.Fatalf("unexpected public metadata names or environment size: %v", w.PublicEnvKeys)
	}
}
