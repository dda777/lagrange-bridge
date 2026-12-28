package allow

import (
	"slices"
	"testing"
)

func TestControlSubcommands(t *testing.T) {
	for name, want := range map[string][]string{
		"status": {"control", "status"}, "claim": {"control", "claim", "--seconds", "90"}, "release": {"control", "release"},
	} {
		if got, ok := Control(name); !ok || !slices.Equal(got, want) {
			t.Errorf("%s: %q", name, got)
		}
	}
	for _, name := range []string{"", "renew", "claim --force", "takeover"} {
		if got, ok := Control(name); ok || got != nil {
			t.Errorf("%q is allowed: %q", name, got)
		}
	}
}
