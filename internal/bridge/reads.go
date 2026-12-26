package bridge

import (
	"context"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/observe"
	"github.com/dda777/lagrange-bridge/internal/site"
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
	if ctx.Err() != nil {
		return reply, readRefused
	}
	switch kind := gp.Kind(reply, err); kind {
	case gp.OK:
		return reply, readOK
	case gp.NoClient, gp.NoCharacter:
		return reply, readClosed
	case gp.NotPaired, gp.ScopeDenied, gp.ProtocolMismatch:
		l.gameAfter = l.now().Add(blockedFor)
		l.setGame("cannot read the game: " + kind.String() + ", " + advice[kind])
		return reply, readBlocked
	case gp.Pipe:
		reason := gp.Reason(reply)
		if err != nil {
			reason = err.Error()
		}
		l.setGame("cannot read the game: " + reason)
		return reply, readPipe
	default:
		l.setGame("the game refused " + command + ": " + gp.Reason(reply))
		return reply, readRefused
	}
}

// collect reads the game and builds the snapshot of this cycle, or nil if there
// is nothing honest to send. A wait of 0 means the usual interval.
func (l *Loop) collect(ctx context.Context) (*site.Snapshot, time.Duration) {
	if l.now().Before(l.gameAfter) {
		return l.heartbeat(), closedEvery
	}
	// While the game is known to be open, list_industry itself tells that it
	// closed: `ghostprotocol list` is not started. After a game that did not
	// answer it is asked again.
	if l.game != gameOpen || l.backoff > 0 {
		clients, err := l.Clients(ctx)
		if err != nil {
			l.stopEvents()
			l.setGame("cannot read the game: " + err.Error())
			return l.heartbeat(), closedEvery
		}
		if clients == 0 {
			return l.closed(), closedEvery
		}
	}

	reply, result := l.read(ctx, "list_industry")
	var modules []observe.Module
	var err error
	if result == readOK {
		if modules, err = observe.ParseIndustry(reply.Raw); err != nil {
			l.setGame("cannot read the game: " + err.Error())
			result = readPipe
		}
	}
	switch result {
	case readClosed:
		return l.closed(), closedEvery
	case readBlocked:
		l.stopEvents()
		return l.heartbeat(), closedEvery
	case readPipe:
		return nil, l.backOff()
	case readRefused:
		return nil, 0
	}

	now := l.now()
	if l.game == gameClosed {
		l.pushEvent(now, "game_opened", nil)
	}
	l.game = gameOpen
	events := observe.Diff(l.modules, modules, now)
	l.modules = modules
	for _, e := range events {
		l.pushEvent(e.At, e.Kind, e.Data)
		if e.Kind != observe.ModuleOffline {
			l.cargoRead = time.Time{}
		}
	}
	l.startEvents(ctx)
	industry, industryAt := reply.Raw, now.UnixMilli()

	result = readOK
	if l.cargoRead.IsZero() || !now.Before(l.cargoRead.Add(cargoEvery)) {
		result = l.readCargoAndShip(ctx)
	}
	var wait time.Duration
	switch result {
	case readClosed:
		return l.closed(), closedEvery
	case readBlocked:
		l.stopEvents()
		return l.heartbeat(), closedEvery
	case readPipe:
		// The industry is fresh, so it goes out with the cargo read before.
		wait = l.backOff()
	case readOK:
		l.backoff = 0
		l.setGame("running")
	case readRefused:
		// The industry was read and the game answers: try these again in a
		// minute, not with every cycle.
		l.cargoRead = now
		l.backoff = 0
	}

	snapshot := l.heartbeat()
	snapshot.Game = "running"
	snapshot.Ship = l.ship
	snapshot.Industry, snapshot.IndustryAt = industry, &industryAt
	snapshot.Cargo, snapshot.CargoAt = l.cargo, l.cargoAt
	return snapshot, wait
}

func (l *Loop) readCargoAndShip(ctx context.Context) outcome {
	cargo, result := l.read(ctx, "list_cargo")
	if result != readOK {
		return result
	}
	at := l.now().UnixMilli()
	l.cargo, l.cargoAt = cargo.Raw, &at
	ship, result := l.read(ctx, "get_ship_state")
	if result != readOK {
		return result
	}
	if s, ok := shipFrom(ship.Raw); ok {
		l.ship = s
	}
	l.cargoRead = l.now()
	return readOK
}

// closed notes that there is no game and gives the heartbeat.
func (l *Loop) closed() *site.Snapshot {
	if l.game == gameOpen {
		l.pushEvent(l.now(), "game_closed", nil)
	}
	l.game = gameClosed
	// What was read may belong to another character by the time it is back.
	l.cargo, l.cargoAt, l.cargoRead, l.ship = nil, nil, time.Time{}, nil
	l.backoff = 0
	l.stopEvents()
	l.setGame("closed")
	return l.heartbeat()
}

// backOff gives the next pause after a game that did not answer: 30, 60, 120 s.
func (l *Loop) backOff() time.Duration {
	l.backoff = min(max(pipeFirst, 2*l.backoff), pipeMax)
	return l.backoff
}
