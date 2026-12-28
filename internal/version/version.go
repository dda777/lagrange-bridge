// Package version holds the version of the program.
package version

// Set by scripts/build-release.sh with -ldflags "-X …". A build from source has none
// but "dev".
var (
	Version = "dev"
	// Commit is the one the program was built from, and Date is when that was made.
	Commit, Date string
)

// String is the version with the commit and its date, if they are known.
func String() string {
	if Commit == "" {
		return Version
	}
	return Version + " (commit " + Commit + ", " + Date + ")"
}
