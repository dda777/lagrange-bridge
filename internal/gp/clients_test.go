package gp

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
)

func TestClientsCountsRunningGames(t *testing.T) {
	for stdout, want := range map[string]int{`[]`: 0, `[{"pid":1},{"pid":2}]`: 2} {
		f := newFake(t, map[string]string{"GP_STDOUT": stdout})
		n, err := (Exec{Command: []string{os.Args[0]}}).Clients(context.Background())
		if err != nil || n != want {
			t.Errorf("%s: n=%d err=%v", stdout, n, err)
		}
		if got := f.argv(); !slices.Equal(got, []string{"list"}) {
			t.Errorf("argv=%q", got)
		}
	}
}

func TestClientsRejectsAnythingButAList(t *testing.T) {
	for _, stdout := range []string{``, `{"error":"x"}`, `null`} {
		newFake(t, map[string]string{"GP_STDOUT": stdout})
		if n, err := (Exec{Command: []string{os.Args[0]}}).Clients(context.Background()); err == nil {
			t.Errorf("%q: n=%d, want an error", stdout, n)
		}
	}
}

func TestClientsRejectsAFailedRun(t *testing.T) {
	newFake(t, map[string]string{"GP_STDOUT": `[]`, "GP_EXIT": "1"})
	if n, err := (Exec{Command: []string{os.Args[0]}}).Clients(context.Background()); !errors.Is(err, ErrExitStatus) {
		t.Errorf("n=%d err=%v", n, err)
	}
}
