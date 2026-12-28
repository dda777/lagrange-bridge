// Package gp runs the game's local program, ghostprotocol.
package gp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
)

const (
	DefaultProgram = "Lagrange"
	DefaultGroups  = "industry,cargo,ship,nav,api"
	DefaultTimeout = 60 * time.Second
)

// Caller executes one game command. A game refusal is a reply with a nil error:
// see Kind and Reason. An error other than a refusal by the allow list or
// ErrNotStarted does not tell whether the command was executed.
type Caller interface {
	Call(ctx context.Context, command string, args map[string]json.RawMessage) (Reply, error)
}

// Reply is the JSON object ghostprotocol printed.
type Reply struct {
	Raw json.RawMessage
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
	// Look enables the readings of what is in space, Loot the commands that pick
	// it up.
	Look, Loot bool
	// OnCall, if set, receives every call, refused ones included.
	OnCall func(Record)
	// proveAfter replaces proveAfter's default in tests.
	proveAfter time.Duration
}

var errNoCommand = errors.New("path is not set")

// Call checks the command against the allow list and only then starts a process.
func (e Exec) Call(ctx context.Context, command string, args map[string]json.RawMessage) (reply Reply, err error) {
	if args == nil {
		args = map[string]json.RawMessage{}
	}
	exit := -1
	if e.OnCall != nil {
		record := Record{At: time.Now(), Command: command, Source: sourceOf(ctx)}
		// Arguments that are not valid JSON are refused and recorded as empty.
		record.Args, _ = json.Marshal(args)
		defer func() {
			record.Kind = Kind(reply, err)
			record.Refused = record.Kind == NotSent
			record.ExitCode = exit
			record.Reason = Reason(reply)
			if err != nil {
				record.Reason = err.Error()
			}
			record.Reason = truncate(record.Reason, maxReason)
			if record.Refused {
				record.cut()
			}
			record.Duration = time.Since(record.At)
			e.OnCall(record)
		}()
	}
	if err := allow.Check(command, args, e.classes()...); err != nil {
		return Reply{}, err
	}
	request, err := json.Marshal(struct {
		Command   string                     `json:"command"`
		Arguments map[string]json.RawMessage `json:"arguments"`
	}{command, args})
	if err != nil {
		return Reply{}, err
	}
	groups := e.Groups
	if groups == "" {
		groups = DefaultGroups
	}
	if len(e.Command) == 0 {
		return Reply{}, fmt.Errorf("%w: %w", ErrNotStarted, errNoCommand)
	}
	argv := append(slices.Clone(e.Command), "--program", e.program(), "--groups", groups)
	if id := controllerOf(ctx); id != "" {
		if allow.Acts(command) {
			argv = append(argv, "--controller", id)
		}
	}
	result, err := run(ctx, append(argv, "call-json"), request, e.Timeout)
	exit = result.exit
	return replyOf(result, err)
}

// classes are the ones of the allow list that are turned on.
func (e Exec) classes() (on []allow.Class) {
	for class, enabled := range map[allow.Class]bool{allow.Produce: e.Produce, allow.Look: e.Look, allow.Loot: e.Loot} {
		if enabled {
			on = append(on, class)
		}
	}
	return on
}

func (e Exec) program() string {
	if e.Program == "" {
		return DefaultProgram
	}
	return e.Program
}

// replyOf reads the reply of a program that has ended.
func replyOf(result output, err error) (Reply, error) {
	if err != nil {
		return Reply{}, err
	}
	reply, err := parseReply(result.stdout, result.stderr)
	if result.exit != 0 && (err != nil || Reason(reply) == "") {
		if err != nil {
			return Reply{}, fmt.Errorf("%w: exit status %d: %w", ErrExitStatus, result.exit, err)
		}
		return Reply{}, fmt.Errorf("%w: exit status %d", ErrExitStatus, result.exit)
	}
	return reply, err
}
