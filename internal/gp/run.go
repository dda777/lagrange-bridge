package gp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"time"
)

var (
	// ErrNotStarted means no process was started, or the command was never sent
	// to where it would be executed, so nothing was executed.
	ErrNotStarted = errors.New("ghostprotocol was not started")
	// ErrTimeout means the process was killed while running. A command that
	// acts may already have been executed by the game.
	ErrTimeout = errors.New("ghostprotocol did not answer in time")
	// ErrOutcomeUnknown is for a caller that has the command executed elsewhere:
	// the command was sent and nobody can tell what became of it. As after
	// ErrTimeout, it may have been executed.
	ErrOutcomeUnknown = errors.New("the outcome of the command is not known")
	// ErrOutputTooLarge means the process was killed for printing too much.
	// A command that acts may already have been executed by the game.
	ErrOutputTooLarge = errors.New("ghostprotocol printed too much")
	// ErrExitStatus means the process failed without saying why in its reply.
	ErrExitStatus = errors.New("ghostprotocol failed")
)

const (
	maxStdout = 16 << 20
	maxStderr = 64 << 10
)

// waitDelay bounds the wait for output after the process has exited or been
// killed: a process it left behind may keep the pipes open.
const waitDelay = 2 * time.Second

type output struct {
	stdout, stderr []byte
	// exit is the exit status, or -1 if the process did not exit by itself.
	exit int
}

// capped collects output up to a limit and calls stop when there is more.
type capped struct {
	buf   bytes.Buffer
	limit int
	over  bool
	stop  func()
}

func (c *capped) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.limit {
		c.over = true
		c.stop()
		return 0, ErrOutputTooLarge
	}
	return c.buf.Write(p)
}

// run executes argv and returns its output. A non-zero exit status is not an
// error here: the caller weighs it against the reply.
func run(ctx context.Context, argv []string, stdin []byte, timeout time.Duration) (output, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	out := &capped{limit: maxStdout, stop: cancel}
	errOut := &capped{limit: maxStderr, stop: cancel}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(stdin), out, errOut
	cmd.WaitDelay = waitDelay
	killTree(cmd)
	dieWithParent(cmd)

	// Linux sends the parent death signal when the thread that started the child
	// ends, so this one is kept until the child is gone.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := cmd.Run()
	result := output{exit: -1}
	if cmd.Process == nil {
		return result, fmt.Errorf("%w: %w", ErrNotStarted, err)
	}
	if cmd.ProcessState != nil {
		result.exit = cmd.ProcessState.ExitCode()
	}
	if out.over || errOut.over {
		// The program may have exited already and left a child that is writing.
		_ = cmd.Cancel()
		return result, ErrOutputTooLarge
	}
	switch ctxErr := ctx.Err(); {
	case errors.Is(ctxErr, context.DeadlineExceeded):
		return result, ErrTimeout
	case ctxErr != nil:
		return result, ctxErr
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) && !errors.Is(err, exec.ErrWaitDelay) {
		return result, fmt.Errorf("run ghostprotocol: %w", err)
	}
	result.stdout, result.stderr = out.buf.Bytes(), errOut.buf.Bytes()
	return result, nil
}
