package gp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
)

const maxEventLine = 64 << 10

// Event is one line of the game's event stream. An empty Name stands for a line
// of a shape that was not recognized.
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
	// Only the groups of the events: those of the calls have no place here.
	cmd, err := e.command(ctx, "--groups", strings.Join(allow.EventGroups(), ","), "events", "--events", strings.Join(allow.Events(), ","))
	if err == nil {
		cmd.Stdout = write
		dieWithParent(cmd)
		err = runToEnd(cmd, write)
	}
	e.record("events", err)
	if err != nil {
		cancel()
		return nil, err
	}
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

// runToEnd starts cmd and, once it has ended, kills what it left behind and
// closes its output.
func runToEnd(cmd *exec.Cmd, output io.Closer) error {
	started := make(chan error)
	go func() {
		// Linux sends the parent death signal when the thread that started the
		// child ends, so this one is kept until the child is gone.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			started <- fmt.Errorf("%w: %w", ErrNotStarted, err)
			return
		}
		started <- nil
		// The exit status tells nothing the caller would act on.
		_ = cmd.Wait()
		// It may have left children behind.
		_ = cmd.Cancel()
		_ = output.Close()
	}()
	return <-started
}

// parseEvent reads the envelope of one line. The envelope has not been verified
// against the live command line program, so several likely ones are accepted:
// the name under "event" or "name", the payload under "payload" or "data", or
// its fields beside the name. ok is false for a blank line and for an event that
// is not in the allow list.
func parseEvent(line []byte) (event Event, ok bool) {
	if len(bytes.TrimSpace(line)) == 0 {
		return Event{}, false
	}
	top := object(line)
	name := str(top["event"])
	if name == "" {
		name = str(top["name"])
	}
	switch {
	case name == "":
		return Event{}, true
	case !allow.EventAllowed(name):
		return Event{}, false
	}
	for _, payload := range []json.RawMessage{top["payload"], top["data"], line} {
		if object(payload) != nil {
			// The line is reused by the reader.
			return Event{Name: name, Payload: slices.Clone(payload)}, true
		}
	}
	return Event{}, true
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
