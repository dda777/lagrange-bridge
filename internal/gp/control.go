package gp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
)

// ErrControl means a `control` subcommand that is not in the allow list, or an
// id that is not one of ours.
var ErrControl = errors.New("not a permitted control command")

var controllerID = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// Control runs `ghostprotocol control status`, `claim` or `release` in the name
// of controller. Only claim and release change anything, and they are for a
// bridge that may act. Like Call, a refusal is a reply with a nil error.
func (e Exec) Control(ctx context.Context, subcommand, controller string) (reply Reply, err error) {
	begun, exit := time.Now(), -1
	defer func() {
		if e.OnCall == nil {
			return
		}
		record := Record{At: begun, Command: "control " + truncate(subcommand, maxCommand), Kind: Kind(reply, err), Reason: Reason(reply), ExitCode: exit, Duration: time.Since(begun)}
		if err != nil {
			record.Reason = truncate(err.Error(), maxReason)
		}
		record.Refused = errors.Is(err, ErrControl)
		e.OnCall(record)
	}()
	args, ok := allow.Control(subcommand)
	if !ok || !controllerID.MatchString(controller) || subcommand != "status" && !e.Produce {
		return Reply{}, fmt.Errorf("%w: %w", ErrNotStarted, ErrControl)
	}
	if len(e.Command) == 0 {
		return Reply{}, fmt.Errorf("%w: %w", ErrNotStarted, errNoCommand)
	}
	argv := append(slices.Clone(e.Command), "--program", e.program(), "--controller", controller)
	result, err := run(ctx, append(argv, args...), nil, e.Timeout)
	exit = result.exit
	return replyOf(result, err)
}

type controllerKey struct{}

// WithController has the calls that act, made with ctx, carry the id of the
// claim they rely on.
func WithController(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, controllerKey{}, id)
}

func controllerOf(ctx context.Context) string {
	id, _ := ctx.Value(controllerKey{}).(string)
	if !controllerID.MatchString(id) {
		return ""
	}
	return id
}

type sourceKey struct{}

// SourcePilot marks a call the pilot asked for by a click on the site. It is more
// than a label: the gate lets such a call collect or pick up and nothing else.
const SourcePilot = "pilot"

// WithSource has the records of the calls made with ctx say who asked for them.
func WithSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, sourceKey{}, source)
}

// ByPilot tells whether the calls made with ctx are those of SourcePilot.
func ByPilot(ctx context.Context) bool { return sourceOf(ctx) == SourcePilot }

func sourceOf(ctx context.Context) string {
	source, _ := ctx.Value(sourceKey{}).(string)
	return source
}

// ErrExpired means the time of a call ran out before the game was called.
var ErrExpired = fmt.Errorf("%w: it came too late", ErrNotStarted)

type checkKey struct{}

// WithCheck has a caller that takes its time before the game ask check once more
// right before it, and not call if that fails.
func WithCheck(ctx context.Context, check func() error) context.Context {
	return context.WithValue(ctx, checkKey{}, check)
}

// Check asks the check of ctx, if there is one.
func Check(ctx context.Context) error {
	if check, ok := ctx.Value(checkKey{}).(func() error); ok {
		return check()
	}
	return nil
}
