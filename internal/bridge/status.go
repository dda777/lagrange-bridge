package bridge

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/dda777/lagrange-bridge/internal/auth"
	"github.com/dda777/lagrange-bridge/internal/journal"
	"github.com/dda777/lagrange-bridge/internal/produce"
)

const (
	statusFile  = "status.json"
	statusEvery = 5 * time.Second
)

// Status is what a running bridge says about itself in status.json.
type Status struct {
	At time.Time `json:"at"`
	// Site is "ok", "offline" or "unlinked".
	Site string `json:"site"`
	// Game is "running", "closed" or why the game cannot be read.
	Game       string     `json:"game"`
	LastPostAt *time.Time `json:"lastPostAt"`
	LastError  string     `json:"lastError"`
	Version    string     `json:"version"`
	// Events says whether game events are flowing; nil means not subscribed.
	Events *EventsStatus `json:"events,omitempty"`
	// Calls says why no call of the site is executed, or is empty.
	Calls string `json:"calls,omitempty"`
	// Production says what the bridge may do in the game; nil means only read.
	Production *produce.Status `json:"production,omitempty"`
	// Stopped is set by the last write of a bridge that ends.
	Stopped bool `json:"stopped,omitempty"`
}

const (
	eventsOK          = "ok"
	eventsStarting    = "starting"
	eventsUnavailable = "unavailable"
	// eventsWaiting: there is no stream and nothing is wrong with it.
	eventsWaiting = "waiting"
)

// EventsStatus is the state of the game's event stream.
type EventsStatus struct {
	// State is "ok", "starting", "waiting" or "unavailable".
	State string     `json:"state"`
	Last  *time.Time `json:"last,omitempty"`
	// Message is why the stream is unavailable.
	Message string `json:"message,omitempty"`
}

// ReadStatus reads the status file of the bridge whose state is in dir.
func ReadStatus(dir string) (Status, error) {
	var s Status
	data, err := os.ReadFile(filepath.Join(dir, statusFile))
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(data, &s)
}

// setSite and setGame record a state and tell of it when it changes.
func (l *Loop) setSite(state, lastError string) {
	if state != l.status.Site {
		l.note("site", state, lastError)
	}
	l.status.Site, l.status.LastError = state, lastError
}

func (l *Loop) setGame(state string) {
	if state != l.status.Game {
		l.note("game", state, "")
	}
	l.status.Game = state
}

func (l *Loop) note(what, state, detail string) {
	text := what + ": " + state
	if detail != "" {
		text += " (" + detail + ")"
	}
	l.logf("%s", text)
	if l.Journal != nil {
		// A journal that cannot be written does not stop the bridge.
		_ = l.Journal.Write(journal.Entry{At: l.now(), Command: "bridge", Reason: text})
	}
}

// writeStatus writes status.json, at most once per 5 s unless forced.
func (l *Loop) writeStatus(force bool) {
	now := l.now()
	if !force && !l.statusWritten.IsZero() && now.Sub(l.statusWritten) < statusEvery {
		return
	}
	s := l.status
	s.At, s.Version = now, l.Version
	if s.Site == "" {
		s.Site = "offline"
	}
	if s.Game == "" {
		s.Game = "starting"
	}
	if l.Produce != nil {
		s.Production = l.Produce.Status()
	}
	// Added here, as every post to the site sets the last error anew.
	if s.LastError == "" && l.eventsFails >= eventsTries && s.Events != nil && s.Events.State == eventsUnavailable {
		s.LastError = "game events are unavailable: " + s.Events.Message
	}
	if err := writeFile(l.StateDir, s); err != nil {
		l.logf("warning: writing the status: %v", err)
	}
	l.statusWritten = now
}

// keepStatusFresh rewrites the status before a call that may be slow, so that
// the bridge does not look stopped.
func (l *Loop) keepStatusFresh() {
	if !l.statusWritten.IsZero() {
		l.writeStatus(false)
	}
}

// stopped writes the last status; err is why the loop ended, or nil.
func (l *Loop) stopped(err error) {
	l.status.Stopped = true
	if err != nil {
		l.status.LastError = err.Error()
		if errors.Is(err, ErrRevoked) || fatalAuth(err) && !errors.Is(err, auth.ErrKeyringUnavailable) {
			l.status.Site = "unlinked"
		}
	}
	l.writeStatus(true)
}

// writeFile replaces status.json in one step.
func writeFile(dir string, s Status) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// CreateTemp makes the file with mode 0600.
	tmp, err := os.CreateTemp(dir, "status-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, statusFile))
}
