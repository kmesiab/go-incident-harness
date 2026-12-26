package application

import (
	"errors"
	"os"
	"path/filepath"
)

// writeReport preserves the authoritative report from SQLite as a separate
// owner-readable file. Publish only after the temporary file is complete;
// linking cannot overwrite an existing report or follow a destination symlink.
func writeReport(dir, id, report string) error {
	if !ValidRunID(id) {
		return errors.New("invalid run ID")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("report directory must be a private directory (0700)")
	}
	file, err := os.CreateTemp(dir, ".report-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(report)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Link(file.Name(), filepath.Join(dir, id+".md"))
}
