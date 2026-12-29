package gp

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// program makes a file that Locate can take, and returns its path.
func program(t *testing.T, dir, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// noProgram hides pathEnv and whatever this computer has in PATH.
func noProgram(t *testing.T) {
	t.Setenv(pathEnv, "")
	t.Setenv("PATH", t.TempDir())
}

func located(t *testing.T, dir, want string) {
	t.Helper()
	if got, err := Locate(dir); err != nil || !slices.Equal(got, []string{want}) {
		t.Errorf("got=%q err=%v, want %q", got, err, want)
	}
}

func TestLocateTakesWhatTheEnvironmentNamesAsItIs(t *testing.T) {
	noProgram(t)
	path := "/some dir/with spaces/ghostprotocol.sh"
	t.Setenv(pathEnv, path)
	located(t, t.TempDir(), path)
}

func TestLocateFindsTheRememberedPathWithoutTheEnvironment(t *testing.T) {
	noProgram(t)
	dir := filepath.Join(t.TempDir(), "not made yet")
	path := program(t, t.TempDir(), "with spaces")
	t.Setenv(pathEnv, path)
	if err := Remember(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv(pathEnv, "")
	located(t, dir, path)

	// Neither an empty variable nor a path that cannot be run replaces it.
	for _, value := range []string{"", filepath.Join(dir, "gone")} {
		t.Setenv(pathEnv, value)
		if err := Remember(dir); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(pathEnv, "")
	located(t, dir, path)
}

func TestLocateOrder(t *testing.T) {
	noProgram(t)
	dir, inPath := t.TempDir(), t.TempDir()
	t.Setenv("PATH", inPath)
	fromPath := program(t, inPath, programName)
	located(t, dir, fromPath)

	if defaultFile != "" {
		path := filepath.Join(dir, defaultFile)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		located(t, dir, path)
	}

	remembered := program(t, t.TempDir(), "remembered")
	t.Setenv(pathEnv, remembered)
	if err := Remember(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv(pathEnv, "")
	located(t, dir, remembered)

	t.Setenv(pathEnv, "named")
	located(t, dir, "named")
}

func TestLocateSaysWhereItLookedAndWhatToSet(t *testing.T) {
	noProgram(t)
	dir := t.TempDir()
	says := func(want ...string) {
		t.Helper()
		_, err := Locate(dir)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("err=%v", err)
		}
		for _, w := range want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%q is not in %v", w, err)
			}
		}
	}
	file := filepath.Join(dir, rememberFile)
	says(pathEnv, file+" (nothing remembered)", filepath.Join(dir, defaultFile), "PATH", "set "+pathEnv, hint)

	gone := filepath.Join(dir, "gone")
	if err := os.WriteFile(file, []byte(gone+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	says(gone + " (remembered in " + file)
}
