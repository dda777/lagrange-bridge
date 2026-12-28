package bridge

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/observe"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

type gameState int

const (
	gameUnknown gameState = iota
	gameOpen
	gameClosed
)

// outcome is what a read means for the rest of the cycle.
type outcome int

const (
	readOK outcome = iota
	// readClosed: there is no game to read.
	readClosed
	// readBlocked: the game cannot be read until the pilot does something.
	readBlocked
	// readPipe: the game did not answer.
	readPipe
	// readRefused: the game said no this time.
	readRefused
)

var advice = map[gp.ErrKind]string{
	gp.NotPaired:        "run `lagrange-bridge pair` and click Allow in the game",
	gp.ScopeDenied:      "run `lagrange-bridge pair` again and click Allow in the game",
	gp.ProtocolMismatch: "ghostprotocol and the game are of different versions, update the game",
}

// read makes one game call; it is not repeated within a cycle.
func (l *Loop) read(ctx context.Context, command string) (gp.Reply, outcome) {
	l.keepStatusFresh()
	reply, err := l.GP.Call(ctx, command, nil)
	return reply, l.classify(ctx, command, reply, err)
}

// classify tells what an answer to a reading means and notes it.
func (l *Loop) classify(ctx context.Context, command string, reply gp.Reply, err error) outcome {
	if ctx.Err() != nil {
		return readRefused
	}
	switch kind := gp.Kind(reply, err); kind {
	case gp.OK:
		return readOK
	case gp.NoClient, gp.NoCharacter:
		return readClosed
	case gp.NotPaired, gp.ScopeDenied, gp.ProtocolMismatch:
		l.block()
		what := advice[kind]
		if l.Produce != nil {
			// Pairing without the flags of this run would take rights away.
			what = strings.Replace(what, "lagrange-bridge pair", l.Produce.Gate.PairCommand(), 1)
		}
		l.setGame("cannot read the game: " + kind.String() + ", " + what)
		return readBlocked
	case gp.Pipe:
		reason := gp.Reason(reply)
		if err != nil {
			reason = err.Error()
		}
		l.setGame("cannot read the game: " + reason)
		return readPipe
	default:
		l.setGame("the game refused " + command + ": " + gp.Reason(reply))
		return readRefused
	}
}

// block leaves the game alone for blockedFor. Nothing may act until a cycle has
// read the game again, and what that cycle reads is all new.
func (l *Loop) block() {
	l.gameAfter = l.now().Add(blockedFor)
	l.unreadable = true
	l.cargoRead, l.engineRead = time.Time{}, time.Time{}
	l.forgetNearby()
	if l.Produce != nil {
		l.Produce.Gate.Block()
	}
}

// unblock lets actions through again: the game has been read.
func (l *Loop) unblock() {
	if l.Produce != nil {
		l.Produce.Gate.Unblock()
	}
}

// collect reads the game and builds the snapshot of this cycle. Without a fresh
// reading the site still gets the last one, with its own times, so that it
// knows the bridge is alive and how old the data is. A wait of 0 means the
// usual interval.
func (l *Loop) collect(ctx context.Context) (*site.Snapshot, time.Duration) {
	if now := l.now(); now.Before(l.gameAfter) {
		return l.lastReading(), min(closedEvery, l.gameAfter.Sub(now))
	}
	// While the game is known to be open, list_industry itself tells that it
	// closed: `ghostprotocol list` is not started. After a game that did not
	// answer it is asked again.
	if l.game != gameOpen || l.backoff > 0 {
		l.keepStatusFresh()
		clients, err := l.Clients(ctx)
		if err != nil {
			l.stopEvents()
			l.setGame("cannot read the game: " + err.Error())
			l.unreadable = true
			return l.lastReading(), min(closedEvery, l.backOff())
		}
		if clients == 0 {
			return l.closed(), closedEvery
		}
	}
	l.unreadable = false

	if !l.engineReads() {
		reply, result := l.read(ctx, "list_industry")
		if s, wait, ok := l.takeIndustry(ctx, reply, result, l.now()); !ok {
			return s, wait
		}
	}

	now, result := l.now(), readOK
	if l.cargoRead.IsZero() || !now.Before(l.cargoRead.Add(cargoEvery)) {
		result = l.readCargoAndShip(ctx)
	}
	if result == readOK {
		result = l.readNearby(ctx)
	}
	var wait time.Duration
	switch result {
	case readClosed:
		return l.closed(), closedEvery
	case readBlocked:
		l.stopEvents()
		return l.lastReading(), closedEvery
	case readPipe:
		// The industry is fresh, so it goes out with the cargo read before.
		wait = min(closedEvery, l.backOff())
	case readOK:
		l.backoff = 0
		l.unblock()
		l.setGame("running")
	case readRefused:
		// The industry was read and the game answers: try these again in a
		// minute, not with every cycle.
		l.cargoRead = now
		l.backoff = 0
		l.unblock()
	}
	return l.lastReading(), wait
}

