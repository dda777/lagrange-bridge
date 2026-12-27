package remote

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/statefile"
)

const (
	storeName = "calls.jsonl"
	// maxLines is when the file is written anew with the latest entries only.
	maxLines = 1000
	// maxSavedReply bounds a reply on the disk: those of actions are short.
	maxSavedReply = 16 << 10
)

// FileStore keeps the entries in calls.jsonl in its folder: one line when a call
// starts and one when it ends. Only the replies of production commands are
// written, as the others say nothing worth keeping.
type FileStore struct {
	path string
	// entries are the latest ones, as Load would give them.
	entries []Entry
	lines   int
	// torn: the file may end within a line.
	torn bool
}

func NewFileStore(dir string) *FileStore { return &FileStore{path: filepath.Join(dir, storeName)} }

// Load reads the file. A line cut short by a crash is of an entry that was still
// being saved: either the call had not started yet, or its end is not known. That
// can only be the last one. Any other line that cannot be read is an error: an
// id that is lost could be executed twice.
func (s *FileStore) Load() ([]Entry, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.entries, s.lines, s.torn = nil, 0, len(data) > 0 && data[len(data)-1] != '\n'
	lines := bytes.Split(bytes.TrimRight(data, "\n"), []byte("\n"))
	for i, line := range lines {
		if len(line) == 0 {
			continue
		}
		s.lines++
		var e Entry
		switch {
		case json.Unmarshal(line, &e) == nil && e.ID != "":
			s.keep(e)
		case i == len(lines)-1:
			// The next save writes the file anew, without it.
			s.torn = true
		default:
			return nil, fmt.Errorf("line %d of %s cannot be read", i+1, storeName)
		}
	}
	return slices.Clone(s.entries), nil
}

func (s *FileStore) keep(e Entry) {
	if i := slices.IndexFunc(s.entries, func(old Entry) bool { return old.ID == e.ID }); i >= 0 {
		s.entries[i] = e
		return
	}
	s.entries = append(s.entries, e)
	if over := len(s.entries) - keptIDs; over > 0 {
		s.entries = slices.Delete(s.entries, 0, over)
	}
}

func (s *FileStore) Save(e Entry) error {
	class, _ := allow.ClassOf(e.Command)
	if e.Kind != "" && len(e.Reply) > 0 && (class != allow.Produce || len(e.Reply) > maxSavedReply) {
		e.Reply, e.Reason = nil, "the reply is no longer kept"
	}
	before := slices.Clone(s.entries)
	s.keep(e)
	err := s.write(e, class == allow.Produce)
	if err != nil {
		s.entries = before
	}
	return err
}

func (s *FileStore) write(e Entry, sync bool) error {
	if s.torn || s.lines >= maxLines {
		var all bytes.Buffer
		for _, entry := range s.entries {
			line, err := json.Marshal(entry)
			if err != nil {
				return err
			}
			all.Write(append(line, '\n'))
		}
		if err := statefile.Write(s.path, all.Bytes()); err != nil {
			return err
		}
		s.lines, s.torn = len(s.entries), false
		return nil
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	// A power cut may forget a reading but not an action.
	if err == nil && sync {
		err = statefile.Sync(f)
	}
	if err = errors.Join(err, f.Close()); err != nil {
		s.torn = true
		return err
	}
	s.lines++
	return nil
}
