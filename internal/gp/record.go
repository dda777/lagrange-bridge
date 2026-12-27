package gp

import (
	"encoding/json"
	"time"
	"unicode/utf8"
)

const (
	maxCommand = 64
	maxArgs    = 4096
	maxReason  = 200
	truncated  = "...(truncated)"
)

// Record describes one call, for the local journal.
type Record struct {
	At time.Time
	// Command and Args of a refused call are cut to 64 and 4096 bytes. Args
	// that were cut are a JSON string holding the start of the original.
	Command string
	Args    json.RawMessage
	Kind    ErrKind
	// Reason is at most 200 bytes. It may contain local paths and text the
	// program wrote to stderr, so it must not be sent to a server unfiltered.
	Reason  string
	Refused bool
	// ExitCode is -1 if no process exited by itself.
	ExitCode int
	// Ended marks the record of a program that has ended: its exit status is
	// written even when it is 0.
	Ended    bool
	Duration time.Duration
}

// truncate cuts s to at most limit bytes, the mark included.
func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit - len(truncated)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + truncated
}

// truncateArgs keeps the result valid JSON of at most maxArgs bytes.
func truncateArgs(args json.RawMessage) json.RawMessage {
	if len(args) <= maxArgs {
		return args
	}
	// Quoting makes the text longer, so shrink until it fits.
	for limit := maxArgs; ; limit = limit * 3 / 4 {
		if quoted, err := json.Marshal(truncate(string(args), limit)); err != nil || len(quoted) <= maxArgs {
			return quoted
		}
	}
}