// takeIndustry takes over a reading of the industry, the bridge's own or the
// engine's, made at read. Unless it is a good one, ok is false and the rest is for
// this cycle.
func (l *Loop) takeIndustry(ctx context.Context, reply gp.Reply, result outcome, read time.Time) (s *site.Snapshot, wait time.Duration, ok bool) {
	var modules []observe.Module
	var normalized []byte
	if result == readOK {
		var err error
		if modules, err = observe.ParseIndustry(reply.Raw); err == nil {
			normalized, err = normalizeIndustry(reply.Raw)
		}
		if err != nil {
			l.setGame("cannot read the game: " + err.Error())
			result = readPipe
		}
	}
	switch result {
	case readClosed:
		return l.closed(), closedEvery, false
	case readBlocked:
		l.stopEvents()
		return l.lastReading(), closedEvery, false
	case readPipe:
		return l.lastReading(), min(closedEvery, l.backOff()), false
	case readRefused:
		// The game answered, so the pipe is fine. The next reading comes at the
		// usual time.
		l.backoff = 0
		l.gameAfter = l.now().Add(max(l.poll, minPoll))
		return l.lastReading(), closedEvery, false
	}

	if l.game == gameClosed {
		l.pushEvent(read, "game_opened", nil)
	}
	l.game = gameOpen
	events := observe.Diff(l.modules, modules, read)
	l.modules = modules
	if l.Produce != nil {
		ids := make([]string, len(modules))
		for i, m := range modules {
			ids[i] = m.ID
		}
		l.Produce.Gate.Listed(ids)
	}
	for _, e := range events {
		l.pushEvent(e.At, e.Kind, e.Data)
		if e.Kind != observe.ModuleOffline {
			l.cargoRead = time.Time{}
		}
	}
	l.eventsCount()
	l.startEvents(ctx)
	at := read.UnixMilli()
	l.industry, l.industryAt = normalized, &at
	return nil, 0, true
}

// lastReading is the snapshot of what was read last, each part with the time it
// was read at.
func (l *Loop) lastReading() *site.Snapshot {
	s := l.heartbeat()
	if l.game == gameOpen && !l.unreadable {
		s.Game = "running"
	}
	s.Ship = l.ship
	s.Industry, s.IndustryAt = l.industry, l.industryAt
	s.Cargo, s.CargoAt = l.cargo, l.cargoAt
	if l.takesSpace {
		s.Cargo = l.cargoSpaced
		if l.takesContainers {
			s.Cargo = l.cargoListed
		}
	}
	if s.Cargo != nil {
		s.Cargo = l.accepts.with(s.Cargo)
	}
	if s.Game == "running" {
		l.addNearby(s)
	}
	return s
}

func (l *Loop) readCargoAndShip(ctx context.Context) outcome {
	cargo, result := l.read(ctx, "list_cargo")
	if result != readOK {
		return result
	}
	l.keepCargo(cargo.Raw)
	if result := l.refresh(ctx); result != readOK {
		return result
	}
	ship, result := l.read(ctx, "get_ship_state")
	if result != readOK {
		return result
	}
	if s, ok := shipFrom(ship.Raw); ok {
		l.ship = s
	}
	l.around.place.last = spotFrom(ship.Raw)
	l.cargoRead = l.now()
	return readOK
}

// The notes keepCargo can write about a reading.
const (
	noteUnreadable = iota
	noteSkipped
	noteCut
	cargoNoteKinds
)

// keepCargo keeps the totals of a list_cargo reply. A reply that cannot be read
// leaves the previous ones, with their own time.
func (l *Loop) keepCargo(raw []byte) {
	totals, stats, err := aggregateCargo(raw)
	if err != nil {
		l.noteCargo(noteUnreadable, "not sent", err.Error())
		return
	}
	var skipped, cut string
	if stats.skipped > 0 {
		skipped = "skipped " + strconv.Itoa(stats.skipped) + " rows without a usable type_id or quantity"
	}
	if stats.cut > 0 {
		cut = "more than " + strconv.Itoa(maxCargoRows) + " types, left out the " + strconv.Itoa(stats.cut) + " with the smallest quantity"
	}
	l.noteCargo(noteUnreadable, "", "")
	l.noteCargo(noteSkipped, skipped, "")
	l.noteCargo(noteCut, cut, "")
	at := l.now().UnixMilli()
	l.cargo, l.cargoAt = totals, &at
	l.cargoSpaced, l.cargoListed = withSpace(totals, raw)
	l.accepts.read(raw)
}

// noteCargo writes a note about the cargo unless it is the one of its kind
// written last. An empty state means there is nothing to say any more.
func (l *Loop) noteCargo(kind int, state, detail string) {
	text := state + detail
	if text != "" && text != l.cargoNotes[kind] {
		l.note("cargo", state, detail)
	}
	l.cargoNotes[kind] = text
}

// closed notes that there is no game and gives the heartbeat.
func (l *Loop) closed() *site.Snapshot {
	if l.game == gameOpen {
		l.pushEvent(l.now(), "game_closed", nil)
	}
	l.game = gameClosed
	// What was read may belong to another character by the time it is back.
	l.industry, l.industryAt = nil, nil
	l.cargo, l.cargoSpaced, l.cargoListed, l.cargoAt, l.cargoRead, l.ship = nil, nil, nil, nil, time.Time{}, nil
	l.accepts = accepts{taken: l.accepts.taken}
	l.backoff, l.gameAfter, l.unreadable = 0, time.Time{}, false
	l.forgetCargo()
	l.forgetNearby()
	l.stopEvents()
	l.setGame("closed")
	return l.heartbeat()
}

// backOff leaves the game alone after it did not answer, for 30, 60, 120 s (from
// 10 s on if that was right after an action), and
// returns that pause.
func (l *Loop) backOff() time.Duration {
	first := pipeFirst
	if !l.stalled.IsZero() && wallclock.Since(l.now(), l.stalled) <= stalledFor {
		first = pipeAfterAction
	}
	l.stalled = time.Time{}
	l.backoff = min(max(first, 2*l.backoff), pipeMax)
	l.gameAfter = l.now().Add(l.backoff)
	return l.backoff
}
