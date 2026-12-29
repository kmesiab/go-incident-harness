package worker

import (
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

const id = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestExternalDescribesContainer(t *testing.T) {
	s := contract.WorkerSpec{WorkerSettings: contract.WorkerSettings{Container: "task", Shell: "/bin/bash"}}
	raw := `{"Id":"` + id + `","Image":"sha256:abc","State":{"Running":true},"Config":{"WorkingDir":"/app","User":""},` +
		`"HostConfig":{"NetworkMode":"proj_default"},"NetworkSettings":{"Networks":{"proj_default":{},"b":{}}}}`
	c, err := external(s, raw)
	if err != nil {
		t.Fatal(err)
	}
	if c.name != id || !c.external || c.spec.Workspace != "/app" {
		t.Fatalf("container %+v", c)
	}
	want := "Docker networks b, proj_default (managed outside the harness)"
	if c.network != want || !strings.Contains(c.imageProvenance, "image sha256:abc, user root (image default)") {
		t.Fatalf("network %q provenance %q", c.network, c.imageProvenance)
	}
	if err := c.Close(); err != nil || !c.closed.Load() {
		t.Fatalf("close %v", err)
	}
}

func TestExternalRefusesUnusableContainer(t *testing.T) {
	s := contract.WorkerSpec{WorkerSettings: contract.WorkerSettings{Container: "task", Shell: "/bin/bash"}}
	for name, raw := range map[string]string{
		"stopped":     `{"Id":"` + id + `","State":{"Running":false}}`,
		"bad workdir": `{"Id":"` + id + `","State":{"Running":true},"Config":{"WorkingDir":"app"}}`,
		"no id":       `{"State":{"Running":true}}`,
	} {
		if _, err := external(s, raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c, err := external(s, `{"Id":"`+id+`","State":{"Running":true},"HostConfig":{"NetworkMode":"none"},"NetworkSettings":{"Networks":{"none":{}}}}`)
	if err != nil || c.network != "no network (managed outside the harness)" || c.spec.Workspace != "/" {
		t.Fatalf("none network: %v %+v", err, c)
	}
}
