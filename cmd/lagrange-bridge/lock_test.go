package main

import (
	"context"
	"io"
	"net/http"
	"os"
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
