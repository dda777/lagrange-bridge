package gp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/dda777/lagrange-bridge/internal/allow"
)

// ErrKind sorts the outcome of a call by what the bridge should do next.
//
// Pipe does not mean "not executed". After ErrTimeout, ErrOutputTooLarge or any
// other Pipe outcome of a command that acts, read the game state again before
// deciding to repeat it. Only NotSent and ErrNotStarted rule execution out.
type ErrKind int

const (
	OK ErrKind = iota
	Pipe
	NoClient
	NoCharacter
	NotPaired
	ScopeDenied
	ProtocolMismatch
	Game
	// NotSent means the allow list refused the call and nothing was started.
	NotSent
	// Usage means ghostprotocol did not accept its command line.
	Usage
)

var kindNames = [...]string{"ok", "pipe", "no_client", "no_character", "not_paired", "scope_denied", "protocol_mismatch", "game", "not_sent", "usage"}

func (k ErrKind) String() string {
	if k < 0 || int(k) >= len(kindNames) {
		return fmt.Sprintf("kind(%d)", int(k))
	}
	return kindNames[k]
}

var ErrNoReply = errors.New("ghostprotocol printed no reply")

const badReply = "bad_reply"

// Kind classifies the result of Call. See ErrKind about Pipe.
func Kind(r Reply, err error) ErrKind {
	switch {
	case errors.Is(err, allow.ErrNotAllowed), errors.Is(err, allow.ErrProduceOff), errors.Is(err, allow.ErrLootOff), errors.Is(err, allow.ErrBadArgument):
		return NotSent
	case err != nil:
		return Pipe
	case Reason(r) == "":
		return OK
	}
	switch code(object(r.Raw)) {
	// No code means an unreadable reply or a bare {"error": ...}: both are transport trouble.
	case "", "pipe_error":
		return Pipe
	case "no_client":
		return NoClient
	case "no_character":
		return NoCharacter
	case "not_paired":
		return NotPaired
	case "scope_denied":
		return ScopeDenied
	case "protocol_mismatch":
		return ProtocolMismatch
	}
	return Game
}

// Reason is empty on success. Otherwise it is the game's reason (busy, refused
// and so on), a transport code, "error", or "bad_reply".
func Reason(r Reply) string {
	top := object(r.Raw)
	if top == nil {
		return badReply
	}
	c := code(top)
	if c == "" {
		if e, ok := top["error"]; ok && string(e) != "null" {
			return "error"
		}
		return ""
	}
	if c == "game_error" {
		if reason := str(Detail(r)["reason"]); reason != "" {
			return reason
		}
	}
	return c
}

// Detail returns data.detail of a reply, or nil.
func Detail(r Reply) map[string]json.RawMessage {
	return object(object(object(r.Raw)["data"])["detail"])
}

// FromGame tells whether a refusal was written by the game and not by
// ghostprotocol, whose own texts may name folders of this computer.
func FromGame(r Reply) bool { return code(object(r.Raw)) == "game_error" }

// code prefers data.code over the top-level code.
func code(top map[string]json.RawMessage) string {
	if c := str(object(top["data"])["code"]); c != "" {
		return c
	}
	return str(top["code"])
}

func object(raw []byte) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func str(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// parseReply reads the reply from stdout, or else from the last line of stderr.
// stderr is trusted only to report a failure, never a success.
func parseReply(stdout, stderr []byte) (Reply, error) {
	if out := bytes.TrimSpace(stdout); object(out) != nil {
		return Reply{Raw: out}, nil
	}
	lines := bytes.Split(bytes.TrimSpace(stderr), []byte("\n"))
	last := bytes.TrimSpace(lines[len(lines)-1])
	if r := (Reply{Raw: last}); object(last) != nil && Reason(r) != "" {
		return r, nil
	}
	if len(last) == 0 {
		return Reply{}, ErrNoReply
	}
	return Reply{}, fmt.Errorf("%w: %.200s", ErrNoReply, last)
}
