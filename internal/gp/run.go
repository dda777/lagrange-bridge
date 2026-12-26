package gp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

var ErrTimeout = errors.New("ghostprotocol did not answer in time")

// waitDelay bounds the wait for output after the process has exited or been
// killed: a process it left behind may keep the pipes open.
const waitDelay = 2 * time.Second

// run executes argv and returns its output. A non-zero exit status is not an
// error here: the reply in the output says what went wrong.
func run(ctx context.Context, argv []string, stdin []byte, timeout time.Duration) (stdout, stderr []byte, err error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var out, errOut bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(stdin), &out, &errOut
	cmd.WaitDelay = waitDelay
	killTree(cmd)

	err = cmd.Run()
	switch ctxErr := ctx.Err(); {
	case errors.Is(ctxErr, context.DeadlineExceeded):
		return nil, nil, ErrTimeout
	case ctxErr != nil:
		return nil, nil, ctxErr
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) && !errors.Is(err, exec.ErrWaitDelay) {
		return nil, nil, fmt.Errorf("run ghostprotocol: %w", err)
	}
	return out.Bytes(), errOut.Bytes(), nil
}
