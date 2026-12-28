package gp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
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
	// Time is when the game says it happened, or zero.
	Time time.Time
	// Started marks the item that says the program has proven itself.
	Started bool
	// Fault, if set, says that a program that is still running has reported a
	// failure. Only its Kind and Message are filled in.
	Fault *End
	// End, if set, marks the last item: how the program ended.
	End *End
}

// End tells how an events program ended.
type End struct {
	Failed   bool
	Kind     ErrKind
	ExitCode int
	// Message is the program's own text: local only, never sent to a server.
	Message string
	Lived   time.Duration
}

const (
	// proveAfter is how long an events program has to live, unless it streams a
	// line first, before its start counts as good.
	proveAfter = 5 * time.Second
	// maxTail bounds what is kept of the output to explain a failure.
	maxTail = 4 << 10
	// maxFaults bounds the different failures of one living program that the
	// journal is told of.
	maxFaults = 32
)

// tail keeps the last maxTail bytes written to it.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if over := len(t.b) - maxTail; over > 0 {
		t.b = slices.Delete(t.b, 0, over)
	}
	return len(p), nil
}

// Events starts `ghostprotocol events` for the events of the allow list and
// reads it until ctx is done or the program ends; then the channel is closed,
// after the program and its children are gone.
//
// Besides the lines of the stream the channel carries an item with Started once
// the program has proven itself, and a last one with End, which may be left out
// when ctx is done. Both are recorded through OnCall.
func (e Exec) Events(ctx context.Context) (<-chan Event, error) {
	run, cancel := context.WithCancel(ctx)
	read, write := io.Pipe()
	var stdout, stderr tail
	var done *ending
	// Only the groups of the events: those of the calls have no place here.
	cmd, err := e.command(run, "--groups", strings.Join(allow.EventGroups(), ","), "events", "--events", strings.Join(allow.Events(), ","))
	if err == nil {
		cmd.Stdout, cmd.Stderr = io.MultiWriter(&stdout, write), &stderr
		dieWithParent(cmd)
		done, err = runToEnd(cmd, write)
	}
	if err != nil {
		e.record("events", err)
		cancel()
		return nil, err
	}

	lines := make(chan []byte)
	var readErr error
	go func() {
		defer close(lines)
		// Writes fail once nothing reads, so Wait cannot hang on them.
		defer read.Close()
		scanner := bufio.NewScanner(read)
		scanner.Buffer(nil, maxEventLine)
		for scanner.Scan() {
			// The line is reused by the scanner.
			lines <- bytes.Clone(scanner.Bytes())
		}
		// A line too long ends the reading: the program must not live on.
		readErr = scanner.Err()
		cancel()
		_, _ = io.Copy(io.Discard, read)
	}()

	events := make(chan Event)
	go func() {
		defer close(events)
		defer cancel()
		send := func(event Event) {
			select {
			case events <- event:
			case <-ctx.Done():
			}
		}
		// refusal is the failure the program reports and has not got over, text
		// the last line that is not JSON at all.
		var refusal Reply
		var text string
		// old: it has lived long enough to prove itself. faulted: the bridge was
		// told of the refusal. journaled holds the texts the journal was told.
		var proven, old, faulted bool
		journaled := map[string]bool{}
		prove := func() {
			if !proven {
				proven = true
				e.note(Record{Kind: OK, Reason: "events started", ExitCode: -1})
				send(Event{Started: true})
			}
		}
		fault := func() {
			if faulted {
				return
			}
			faulted = true
			kind, message := explain(refusal, nil, "", "", "")
			if !journaled[message] && len(journaled) < maxFaults {
				journaled[message] = true
				e.note(Record{Kind: kind, Reason: message, ExitCode: -1})
			}
			send(Event{Fault: &End{Kind: kind, Message: message}})
		}
		after := e.proveAfter
		if after <= 0 {
			after = proveAfter
		}
		timer := time.NewTimer(after)
		defer timer.Stop()

		for reading := true; reading; {
			select {
			case <-timer.C:
				old = true
				if refusal.Raw != nil {
					fault()
				} else {
					prove()
				}
			case line, ok := <-lines:
				switch {
				case !ok:
					reading = false
				case isFailure(line):
					refusal = Reply{Raw: line}
					// A program that ends at once is told of by its end.
					if old {
						fault()
					}
				default:
					event, known := parseEvent(line)
					switch top := object(line); {
					case str(top["event"]) != "" || str(top["name"]) != "":
						// Only an envelope shows that the stream works.
						refusal = Reply{}
						prove()
						if faulted {
							faulted = false
							send(Event{Started: true})
						}
					case top == nil && len(bytes.TrimSpace(line)) > 0:
						text = string(bytes.TrimSpace(line))
					}
					if known {
						send(event)
					}
				}
			}
		}

		// The pipe is closed after done is filled in.
		end := End{ExitCode: done.exit, Lived: done.lived}
		stopped := ctx.Err() != nil
		if refusal.Raw == nil {
			refusal = failureIn(stdout.b, stderr.b)
		}
		end.Failed = !stopped && (readErr != nil || end.Lived < after || end.ExitCode != 0 || refusal.Raw != nil)
		record := Record{Kind: OK, ExitCode: end.ExitCode, Duration: end.Lived, Ended: true}
		switch lived := end.Lived.Round(100 * time.Millisecond); {
		case end.Failed:
			silent := fmt.Sprintf("exited with status %d", end.ExitCode)
			if end.Lived < after {
				silent = fmt.Sprintf("exited at once with status %d", end.ExitCode)
			}
			end.Kind, end.Message = explain(refusal, readErr, lastLine(stderr.b), text, silent)
			record.Kind, record.Reason = end.Kind, end.Message
		case stopped:
			record.Reason = fmt.Sprintf("events stopped after %v", lived)
		default:
			record.Reason = fmt.Sprintf("events ended after %v, exit status %d", lived, end.ExitCode)
		}
		e.note(record)
		send(Event{End: &end})
	}()
	return events, nil
}

