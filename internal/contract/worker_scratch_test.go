package contract

import "testing"

func TestWorkerScratchDefaultsAndValidation(t *testing.T) {
	for _, tc := range []struct {
		name, user             string
		workspace, tmp         int64
		wantWorkspace, wantTmp int64
		valid                  bool
	}{
		{"implicit nonroot", "", 0, 0, 512, 128, true},
		{"explicit nonroot", WorkerUserIncident, 1024, 256, 1024, 256, true},
		{"root", WorkerUserRoot, 0, 0, 0, 0, true},
		{"root workspace size", WorkerUserRoot, 1, 0, 1, 0, false},
		{"root tmp size", WorkerUserRoot, 0, 1, 0, 1, false},
		{"negative workspace", WorkerUserIncident, -1, 0, -1, 128, false},
		{"negative tmp", WorkerUserIncident, 0, -1, 512, -1, false},
		{"overflow workspace", "", MaxScratchMiB + 1, 0, MaxScratchMiB + 1, 128, false},
		{"overflow tmp", "", 0, MaxScratchMiB + 1, 512, MaxScratchMiB + 1, false},
		{"maximum representable", "", MaxScratchMiB, MaxScratchMiB, MaxScratchMiB, MaxScratchMiB, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := WorkerSpec{Image: "incident-worker:local", User: tc.user, WorkspaceScratchMiB: tc.workspace, TmpScratchMiB: tc.tmp}
			got := DefaultWorkerSpec(spec)
			if got.WorkspaceScratchMiB != tc.wantWorkspace || got.TmpScratchMiB != tc.wantTmp {
				t.Fatalf("incorrect defaults: workspace=%d tmp=%d", got.WorkspaceScratchMiB, got.TmpScratchMiB)
			}
			if err := ValidateWorkerSpec(spec); (err == nil) != tc.valid {
				t.Fatalf("valid=%t err=%v", tc.valid, err)
			}
		})
	}
}
