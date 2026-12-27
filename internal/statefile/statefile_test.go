package statefile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWriteReplacesTheFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new")
	path := filepath.Join(dir, "x.json")
	for _, text := range []string{"one", "two"} {
		if err := Write(path, []byte(text)); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != text {
			t.Fatalf("%q %v", got, err)
		}
	}
	info, err := os.Stat(path)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Error(info.Mode(), err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestAFailedWriteIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if Write(filepath.Join(path, "y"), nil) == nil {
		t.Error("written below a file")
	}
}

// The data is on the disk before the file takes the name.
func TestWriteSyncsBeforeTheRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	if err := Write(path, []byte("old")); err != nil {
		t.Fatal(err)
	}
	defer func(sync func(*os.File) error) { Sync = sync }(Sync)
	var seen []string
	Sync = func(f *os.File) error {
		now, _ := os.ReadFile(path)
		written, _ := os.ReadFile(f.Name())
		seen = append(seen, string(now)+"/"+string(written))
		return nil
	}
	if err := Write(path, []byte("new")); err != nil || len(seen) == 0 || seen[0] != "old/new" {
		t.Errorf("%q %v", seen, err)
	}
	Sync = func(*os.File) error { return errors.New("disk") }
	if Write(path, []byte("lost")) == nil {
		t.Error("a failed sync went unnoticed")
	}
	if data, _ := os.ReadFile(path); string(data) != "new" {
		t.Errorf("%q", data)
	}
}
