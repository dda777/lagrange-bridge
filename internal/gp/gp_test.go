package gp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
)

var _ Caller = Exec{}

func TestCallPassesTheCommandAndReturnsTheReply(t *testing.T) {
	for _, command := range []string{"list_industry", "list_cargo", "get_ship_state"} {
		t.Run(command, func(t *testing.T) {
			path := "testdata/" + command + ".json"
			f := newFake(t, map[string]string{"GP_FILE": path})
			r, err := f.exec().Call(context.Background(), command, nil)
			if Kind(r, err) != OK || Reason(r) != "" {
				t.Fatalf("kind=%v reason=%q err=%v", Kind(r, err), Reason(r), err)
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(r.Raw, bytes.TrimSpace(want)) {
				t.Errorf("reply differs from %s", path)
			}
			if got, _ := f.request(); got != command {
				t.Errorf("command=%q", got)
			}
			wantArgv := "--program Lagrange --groups industry,cargo,ship,nav,api call-json"
			if got := f.argv(); !slices.Equal(got, []string{wantArgv}) {
				t.Errorf("argv=%q", got)
			}
		})
	}
}

func TestCallUsesTheConfiguredProgramAndGroups(t *testing.T) {
	f := newFake(t, map[string]string{"GP_STDOUT": `{}`})
	e := f.exec()
	e.Command = append(e.Command, "wrapper-arg")
	e.Program, e.Groups = "Other", "industry"
	if _, err := e.Call(context.Background(), "list_industry", nil); err != nil {
		t.Fatal(err)
	}
	if got := f.argv(); !slices.Equal(got, []string{"wrapper-arg --program Other --groups industry call-json"}) {
		t.Errorf("argv=%q", got)
	}
}

func TestLargeIDsAreSentAndReceivedUnchanged(t *testing.T) {
	f := newFake(t, map[string]string{"GP_FILE": "testdata/list_industry.json"})
	sent := map[string]json.RawMessage{
		"module_id": json.RawMessage(`"9223372036854775001"`),
		"recipe_id": json.RawMessage(`9223372036854775807`),
		"item_ids":  json.RawMessage(`["9223372036854775001",720000000001]`),
		"runs":      json.RawMessage(`3`),
	}
	e := f.exec()
	e.Produce = true
	r, err := e.Call(context.Background(), "start_job", sent)
	if err != nil {
		t.Fatal(err)
	}
	_, got := f.request()
	for key, want := range sent {
		if !bytes.Equal(got[key], want) {
			t.Errorf("%s sent as %s, want %s", key, got[key], want)
		}
	}
	if !bytes.Contains(r.Raw, []byte(`"9223372036854775001"`)) {
		t.Error("the large id changed in the reply")
	}
}

func TestRefusedCommandsStartNoProcess(t *testing.T) {
	f := newFake(t, map[string]string{"GP_STDOUT": `{}`})
	var records []Record
	e := f.exec()
	e.OnCall = func(r Record) { records = append(records, r) }
	for _, c := range []struct {
		command string
		args    map[string]json.RawMessage
		want    error
	}{
		{"jettison", nil, allow.ErrNotAllowed},
		{"start_job", nil, allow.ErrProduceOff},
		{"list_cargo", map[string]json.RawMessage{"character": json.RawMessage(`"x"`)}, allow.ErrBadArgument},
		{"list_cargo", map[string]json.RawMessage{"name": json.RawMessage(`{`)}, allow.ErrBadArgument},
	} {
		r, err := e.Call(context.Background(), c.command, c.args)
		if !errors.Is(err, c.want) || Kind(r, err) != NotSent {
			t.Errorf("%s: err=%v kind=%v", c.command, err, Kind(r, err))
		}
	}
	if got := f.argv(); got != nil {
		t.Errorf("processes started: %q", got)
	}
	if len(records) != 4 {
		t.Fatalf("records=%d", len(records))
	}
	for _, r := range records {
		if !r.Refused || r.Kind != NotSent || r.Reason == "" || r.At.IsZero() {
			t.Errorf("record %+v", r)
		}
	}
	if string(records[2].Args) != `{"character":"x"}` {
		t.Errorf("args=%s", records[2].Args)
	}
}

func TestEveryCallIsRecorded(t *testing.T) {
	f := newFake(t, map[string]string{"GP_STDOUT": `{"code":"game_error","data":{"code":"game_error","detail":{"reason":"busy"}}}`})
	var records []Record
	e := f.exec()
	e.Produce = true
	e.OnCall = func(r Record) { records = append(records, r) }
	args := map[string]json.RawMessage{"module_id": json.RawMessage(`7`)}
	if _, err := e.Call(context.Background(), "pause_job", args); err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("records=%d", len(records))
	}
	r := records[0]
	if r.Command != "pause_job" || string(r.Args) != `{"module_id":7}` || r.Kind != Game || r.Reason != "busy" || r.Refused || r.Duration <= 0 {
		t.Errorf("record %+v", r)
	}
}

