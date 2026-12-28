package produce

import (
	"context"
	"encoding/json"
	"regexp"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/observe"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

var moduleID = regexp.MustCompile(`^[0-9]{1,20}$`)

// Reading is an answer to list_industry.
type Reading struct {
	Reply gp.Reply
	Err   error
	At    time.Time
}

// Caller is the way of every action to the game: of the engine here, of the one on
// the site and of the pilot's click there. It asks the gate before each of them.
type Caller struct {
	Game  gp.Caller
	Gate  *Gate
	Clock wallclock.Clock
	// Writer, if set, gives the claim an action relies on.
	Writer *Writer
	// Before runs before each call; it may be nil.
	Before func()
	// Recipes takes each good reply to list_recipes; it may be nil.
	Recipes func(args map[string]json.RawMessage, raw []byte)

	reading *Reading
	// acted is when the last action has come back, whoever asked for it and whatever
	// came of it.
	acted time.Time
	// silent: a call since the last begin brought no answer.
	silent bool
}

func (c *Caller) begin() { c.reading, c.silent = nil, false }

func (c *Caller) Call(ctx context.Context, command string, args map[string]json.RawMessage) (gp.Reply, error) {
	if c.Before != nil {
		c.Before()
	}
	class, _ := allow.ClassOf(command)
	if class == allow.Look || class == allow.Loot {
		if err := c.Gate.mayLoot(ctx, command, idOf(args, "ball_id")); err != nil {
			return gp.Reply{}, err
		}
	}
	if class == allow.Produce {
		may := c.Gate.may
		if gp.ByPilot(ctx) {
			may = c.Gate.mayPilot
		}
		if err := may(command, idOf(args, "module_id")); err != nil {
			return gp.Reply{}, err
		}
	}
	if allow.Acts(command) && c.Writer != nil {
		ctx = c.Writer.carry(ctx)
	}
	if err := gp.Check(ctx); err != nil {
		return gp.Reply{}, err
	}
	reply, err := c.Game.Call(ctx, command, args)
	if allow.Acts(command) {
		c.acted = c.Clock.Now()
	}
	kind := gp.Kind(reply, err)
	c.silent = c.silent || kind == gp.Pipe
	if class == allow.Produce {
		switch kind {
		case gp.ScopeDenied:
			c.Gate.deny()
		case gp.OK, gp.Game:
			c.Gate.proven = true
		}
	}
	if class == allow.Loot {
		switch kind {
		case gp.ScopeDenied:
			c.Gate.lootDenied = true
		case gp.OK, gp.Game:
			c.Gate.lootDenied = false
		}
	}
	if command == "list_recipes" && kind == gp.OK && c.Recipes != nil {
		c.Recipes(args, reply.Raw)
	}
	if command == "list_industry" {
		c.reading = &Reading{Reply: reply, Err: err, At: c.Clock.Now()}
	}
	return reply, err
}

// Acted is when the game was last asked to change something. A reading from before says
// nothing about what came of it.
func (c *Caller) Acted() time.Time { return c.acted }

// idOf is the id under key, or empty.
func idOf(args map[string]json.RawMessage, key string) string {
	var id observe.ID
	if json.Unmarshal(args[key], &id) != nil {
		return ""
	}
	return string(id)
}
