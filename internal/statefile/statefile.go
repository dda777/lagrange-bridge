// Package statefile replaces a file of the bridge in one step.
package statefile

import (
	"errors"
	"os"
	"path/filepath"
)

// Sync puts a file on the disk. Tests replace it.
var Sync = (*os.File).Sync

// Write replaces path by data, with mode 0600. The data is on the disk before
// the file takes the name, so a crash leaves the old file or the new one.
func Write(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// CreateTemp makes the file with mode 0600.
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if err := errors.Join(err, Sync(tmp), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	// Not every system can sync a folder; the rename itself has succeeded.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
