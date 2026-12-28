package version

import "testing"

func TestString(t *testing.T) {
	if got := String(); got != "dev" {
		t.Error(got)
	}
	Version, Commit, Date = "1.2.3", "0123456789ab", "2026-01-02T03:04:05Z"
	defer func() { Version, Commit, Date = "dev", "", "" }()
	if got := String(); got != "1.2.3 (commit 0123456789ab, 2026-01-02T03:04:05Z)" {
		t.Error(got)
	}
}
