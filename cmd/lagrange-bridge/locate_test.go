package main

import (
	"os"
	"slices"
	"testing"
)

func TestTheNextStartNeedsNoVariable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	t.Setenv("LAGRANGE_GP", os.Args[0])
	first, _, err := game(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LAGRANGE_GP", "")
	next, _, err := game(dir)
	if err != nil || !slices.Equal(next.Command, first.Command) {
		t.Errorf("got=%q err=%v, want %q", next.Command, err, first.Command)
	}
}
