package remote

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dda777/lagrange-bridge/internal/statefile"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFileStoreKeepsTheLatestCalls(t *testing.T) {
	dir := t.TempDir()
	s := NewFileStore(dir)
	at := time.Unix(1_700_000_000, 0).UTC()
	save := func(e Entry) {
		t.Helper()
		e.At = at
		if err := s.Save(e); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 700 {
		id := fmt.Sprintf("c%d", i)
		save(Entry{ID: id, Command: "list_cargo"})
		save(Entry{ID: id, Command: "list_cargo", Kind: "ok", Reply: json.RawMessage(`{"items":[1]}`)})
	}
	save(Entry{ID: "a", Command: "start_job"})
	save(Entry{ID: "a", Command: "start_job", Kind: "ok", Reply: json.RawMessage(`{"job_id":5}`)})
	save(Entry{ID: "b", Command: "collect_output"})

	got, err := NewFileStore(dir).Load()
	if err != nil || len(got) != keptIDs {
		t.Fatal(len(got), err)
	}
	read, action, open := got[keptIDs-3], got[keptIDs-2], got[keptIDs-1]
	if read.ID != "c699" || read.Kind != "ok" || read.Reply != nil || read.Reason == "" {
		t.Errorf("%+v", read)
	}
	if action.ID != "a" || string(action.Reply) != `{"job_id":5}` || !action.At.Equal(at) || open.ID != "b" || open.Kind != "" {
		t.Errorf("%+v %+v", action, open)
	}
	data, _ := os.ReadFile(filepath.Join(dir, storeName))
	if lines := strings.Count(string(data), "\n"); lines > maxLines+1 {
		t.Errorf("%d lines", lines)
	}
}

func TestFileStoreAfterACrash(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, storeName)
	os.WriteFile(path, []byte(`{"id":"a","command":"start_job","at":"2026-12-27T00:00:00Z"}`+"\n"+`{"id":"a","command":"start_job","at":"2026-12-27T00:00:00Z","kind":"o`), 0o600)
	s := NewFileStore(dir)
	got, err := s.Load()
	if err != nil || len(got) != 1 || got[0].ID != "a" || got[0].Kind != "" {
		t.Fatalf("%+v %v", got, err)
	}
	// The next entry must not end up on the torn line.
	if err := s.Save(Entry{ID: "b", Command: "start_job"}); err != nil {
		t.Fatal(err)
	}
	if got, err := NewFileStore(dir).Load(); err != nil || len(got) != 2 || got[1].ID != "b" {
		t.Errorf("%+v %v", got, err)
	}
}

func TestFileStoreErrors(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, storeName), 0o700); err != nil {
		t.Fatal(err)
	}
	s := NewFileStore(dir)
	if _, err := s.Load(); err == nil {
		t.Error("a folder was read")
	}
	if s.Save(Entry{ID: "a"}) == nil || len(s.entries) != 0 {
		t.Error("saved into a folder")
	}
}

func TestAGarbageListIsNotAnEmptyOne(t *testing.T) {
	const good = `{"id":"a","command":"start_job","at":"2026-12-27T00:00:00Z"}`
	for name, data := range map[string]string{
		"garbage":            "\x00\x00\x00\nxyz\n",
		"in the middle":      good + "\nxyz\n" + good + "\n",
		"first of two":       "{\n" + good + "\n",
		"no id":              "{}\n" + good + "\n",
		"before a torn line": "xyz\n{\"id\":",
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, storeName), []byte(data), 0o600)
		if got, err := NewFileStore(dir).Load(); err == nil {
			t.Errorf("%s: read as %+v", name, got)
		}
	}
	// The last line may be a torn write, with or without its end; it goes away
	// with the next save.
	for _, torn := range []string{`{"id":`, "xyz\n"} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, storeName), []byte(good+"\n"+torn), 0o600)
		s := NewFileStore(dir)
		if got, err := s.Load(); err != nil || len(got) != 1 {
			t.Fatalf("%q: %+v %v", torn, got, err)
		}
		if err := s.Save(Entry{ID: "b", Command: "start_job"}); err != nil {
			t.Fatal(err)
		}
		if got, err := NewFileStore(dir).Load(); err != nil || len(got) != 2 {
			t.Errorf("%q: %+v %v", torn, got, err)
		}
	}
}

func TestAnActionIsSynced(t *testing.T) {
	var synced int
	var fail error
	defer func(sync func(*os.File) error) { statefile.Sync = sync }(statefile.Sync)
	statefile.Sync = func(*os.File) error { synced++; return fail }
	s := NewFileStore(t.TempDir())
	if err := s.Save(Entry{ID: "a", Command: "list_cargo"}); err != nil || synced != 0 {
		t.Errorf("a reading: %d %v", synced, err)
	}
	if err := s.Save(Entry{ID: "b", Command: "start_job"}); err != nil || synced != 1 {
		t.Errorf("an action: %d %v", synced, err)
	}
	fail = errors.New("disk")
	if s.Save(Entry{ID: "c", Command: "start_job"}) == nil {
		t.Error("an action that may be forgotten")
	}
}
