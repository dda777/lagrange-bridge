package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Two folders of settings must not mean two bridges for one game.
func TestOneBridgeForOneGame(t *testing.T) {
	linked(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	defer func(dir string) { gameLocks = dir }(gameLocks)
	gameLocks = t.TempDir()
	unlock, ok, err := lockGame([]string{os.Getenv("LAGRANGE_GP")})
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var out strings.Builder
	err = runBridge(ctx, nil, &out, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "already running for this game") {
		t.Fatal(err, out.String())
	}
	unlock()
	other, ok, err := lockGame([]string{os.Getenv("LAGRANGE_GP") + "-other"})
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	defer other()
	if err := runBridge(ctx, nil, &out, io.Discard); err != nil {
		t.Error(err)
	}
}

// A bare name is found through PATH, whatever the current folder is.
func TestOneBridgeForAGameNamedWithoutItsFolder(t *testing.T) {
	defer func(dir string) { gameLocks = dir }(gameLocks)
	gameLocks = t.TempDir()
	bin := t.TempDir()
	name := "ghostprotocol-test"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), nil, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Chdir(t.TempDir())
	unlock, ok, err := lockGame([]string{name})
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	defer unlock()
	t.Chdir(t.TempDir())
	for _, command := range []string{name, filepath.Join(bin, name)} {
		if again, ok, err := lockGame([]string{command}); ok || err != nil {
			t.Error(command, ok, err)
			if ok {
				again()
			}
		}
	}
}