// isFailure tells whether a line reports an error rather than an event.
func isFailure(line []byte) bool {
	top := object(line)
	if top == nil || top["event"] != nil || top["name"] != nil {
		return false
	}
	e, ok := top["error"]
	return code(top) != "" || str(top["message"]) != "" || ok && string(e) != "null"
}

// failureIn looks for an error object in what the program printed: all of its
// stdout, or the last line of its stderr.
func failureIn(stdout, stderr []byte) Reply {
	for _, b := range [][]byte{bytes.TrimSpace(stdout), []byte(lastLine(stderr))} {
		if isFailure(b) {
			return Reply{Raw: b}
		}
	}
	return Reply{}
}

func lastLine(b []byte) string {
	b = bytes.TrimSpace(b)
	return string(bytes.TrimSpace(b[bytes.LastIndexByte(b, '\n')+1:]))
}

// explain classifies a failed run and picks the words to tell of it: silent if
// the program gave none.
func explain(refusal Reply, readErr error, stderr, stdout, silent string) (ErrKind, string) {
	kind, message := Pipe, ""
	if refusal.Raw != nil {
		top := object(refusal.Raw)
		if code(top) == "usage" {
			kind = Usage
		} else if k := Kind(refusal, nil); k != OK {
			kind = k
		}
		if message = str(top["message"]); message == "" {
			message = Reason(refusal)
		}
	}
	for _, other := range []string{stderr, stdout} {
		if message == "" {
			message = other
		}
	}
	switch {
	case message != "":
	case readErr != nil:
		message = "printed a line that is too long"
	default:
		message = silent
	}
	return kind, truncate(message, maxReason)
}

// note records what became of the events program.
func (e Exec) note(r Record) {
	if e.OnCall == nil {
		return
	}
	r.At, r.Command = time.Now(), "events"
	e.OnCall(r)
}

// ending is how a program ended.
type ending struct {
	exit  int
	lived time.Duration
}

// runToEnd starts cmd and, once it has ended, kills what it left behind and
// closes its output. The result is filled in before the output is closed.
func runToEnd(cmd *exec.Cmd, output io.Closer) (*ending, error) {
	started := make(chan error)
	done := &ending{}
	go func() {
		// Linux sends the parent death signal when the thread that started the
		// child ends, so this one is kept until the child is gone.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		begun := time.Now()
		if err := cmd.Start(); err != nil {
			started <- fmt.Errorf("%w: %w", ErrNotStarted, err)
			return
		}
		started <- nil
		// The error tells no more than the exit status does.
		_ = cmd.Wait()
		done.exit, done.lived = cmd.ProcessState.ExitCode(), time.Since(begun)
		// It may have left children behind.
		_ = cmd.Cancel()
		_ = output.Close()
	}()
	return done, <-started
}

// parseEvent reads the envelope of one line. The live program prints "event",
// "time" (Unix seconds) and "payload"; other likely shapes are accepted too:
// the name under "name", the payload under "data", or its fields beside the
// name. ok is false for a blank line and for an event that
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
	var at time.Time
	var seconds float64
	if json.Unmarshal(top["time"], &seconds) == nil && seconds > 0 {
		at = time.UnixMilli(int64(math.Round(seconds * 1000)))
	}
	for _, payload := range []json.RawMessage{top["payload"], top["data"], line} {
		if object(payload) != nil {
			// The line may be reused by the reader.
			return Event{Name: name, Payload: slices.Clone(payload), Time: at}, true
		}
	}
	return Event{}, true
}

// Pair asks the game to pair this program: the pilot clicks Allow in the game
// window. The arguments are fixed; there is no time limit but ctx.
func (e Exec) Pair(ctx context.Context, produce, loot bool, stdout, stderr io.Writer) error {
	scopes := "observe"
	switch {
	case produce:
		// Picking up needs no more of the game than this.
		scopes = "observe,industry,cargo"
	case loot:
		scopes = "observe,cargo"
	}
	cmd, err := e.command(ctx, "pair", "--scopes", scopes)
	if err != nil {
		e.record("pair", err)
		return err
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	dieWithParent(cmd)
	// As in run: the thread stays with the child.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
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
	argv := append(append(slices.Clone(e.Command), "--program", e.program()), args...)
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
