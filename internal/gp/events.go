package gp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
)

const maxEventLine = 64 << 10

// Event is one line of the game's event stream.
type Event struct {
	Name    string
	Payload json.RawMessage
}

// Events starts `ghostprotocol events` for the events of the allow list and
// reads it until ctx is done or the program ends; then the channel is closed,
// after the program and its children are gone.
func (e Exec) Events(ctx context.Context) (<-chan Event, error) {
	ctx, cancel := context.WithCancel(ctx)
	read, write := io.Pipe()
	groups := e.Groups
	if groups == "" {
		groups = DefaultGroups
	}
	cmd, err := e.command(ctx, "--groups", groups, "events", "--events", strings.Join(allow.Events(), ","))
	if err == nil {
		cmd.Stdout = write
		if startErr := cmd.Start(); startErr != nil {
			err = fmt.Errorf("%w: %w", ErrNotStarted, startErr)
		}
	}
	e.record("events", err)
	if err != nil {
		cancel()
		return nil, err
	}
	go func() {
		// The exit status tells nothing the caller would act on.
		_ = cmd.Wait()
		// It may have left children behind.
		_ = cmd.Cancel()
		_ = write.Close()
	}()
	events := make(chan Event)
	go func() {
		defer close(events)
		defer cancel()
		// Writes fail once nothing reads, so Wait cannot hang on them.
		defer read.Close()
		lines := bufio.NewScanner(read)
		lines.Buffer(nil, maxEventLine)
		for lines.Scan() {
			event, ok := parseEvent(lines.Bytes())
			if !ok {
				continue
			}
			select {
			case events <- event:
			case <-ctx.Done():
			}
		}
		// A line too long ends the reading: the program must not live on.
		cancel()
		_, _ = io.Copy(io.Discard, read)
	}()
	return events, nil
}

func parseEvent(line []byte) (Event, bool) {
	var reply struct {
		Event   string          `json:"event"`
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(line, &reply) != nil || !allow.EventAllowed(reply.Event) {
		return Event{}, false
	}
	return Event{Name: reply.Event, Payload: slices.Clone(reply.Payload)}, true
}

// Pair asks the game to pair this program: the pilot clicks Allow in the game
// window. The arguments are fixed; there is no time limit but ctx.
func (e Exec) Pair(ctx context.Context, produce bool, stdout, stderr io.Writer) error {
	scopes := "observe"
	if produce {
		scopes = "observe,industry,cargo"
	}
	cmd, err := e.command(ctx, "pair", "--scopes", scopes)
	if err != nil {
		e.record("pair", err)
		return err
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err = cmd.Start(); err != nil {
		err = fmt.Errorf("%w: %w", ErrNotStarted, err)
	} else if err = cmd.Wait(); err != nil {
		err = fmt.Errorf("%w: %w", ErrExitStatus, err)
	}
	e.record("pair", err)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// command builds `ghostprotocol --program P args...`, to be killed with ctx.
func (e Exec) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	if len(e.Command) == 0 {
		return nil, fmt.Errorf("%w: %w", ErrNotStarted, errNoCommand)
	}
	program := e.Program
	if program == "" {
		program = DefaultProgram
	}
	argv := append(append(slices.Clone(e.Command), "--program", program), args...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = waitDelay
	killTree(cmd)
	return cmd, nil
}

// record reports the start of a program other than call-json.
func (e Exec) record(command string, err error) {
	if e.OnCall == nil {
		return
	}
	r := Record{At: time.Now(), Command: command, Kind: OK, ExitCode: -1}
	if err != nil {
		r.Kind, r.Reason = Pipe, truncate(err.Error(), maxReason)
	}
	e.OnCall(r)
}
