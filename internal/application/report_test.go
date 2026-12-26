package application

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReport(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "reports")
	if e := writeReport(dir, "abc", "report"); e != nil {
		t.Fatal(e)
	}
	f := filepath.Join(dir, "abc.md")
	info, e := os.Stat(f)
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal(e)
	}
	if e := writeReport(dir, "abc", "new"); e == nil {
		t.Fatal("overwrote")
	}
	if e := writeReport(dir, "../escape", "new"); e == nil {
		t.Fatal("traversal")
	}
	b, e := os.ReadFile(f)
	if e != nil || string(b) != "report" {
		t.Fatal(e, string(b))
	}
}

func TestReportPublicationDoesNotOverwriteOrLeaveStagingFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "reports")
	if err := writeReport(dir, "run", "original"); err != nil {
		t.Fatal(err)
	}
	if err := writeReport(dir, "run", "replacement"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected no-overwrite error, got %v", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != "run.md" {
		t.Fatalf("unexpected artifacts: %v %v", files, err)
	}
	content, err := os.ReadFile(filepath.Join(dir, "run.md"))
	if err != nil || string(content) != "original" {
		t.Fatalf("existing report changed: %q %v", content, err)
	}
}
