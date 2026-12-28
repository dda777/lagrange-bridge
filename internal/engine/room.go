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

// TRoomRetry is after how long without a collect a job that waits for room is tried once
// more, whatever the readings showed: the engine may have missed why it fits by now.
const TRoomRetry = 30 * time.Minute

// maxApart is how many collects in a row may fail although the cargo has more room than
// the game says. After that the two count differently, and they are not compared.
const maxApart = 3

// NoRoom is a finished job whose output the game did not put into the hold for lack of
// room. It is collected again after a later reading has shown more room, when the pilot
// asks to go on, or after TRoomRetry.
type NoRoom struct {
	JobID string
	// Required is the room the game asked for, in m3, or 0 if it did not say.
	Required float64
	// Total is the free room the game named in the refusal, for the whole hold, nil if it
	// did not. Room made before the first reading shows only against this.
	Total *float64
	// At is when the game refused.
	At time.Time
	// Apart counts the refusals in a row for which the last reading had shown more.
	Apart int
	// Known: the hold was read since the refusal. Free and Goods are of that reading.
	Known bool
	// Free is the room of each container, the most first. nil: it was not told.
	Free []float64
	// Goods stands for what lies in the hold, whatever its order and stacks.
	Goods string
	// Again: there is more room since, so one more collect is due.
	Again bool
	// Late: it is due only because it has waited for long, and is told again if it fails.
	Late bool
}

// madeRoom reports whether the hold has more room than the game named when it refused.
func (n NoRoom) madeRoom(h room) bool {
	if n.Total == nil || h.free == nil || n.Apart >= maxApart {
		return false
	}
	return h.total-*n.Total >= n.step() || *n.Total < n.Required && h.total >= n.Required
}

func (n NoRoom) step() float64 {
	if n.Required > 0 {
		return min(roomStep, n.Required/2)
	}
	return roomStep
}

// more reports whether the hold may take now what it did not take at the first reading.
func (n NoRoom) more(h room) bool {
	free := h.free
	if n.Free == nil || free == nil {
		return h.goods != n.Goods
	}
	step := n.step()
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

// room is what a reply to list_cargo says about the room.
type room struct {
	// free is as in NoRoom. A container filled past its room has none.
	free []float64
	// total is their sum, less what such a container has too much.
	total float64
	goods string
}

// readHold reads a reply to list_cargo. free is nil unless every container tells its
// room; those for one kind of item only do not count.
func readHold(raw json.RawMessage) (h room, ok bool) {
	var reply struct {
		Items      []json.RawMessage `json:"items"`
		Containers []struct {
			Free      *float64 `json:"free"`
			Dedicated *bool    `json:"dedicated"`
		} `json:"containers"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Items == nil {
		return room{}, false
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
	h.goods = strings.Join(lines, " ")
	for _, c := range reply.Containers {
		if c.Dedicated == nil || c.Free == nil {
			return room{goods: h.goods}, true
		}
		if !*c.Dedicated {
			h.free = append(h.free, max(0, *c.Free))
			h.total += *c.Free
		}
	}
	slices.SortFunc(h.free, func(a, b float64) int { return cmp.Compare(b, a) })
	return h, true
}

// readCargo asks for the cargo and compares it with what the waiting jobs found.
func (e *Engine) readCargo(ctx context.Context) (json.RawMessage, bool) {
	r := e.call(ctx, "list_cargo", nil)
	e.cargoAsked = e.now() // Also after a failure: the other work must not wait for this.
	if r.outcome != executed {
		return nil, false
	}
	h, ok := readHold(r.reply.Raw)
	if !ok {
		return nil, false
	}
	e.roomShown = h.total
	for id, n := range e.noRoom {
		if !n.Again {
			n.Again = n.madeRoom(h) || n.Known && n.more(h)
			if !n.Again && e.cargoAsked.Sub(n.At) >= TRoomRetry {
				n.Again, n.Late = true, true
			}
		}
		if !n.Known {
			n.Known, n.Free, n.Goods = true, h.free, h.goods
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
// told once for a job, and after each late try. The hold is read at once: the pilot may
// just have made room.
func (e *Engine) outOfRoom(ctx context.Context, m module, reply gp.Reply) {
	var says struct {
		Required float64  `json:"required"`
		Free     *float64 `json:"free"`
	}
	_ = json.Unmarshal(gp.Detail(reply)["game_values"], &says)
	before, told := e.noRoom[m.ID]
	told = told && before.JobID == m.Job.ID
	n := NoRoom{JobID: m.Job.ID, Required: says.Required, Total: says.Free, At: e.now()}
	if told && says.Free != nil && e.roomShown-*says.Free >= n.step() {
		n.Apart = before.Apart + 1
	}
	e.noRoom[m.ID] = n
	if !told || before.Late {
		text := "no room in the hold"
		if says.Required > 0 && says.Free != nil {
			text += fmt.Sprintf(" (%s m3 needed, %s free in all)", cubic(says.Required), cubic(*says.Free))
		}
		e.emit(Decision{Kind: CargoFull, Reason: ReasonNoRoom, ModuleID: m.ID, Recipe: m.Job.Recipe, RecipeID: m.Job.RecipeID, Runs: m.Job.Runs,
			Text: text + ": the output is collected as soon as there is room; the Collect button on the module does it too"})
	}
	e.readCargo(ctx)
}
