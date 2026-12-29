package contract

import "testing"

func TestExternalContainerSpec(t *testing.T) {
	base := WorkerSpec{WorkerSettings: WorkerSettings{Container: "abc_main-1", Shell: "/bin/bash"}}
	if err := ValidateWorkerSpec(DefaultWorkerSpec(base)); err != nil {
		t.Fatal(err)
	}
	if d := DefaultWorkerSpec(base); d.User != "" || d.Network != "" || d.MaxOutputBytes != DefaultOutputBytes {
		t.Fatalf("defaults applied to external container: %+v", d)
	}
	for name, change := range map[string]func(*WorkerSpec){
		"image":       func(s *WorkerSpec) { s.Image = "x" },
		"user":        func(s *WorkerSpec) { s.User = WorkerUserRoot },
		"network":     func(s *WorkerSpec) { s.Network = "public" },
		"workspace":   func(s *WorkerSpec) { s.Workspace = "/app" },
		"credentials": func(s *WorkerSpec) { s.Env = map[string]string{"PGUSER": "u"} },
		"repository":  func(s *WorkerSpec) { s.Repositories = []Repository{{Name: "r"}} },
		"name":        func(s *WorkerSpec) { s.Container = "-rm" },
	} {
		s := DefaultWorkerSpec(base)
		change(&s)
		if ValidateWorkerSpec(s) == nil {
			t.Errorf("%s accepted with environment.container", name)
		}
	}
}
