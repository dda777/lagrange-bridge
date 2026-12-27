package produce

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/gp"
)

// Writer is the engine's claim of the game's single writer.
type Writer struct {
	// Control runs `ghostprotocol control <subcommand>`.
	Control func(ctx context.Context, subcommand, controller string) (gp.Reply, error)
	ID      string

	held bool
}

var errControl = errors.New("no usable answer to the control command")

func (w *Writer) Status(ctx context.Context) (engine.WriterStatus, error) {
	reply, err := w.Control(ctx, "status", w.ID)
	var s struct{ Draining, Required *bool }
	if gp.Kind(reply, err) != gp.OK || json.Unmarshal(reply.Raw, &s) != nil || s.Draining == nil || s.Required == nil {
		return engine.WriterStatus{}, errControl
	}
	return engine.WriterStatus{Draining: *s.Draining, Required: *s.Required}, nil
}

func (w *Writer) Claim(ctx context.Context) error {
	reply, err := w.Control(ctx, "claim", w.ID)
	switch gp.Kind(reply, err) {
	case gp.OK:
		w.held = true
		return nil
	case gp.Game:
		return engine.ErrWriterBusy
	}
	return errControl
}

func (w *Writer) Release(ctx context.Context) error {
	w.held = false
	if reply, err := w.Control(ctx, "release", w.ID); gp.Kind(reply, err) != gp.OK {
		return errControl
	}
	return nil
}

// carry adds the claim to an action made under it.
func (w *Writer) carry(ctx context.Context) context.Context {
	if !w.held {
		return ctx
	}
	return gp.WithController(ctx, w.ID)
}
