package gp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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
		exit           string
		kind           ErrKind
		reason         string
	}{
		{"success", `{"items":[]}`, "", "0", OK, ""},
		{"success body with exit 1", `{"items":[]}`, "", "1", Pipe, "bad_reply"},
		{"null error", `{"error":null,"items":[]}`, "", "0", OK, ""},
		{"null error with exit 1", `{"error":null}`, "", "1", Pipe, "bad_reply"},
		{"failure with exit 0", `{"code":"no_client"}`, "", "0", NoClient, "no_client"},
		{"pipe_error", `{"code":"pipe_error","message":"x"}`, "", "1", Pipe, "pipe_error"},
		{"nested pipe_error", `{"code":"error","data":{"code":"pipe_error"}}`, "", "1", Pipe, "pipe_error"},
		{"error text only", `{"error":"cannot connect"}`, "", "1", Pipe, "error"},
		{"busy", `{"code":"game_error","data":{"code":"game_error","detail":{"reason":"busy"}}}`, "", "1", Game, "busy"},
		{"game error without reason", `{"code":"game_error","data":{"code":"game_error"}}`, "", "1", Game, "game_error"},
		{"no client", `{"code":"no_client"}`, "", "1", NoClient, "no_client"},
		{"no character", `{"code":"no_character"}`, "", "1", NoCharacter, "no_character"},
		{"not paired", `{"code":"not_paired"}`, "", "1", NotPaired, "not_paired"},
		{"scope", `{"code":"scope_denied","data":{"code":"scope_denied"}}`, "", "1", ScopeDenied, "scope_denied"},
		{"protocol", `{"code":"protocol_mismatch"}`, "", "1", ProtocolMismatch, "protocol_mismatch"},
		{"unknown code", `{"code":"surprise"}`, "", "1", Game, "surprise"},
		{"error in stderr", "", "wine: noise\n{\"code\":\"no_client\"}\n\n", "1", NoClient, "no_client"},
		{"empty", "", "", "1", Pipe, "bad_reply"},
		{"not JSON", "Traceback", "boom", "1", Pipe, "bad_reply"},
		{"array", `[1]`, "", "1", Pipe, "bad_reply"},
		{"cut off", `{"items":[`, "", "1", Pipe, "bad_reply"},
		{"success in stderr is not a reply", "", `{"level":"info"}`, "1", Pipe, "bad_reply"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, map[string]string{"GP_STDOUT": c.stdout, "GP_STDERR": c.stderr, "GP_EXIT": c.exit})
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
	if !errors.Is(err, ErrTimeout) || errors.Is(err, ErrNotStarted) || Kind(r, err) != Pipe {
		t.Errorf("err=%v kind=%v", err, Kind(r, err))
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("call took %v", d)
	}
}

func TestMissingProgram(t *testing.T) {
	for _, command := range [][]string{nil, {t.TempDir() + "/absent"}} {
		r, err := Exec{Command: command}.Call(context.Background(), "list_industry", nil)
		if !errors.Is(err, ErrNotStarted) || errors.Is(err, ErrTimeout) || Kind(r, err) != Pipe {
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

func TestCallThatNeverStartedIsNotATimeout(t *testing.T) {
	f := newFake(t, map[string]string{"GP_STDOUT": `{}`})
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	cancelled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	for _, ctx := range []context.Context{expired, cancelled} {
		r, err := f.exec().Call(ctx, "list_industry", nil)
		if !errors.Is(err, ErrNotStarted) || errors.Is(err, ErrTimeout) || Kind(r, err) != Pipe {
			t.Errorf("err=%v kind=%v", err, Kind(r, err))
		}
	}
	if got := f.argv(); got != nil {
		t.Errorf("processes started: %q", got)
	}
}

func TestOversizedOutputKillsTheProcess(t *testing.T) {
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			f := newFake(t, map[string]string{"GP_FLOOD": stream})
			start := time.Now()
			r, err := f.exec().Call(context.Background(), "list_industry", nil)
			if !errors.Is(err, ErrOutputTooLarge) || errors.Is(err, ErrNotStarted) || Kind(r, err) != Pipe || r.Raw != nil {
				t.Errorf("err=%v kind=%v", err, Kind(r, err))
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("call took %v", d)
			}
		})
	}
}

func TestOutputUpToTheLimitIsAccepted(t *testing.T) {
	path := t.TempDir() + "/reply.json"
	reply := `{"pad":"` + strings.Repeat("x", maxStdout-10) + `"}`
	if err := os.WriteFile(path, []byte(reply), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFake(t, map[string]string{"GP_FILE": path, "GP_STDERR": strings.Repeat("x", 1000)})
	r, err := f.exec().Call(context.Background(), "list_industry", nil)
	if err != nil || len(r.Raw) != maxStdout {
		t.Errorf("len=%d err=%v", len(r.Raw), err)
	}
}

func TestExitCodeIsRecorded(t *testing.T) {
	var records []Record
	record := func(r Record) { records = append(records, r) }
	for _, exit := range []string{"0", "3"} {
		f := newFake(t, map[string]string{"GP_STDOUT": `{}`, "GP_EXIT": exit})
		e := f.exec()
		e.OnCall = record
		_, err := e.Call(context.Background(), "list_industry", nil)
		if (exit == "3") != errors.Is(err, ErrExitStatus) {
			t.Errorf("exit %s: err=%v", exit, err)
		}
	}
	Exec{OnCall: record}.Call(context.Background(), "list_industry", nil)
	var codes []int
	for _, r := range records {
		codes = append(codes, r.ExitCode)
	}
	if !slices.Equal(codes, []int{0, 3, -1}) {
		t.Errorf("exit codes %v", codes)
	}
}

func TestRecordsOfRefusedCallsAreBounded(t *testing.T) {
	var got Record
	e := Exec{OnCall: func(r Record) { got = r }}
	long := strings.Repeat(`ї"\`, 5000)
	name, err := json.Marshal(long)
	if err != nil {
		t.Fatal(err)
	}
	e.Call(context.Background(), long, map[string]json.RawMessage{"name": name})
	if len(got.Command) > 64 || len(got.Args) > 4096 || len(got.Reason) > 200 {
		t.Errorf("lengths %d %d %d", len(got.Command), len(got.Args), len(got.Reason))
	}
	for field, value := range map[string]string{"command": got.Command, "args": string(got.Args), "reason": got.Reason} {
		if !strings.Contains(value, truncated) || !utf8.ValidString(value) {
			t.Errorf("%s is not marked or cut inside a character: %q", field, value)
		}
	}
	if !json.Valid(got.Args) {
		t.Errorf("args are not JSON: %.80s", got.Args)
	}
	e.Call(context.Background(), "jettison", map[string]json.RawMessage{"name": json.RawMessage(`"a"`)})
	if got.Command != "jettison" || string(got.Args) != `{"name":"a"}` || strings.Contains(got.Reason, truncated) {
		t.Errorf("short record changed: %+v", got)
	}
}

func TestOutcomeUnknownMayHaveBeenExecuted(t *testing.T) {
	err := fmt.Errorf("site: %w", ErrOutcomeUnknown)
	if Kind(Reply{}, err) != Pipe || errors.Is(err, ErrNotStarted) {
		t.Error(Kind(Reply{}, err))
	}
}
