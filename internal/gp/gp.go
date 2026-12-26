// Package gp runs the game's local program, ghostprotocol.
package gp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
)

const (
	DefaultProgram = "Lagrange"
	DefaultGroups  = "industry,cargo,ship,nav,api"
	DefaultTimeout = 60 * time.Second
)

// Caller executes one game command. The error is nil whenever the program
// replied, including when the game refused: see Kind and Reason.
type Caller interface {
	Call(ctx context.Context, command string, args map[string]json.RawMessage) (Reply, error)
}

// Reply is the JSON object ghostprotocol printed.
type Reply struct {
	Raw json.RawMessage
}

// Record describes one call, for the local journal.
type Record struct {
	At       time.Time
	Command  string
	Args     json.RawMessage
	Kind     ErrKind
	Reason   string
	Refused  bool
	Duration time.Duration
}

// Exec calls ghostprotocol as a child process.
type Exec struct {
	// Command is the program and any leading arguments, never a shell string.
	Command []string
	Program string
	Groups  string
	Timeout time.Duration
	// Produce enables the production commands of the allow list.
	Produce bool
	// OnCall, if set, receives every call, refused ones included.
	OnCall func(Record)
}

var errNoCommand = errors.New("ghostprotocol path is not set")

// Call checks the command against the allow list and only then starts a process.
func (e Exec) Call(ctx context.Context, command string, args map[string]json.RawMessage) (reply Reply, err error) {
	if args == nil {
		args = map[string]json.RawMessage{}
	}
	if e.OnCall != nil {
		record := Record{At: time.Now(), Command: command}
		// Arguments that are not valid JSON are refused and recorded as empty.
		record.Args, _ = json.Marshal(args)
		defer func() {
			record.Kind = Kind(reply, err)
			record.Refused = record.Kind == NotSent
			record.Reason = Reason(reply)
			if err != nil {
				record.Reason = err.Error()
			}
			record.Duration = time.Since(record.At)
			e.OnCall(record)
		}()
	}
	if err := allow.Check(command, args, e.Produce); err != nil {
		return Reply{}, err
	}
	request, err := json.Marshal(struct {
		Command   string                     `json:"command"`
		Arguments map[string]json.RawMessage `json:"arguments"`
	}{command, args})
	if err != nil {
		return Reply{}, err
	}
	program, groups := e.Program, e.Groups
	if program == "" {
		program = DefaultProgram
	}
	if groups == "" {
		groups = DefaultGroups
	}
	if len(e.Command) == 0 {
		return Reply{}, errNoCommand
	}
	argv := append(slices.Clone(e.Command), "--program", program, "--groups", groups, "call-json")
	stdout, stderr, err := run(ctx, argv, request, e.Timeout)
	if err != nil {
		return Reply{}, err
	}
	return parseReply(stdout, stderr)
}
