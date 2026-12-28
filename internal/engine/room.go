package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/observe"
)

// roomStep is how much more room in a container, in m3, is worth another collect. What
// the ship itself uses up frees a few hundredths every minute, and each collect freezes
// the client for some seconds.
const roomStep = 0.5

// NoRoom is a finished job whose output the game did not put into the hold for lack of
// room. It is collected again only after a later reading has shown more room, or
// when the pilot asks to go on: time alone changes nothing.
type NoRoom struct {
	JobID string
	// Required is the room the game asked for, in m3, or 0 if it did not say.
	Required float64
	// Known: the hold was read since the refusal. Free and Goods are of that reading.
	Known bool
	// Free is the room of each container, the most first. nil: it was not told.
	Free []float64
	// Goods stands for what lies in the hold, whatever its order and stacks.
	Goods string
	// Again: there is more room since, so one more collect is due.
	Again bool
}

// more reports whether the hold may take now what it did not take before.
func (n NoRoom) more(free []float64, goods string) bool {
	if n.Free == nil || free == nil {
		return goods != n.Goods
	}
	step := roomStep
	if n.Required > 0 {
		step = min(step, n.Required/2)
	}
	var sum, sumBefore float64
	for i, now := range free {
		before := 0.0
		if i < len(n.Free) {
			before = n.Free[i]
		}
		if now-before >= step {
			return true
		}
		sum += now
	}
	for _, before := range n.Free {
		sumBefore += before
	}
	// Less than a step is enough if that was all it lacked.
	enough := func(before, now float64) bool { return before < n.Required && now >= n.Required }
	return enough(sumBefore, sum) || enough(slices.Max(n.Free), slices.Max(free))
}

// readHold reads a reply to list_cargo. free is nil unless every container tells its
// room; those for one kind of item only do not count.
func readHold(raw json.RawMessage) (free []float64, goods string, ok bool) {
	var reply struct {
		Items      []json.RawMessage `json:"items"`
		Containers []struct {
			Free      *float64 `json:"free"`
			Dedicated *bool    `json:"dedicated"`
		} `json:"containers"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Items == nil {
		return nil, "", false
	}
	totals := map[observe.ID]float64{}
	for _, item := range reply.Items {
		var stack struct {
			TypeID   observe.ID `json:"type_id"`
			Quantity float64    `json:"quantity"`
		}
		if json.Unmarshal(item, &stack) == nil {
			totals[stack.TypeID] += stack.Quantity
		}
	}
	var lines []string
	for id, n := range totals {
		lines = append(lines, string(id)+":"+strconv.FormatFloat(n, 'f', 3, 64))
	}
	slices.Sort(lines)
	goods = strings.Join(lines, " ")
	for _, c := range reply.Containers {
		if c.Dedicated == nil || c.Free == nil {
			return nil, goods, true
		}
		if !*c.Dedicated {
			free = append(free, max(0, *c.Free))
		}
	}
	slices.SortFunc(free, func(a, b float64) int { return cmp.Compare(b, a) })
	return free, goods, true
}

// readCargo asks for the cargo and compares it with what the waiting jobs found.
func (e *Engine) readCargo(ctx context.Context) (json.RawMessage, bool) {
	r := e.call(ctx, "list_cargo", nil)
	e.cargoAsked = e.now() // Also after a failure: the other work must not wait for this.
	if r.outcome != executed {
		return nil, false
	}
	free, goods, ok := readHold(r.reply.Raw)
	if !ok {
		return nil, false
	}
	for id, n := range e.noRoom {
		if !n.Known {
			n.Known, n.Free, n.Goods = true, free, goods
		} else if !n.Again {
			n.Again = n.more(free, goods)
		}
		e.noRoom[id] = n
	}
	return r.reply.Raw, true
}

// waitsForRoom reports whether the finished job in m is left there until there is more
// room in the hold.
func (e *Engine) waitsForRoom(m module) bool {
	n, ok := e.noRoom[m.ID]
	return ok && m.Job != nil && n.JobID == m.Job.ID && !n.Again
}

// watchHold reads the hold now and then while a finished job waits for room in it.
func (e *Engine) watchHold(ctx context.Context, modules []module, now time.Time) {
	if e.halted || now.Sub(e.cargoAsked) < TRecheck {
		return
	}
	if slices.ContainsFunc(modules, func(m module) bool { return !e.allowed.bars(m.ID) && e.owns(m) && e.waitsForRoom(m) }) {
		e.readCargo(ctx)
	}
}

// cubic rounds to litres.
func cubic(v float64) string { return strconv.FormatFloat(math.Round(v*1000)/1000, 'f', -1, 64) }

// outOfRoom is called when the game refused a collect for lack of room. The pilot is
// told once for a job. The hold is read at once: what it is compared with later must
// be as near to the refusal as can be.
func (e *Engine) outOfRoom(ctx context.Context, m module, reply gp.Reply) {
	var says struct {
		Required float64 `json:"required"`
		Free     float64 `json:"free"`
	}
	_ = json.Unmarshal(gp.Detail(reply)["game_values"], &says)
	before, told := e.noRoom[m.ID]
	e.noRoom[m.ID] = NoRoom{JobID: m.Job.ID, Required: says.Required}
	if !told || before.JobID != m.Job.ID {
		text := "no room in the hold"
		if says.Required > 0 {
			text += fmt.Sprintf(" (%s m3 needed, %s free in all)", cubic(says.Required), cubic(says.Free))
		}
		e.emit(Decision{Kind: CargoFull, Reason: ReasonNoRoom, ModuleID: m.ID, Recipe: m.Job.Recipe, RecipeID: m.Job.RecipeID, Runs: m.Job.Runs,
			Text: text + ": the output stays in the module until there is more, or until you press continue"})
	}
	e.readCargo(ctx)
}
