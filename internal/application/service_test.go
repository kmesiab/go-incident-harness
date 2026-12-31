package application

import (
	"strings"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
	"github.com/kmesiab/go-incident-harness/internal/store"
)

func TestReportCacheUsage(t *testing.T) {
	path := t.TempDir() + "/runs.db"
	db, err := store.New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, r := range []contract.RunResult{
		{RunID: "known", CacheUsageResponses: 2},
		{RunID: "old"},
	} {
		if err := db.Append(t.Context(), contract.Event{RunID: r.RunID, Sequence: 1, Kind: contract.EventStarted, At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		r.Status, r.FinishedAt, r.Report, r.Cost = contract.StatusComplete, time.Now(), "done", "0"
		if err := db.Finish(t.Context(), r); err != nil {
			t.Fatal(err)
		}
		text, err := Report(t.Context(), path, r.RunID)
		if err != nil || strings.Contains(text, "Cached input tokens: 0 (reported by 2 responses)") != (r.RunID == "known") {
			t.Fatalf("%s: %q %v", r.RunID, text, err)
		}
	}
}
