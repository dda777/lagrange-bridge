package journal

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
)

func TestEveryGameCallIsWritten(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	j := New(dir)
	// The path does not exist: the call fails, the refused one starts nothing.
	e := gp.Exec{Command: []string{filepath.Join(dir, "no-such-program")}, OnCall: j.Record}
	e.Call(context.Background(), "list_industry", nil)
	e.Call(context.Background(), "jettison", map[string]json.RawMessage{"item_id": json.RawMessage(`1`)})

	lines, err := Tail(dir, 10)
	if err != nil || len(lines) != 2 {
		t.Fatalf("%q %v", lines, err)
	}
	var first, second Entry
	if json.Unmarshal([]byte(lines[0]), &first) != nil || json.Unmarshal([]byte(lines[1]), &second) != nil {
		t.Fatalf("%q", lines)
	}
	if first.Command != "list_industry" || first.Kind != "pipe" || first.Reason == "" || first.At.IsZero() {
		t.Errorf("%+v", first)
	}
	if second.Command != "jettison" || second.Kind != "not_sent" || !second.Refused || string(second.Args) != `{"item_id":1}` {
		t.Errorf("%+v", second)
	}
	info, err := os.Stat(filepath.Join(dir, "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
}

func TestRotationKeepsOneOldFile(t *testing.T) {
	dir := t.TempDir()
	j := New(dir)
	big := strings.Repeat("x", 1<<20)
	for i := range 12 {
		if err := j.Write(Entry{At: time.Unix(int64(i), 0), Command: "c", Reason: big}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"journal.jsonl", "journal.jsonl.1"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Size() > maxSize {
			t.Errorf("%s: %v", name, err)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("%d files", len(entries))
	}
}

func TestTailSpansTheRotation(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "journal.jsonl.1"), []byte("a\nb\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "journal.jsonl"), []byte("c\n"), 0o600)
	if got, err := Tail(dir, 2); err != nil || strings.Join(got, " ") != "b c" {
		t.Errorf("%q %v", got, err)
	}
	if got, err := Tail(t.TempDir(), 2); err != nil || len(got) != 0 {
		t.Errorf("empty: %q %v", got, err)
	}
}

func TestExitStatusOfAnEndedProgramIsAlwaysWritten(t *testing.T) {
	dir := t.TempDir()
	j := New(dir)
	j.Record(gp.Record{Command: "events", Ended: true})
	j.Record(gp.Record{Command: "list_industry"})
	j.Record(gp.Record{Command: "events", ExitCode: -1})
	lines, err := Tail(dir, 10)
	if err != nil || len(lines) != 3 {
		t.Fatalf("%q %v", lines, err)
	}
	if !strings.Contains(lines[0], `"exit":0`) || strings.Contains(lines[1], `"exit"`) || !strings.Contains(lines[2], `"exit":-1`) {
		t.Errorf("%q", lines)
	}
}

func TestTheSourceIsWritten(t *testing.T) {
	dir := t.TempDir()
	j := New(dir)
	j.Record(gp.Record{Command: "list_cargo", Source: "server"})
	j.Record(gp.Record{Command: "list_cargo"})
	lines, err := Tail(dir, 2)
	if err != nil || !strings.Contains(lines[0], `"source":"server"`) || strings.Contains(lines[1], "source") {
		t.Errorf("%q %v", lines, err)
	}
}