func TestReplies(t *testing.T) {
	cases := []struct {
		name           string
		stdout, stderr string
		kind           ErrKind
		reason         string
	}{
		{"success", `{"items":[]}`, "", OK, ""},
		{"pipe_error", `{"code":"pipe_error","message":"x"}`, "", Pipe, "pipe_error"},
		{"nested pipe_error", `{"code":"error","data":{"code":"pipe_error"}}`, "", Pipe, "pipe_error"},
		{"error text only", `{"error":"cannot connect"}`, "", Pipe, "error"},
		{"busy", `{"code":"game_error","data":{"code":"game_error","detail":{"reason":"busy"}}}`, "", Game, "busy"},
		{"game error without reason", `{"code":"game_error","data":{"code":"game_error"}}`, "", Game, "game_error"},
		{"no client", `{"code":"no_client"}`, "", NoClient, "no_client"},
		{"no character", `{"code":"no_character"}`, "", NoCharacter, "no_character"},
		{"not paired", `{"code":"not_paired"}`, "", NotPaired, "not_paired"},
		{"scope", `{"code":"scope_denied","data":{"code":"scope_denied"}}`, "", ScopeDenied, "scope_denied"},
		{"protocol", `{"code":"protocol_mismatch"}`, "", ProtocolMismatch, "protocol_mismatch"},
		{"unknown code", `{"code":"surprise"}`, "", Game, "surprise"},
		{"error in stderr", "", "wine: noise\n{\"code\":\"no_client\"}\n\n", NoClient, "no_client"},
		{"empty", "", "", Pipe, "bad_reply"},
		{"not JSON", "Traceback", "boom", Pipe, "bad_reply"},
		{"array", `[1]`, "", Pipe, "bad_reply"},
		{"cut off", `{"items":[`, "", Pipe, "bad_reply"},
		{"success in stderr is not a reply", "", `{"level":"info"}`, Pipe, "bad_reply"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, map[string]string{"GP_STDOUT": c.stdout, "GP_STDERR": c.stderr, "GP_EXIT": "1"})
			r, err := f.exec().Call(context.Background(), "list_industry", nil)
			if got := Kind(r, err); got != c.kind {
				t.Errorf("kind=%v want %v (err=%v)", got, c.kind, err)
			}
			if got := Reason(r); got != c.reason {
				t.Errorf("reason=%q want %q", got, c.reason)
			}
		})
	}
}

func TestDetail(t *testing.T) {
	r := Reply{Raw: json.RawMessage(`{"code":"game_error","data":{"code":"game_error","detail":{"reason":"too_many_runs","max_runs":4}}}`)}
	if got := string(Detail(r)["max_runs"]); got != "4" {
		t.Errorf("max_runs=%q", got)
	}
	if Detail(Reply{}) != nil || Detail(Reply{Raw: json.RawMessage(`{"items":[]}`)}) != nil {
		t.Error("detail of a reply without one must be nil")
	}
}

func TestHungProcessIsKilledAfterTheTimeout(t *testing.T) {
	f := newFake(t, map[string]string{"GP_SLEEP": "30s", "GP_STDOUT": `{}`})
	e := f.exec()
	e.Timeout = 500 * time.Millisecond
	start := time.Now()
	r, err := e.Call(context.Background(), "list_industry", nil)
	if !errors.Is(err, ErrTimeout) || Kind(r, err) != Pipe {
		t.Errorf("err=%v kind=%v", err, Kind(r, err))
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("call took %v", d)
	}
}

func TestMissingProgram(t *testing.T) {
	for _, command := range [][]string{nil, {t.TempDir() + "/absent"}} {
		r, err := Exec{Command: command}.Call(context.Background(), "list_industry", nil)
		if err == nil || Kind(r, err) != Pipe {
			t.Errorf("%v: err=%v kind=%v", command, err, Kind(r, err))
		}
	}
}

func TestKindNames(t *testing.T) {
	var names []string
	for k := OK; k <= NotSent; k++ {
		names = append(names, k.String())
	}
	want := "ok pipe no_client no_character not_paired scope_denied protocol_mismatch game not_sent"
	if got := strings.Join(names, " "); got != want {
		t.Errorf("names=%q", got)
	}
}
