package remote

import (
	"encoding/json"
	"fmt"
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
