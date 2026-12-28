// Package journal keeps a local record of what the bridge asked the game.
// It holds no replies.
package journal

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
)

const (
	name    = "journal.jsonl"
	oldName = name + ".1"
	maxSize = 5 << 20
)

// Entry is one line of the journal.
type Entry struct {
	At      time.Time       `json:"at"`
	Command string          `json:"command"`
	Args    json.RawMessage `json:"args,omitempty"`
	Kind    string          `json:"kind,omitempty"`
	Reason  string          `json:"reason,omitempty"`
	Refused bool            `json:"refused,omitempty"`
	// Source is "server" for a call the engine on the site asked for and "pilot"
	// for one the pilot clicked there.
	Source string `json:"source,omitempty"`
	// ExitCode is -1 if no process exited by itself. It is nil, and left out,
	// for a line about no process and for a status of 0 nobody asks about.
	ExitCode   *int  `json:"exit,omitempty"`
	DurationMS int64 `json:"ms,omitempty"`
}

// Journal appends to <dir>/journal.jsonl. It is safe for concurrent use.
type Journal struct {
	dir string
	mu  sync.Mutex
}

func New(dir string) *Journal { return &Journal{dir: dir} }

// Write appends one line. A file that would pass 5 MiB is renamed to
// journal.jsonl.1 first, replacing the previous one.
func (j *Journal) Write(e Entry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := os.MkdirAll(j.dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(j.dir, name)
	if info, err := os.Stat(path); err == nil && info.Size()+int64(len(line)) > maxSize {
		if err := os.Rename(path, filepath.Join(j.dir, oldName)); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(line)
	return errors.Join(err, f.Close())
}

// Record writes a game call; it is made to be gp.Exec.OnCall. A journal that
// cannot be written does not stop the bridge.
func (j *Journal) Record(r gp.Record) {
	e := Entry{
		At: r.At, Command: r.Command, Args: r.Args, Kind: r.Kind.String(), Reason: r.Reason,
		Refused: r.Refused, Source: r.Source, DurationMS: r.Duration.Milliseconds(),
	}
	if r.ExitCode != 0 || r.Ended {
		e.ExitCode = &r.ExitCode
	}
	_ = j.Write(e)
}

// Tail returns up to the last n lines of the journal in dir.
func Tail(dir string, n int) ([]string, error) {
	var lines []string
	for _, file := range []string{oldName, name} {
		data, err := os.ReadFile(filepath.Join(dir, file))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if text := strings.TrimRight(string(data), "\n"); text != "" {
			lines = append(lines, strings.Split(text, "\n")...)
		}
	}
	return lines[max(0, len(lines)-max(0, n)):], nil
}
