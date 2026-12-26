package auth

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// fileStore keeps the tokens in token.json. On Linux and macOS only its owner
// can read the file (mode 0600). Windows ignores these modes: there the file is
// protected by the access list of the user's profile folder.
type fileStore struct{ path string }

func newFileStore(dir string) fileStore {
	return fileStore{path: filepath.Join(dir, "token.json")}
}

func (f fileStore) Load() (Tokens, error) {
	data, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return Tokens{}, ErrNoTokens
	}
	if err != nil {
		return Tokens{}, err
	}
	return decode(data)
}

// ownerOnlyDir makes dir, or takes the access of others away from it.
func ownerOnlyDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	if err := os.Chmod(dir, 0o700); err != nil && runtime.GOOS != "windows" {
		return err
	}
	return nil
}

// removeLeftovers deletes temporary files of an interrupted Save, which hold
// tokens.
func (f fileStore) removeLeftovers() {
	dir := filepath.Dir(f.path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if name := e.Name(); strings.HasPrefix(name, "token-") && strings.HasSuffix(name, ".tmp") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// Save writes a temporary file and renames it, so token.json is never partial.
func (f fileStore) Save(t Tokens) (err error) {
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	dir := filepath.Dir(f.path)
	if err := ownerOnlyDir(dir); err != nil {
		return err
	}
	f.removeLeftovers()
	// CreateTemp makes the file with mode 0600.
	tmp, err := os.CreateTemp(dir, "token-*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), f.path)
}

func (f fileStore) Clear() error {
	f.removeLeftovers()
	if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
