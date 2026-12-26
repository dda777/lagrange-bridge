package gp

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestLocateTakesThePathAsOneElement(t *testing.T) {
	path := "/some dir/with spaces/ghostprotocol.sh"
	got, err := fromEnv(func(key string) string {
		if key != "LAGRANGE_GP" {
			t.Errorf("read %q", key)
		}
		return path
	}, "hint")
	if err != nil || !slices.Equal(got, []string{path}) {
		t.Errorf("got=%q err=%v", got, err)
	}
}

func TestLocateWithoutThePathSaysWhatToSet(t *testing.T) {
	_, err := fromEnv(func(string) string { return "" }, "the wrapper script")
	if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "LAGRANGE_GP") || !strings.Contains(err.Error(), "the wrapper script") {
		t.Errorf("err=%v", err)
	}
}

func TestLocateReadsTheEnvironment(t *testing.T) {
	t.Setenv("LAGRANGE_GP", "")
	if _, err := Locate(); !errors.Is(err, ErrNotFound) {
		t.Errorf("err=%v", err)
	}
	t.Setenv("LAGRANGE_GP", "gp")
	if got, err := Locate(); err != nil || !slices.Equal(got, []string{"gp"}) {
		t.Errorf("got=%q err=%v", got, err)
	}
}
