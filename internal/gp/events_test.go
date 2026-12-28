package gp

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func drain(t *testing.T, ch <-chan Event) []Event {
	t.Helper()
	var got []Event
	timeout := time.After(10 * time.Second)
	for {
		select {
		case e, ok := <-ch:
			if !ok {
				return got
			}
			got = append(got, e)
		case <-timeout:
			t.Fatal("the channel was not closed")
		}
	}
}

func TestEventsReadsOneObjectPerLine(t *testing.T) {
	f := newFake(t, map[string]string{"GP_STDOUT": `{"character":"A","event":"industry_job_ready","time":1,"payload":{"recipe":"Lens"}}
not json
{"event":"chat_message","payload":{"text":"hi"}}
{"event":"server_shutdown","payload":{"seconds_left":60}}
`})
	var records []Record
	e := f.exec()
	e.OnCall = func(r Record) { records = append(records, r) }
	ch, err := e.Events(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := lines(drain(t, ch))
	if len(got) != 3 || got[0].Name != "industry_job_ready" || string(got[0].Payload) != `{"recipe":"Lens"}` || got[1].Name != "" || got[2].Name != "server_shutdown" {
		t.Errorf("%+v", got)
	}
	want := "--program Lagrange --groups industry,messages events --events industry_job_ready,server_shutdown"
	if argv := f.argv(); !slices.Equal(argv, []string{want}) {
		t.Errorf("argv=%q", argv)
	}
	// It ended at once: the start and the failed end.
	if len(records) != 2 || records[0].Command != "events" || records[0].Kind != OK {
		t.Errorf("%+v", records)
	}
}

func TestEventsIsKilledWithTheContext(t *testing.T) {
	f := newFake(t, map[string]string{"GP_SLEEP": "30s"})
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := f.exec().Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	start := time.Now()
	drain(t, ch)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestEventsNotStarted(t *testing.T) {
	if _, err := (Exec{Command: []string{"/no/such/program"}}).Events(context.Background()); err == nil {
		t.Error("started")
	}
	if _, err := (Exec{}).Events(context.Background()); err == nil {
		t.Error("started without a path")
	}
}

func TestPairUsesFixedArguments(t *testing.T) {
	for on, scopes := range map[[2]bool]string{
		{false, false}: "observe", {true, false}: "observe,industry,cargo", {false, true}: "observe,cargo", {true, true}: "observe,industry,cargo",
	} {
		f := newFake(t, map[string]string{"GP_STDOUT": "click Allow\n"})
		var out strings.Builder
		if err := f.exec().Pair(context.Background(), on[0], on[1], &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		if argv := f.argv(); !slices.Equal(argv, []string{"--program Lagrange pair --scopes " + scopes}) {
			t.Errorf("argv=%q", argv)
		}
		if out.String() != "click Allow\n" {
			t.Errorf("out=%q", out.String())
		}
	}
	f := newFake(t, map[string]string{"GP_EXIT": "2"})
	if err := f.exec().Pair(context.Background(), false, false, io.Discard, os.Stderr); err == nil {
		t.Error("exit status ignored")
	}
}

func TestEventEnvelopes(t *testing.T) {
	for line, want := range map[string]Event{
		`{"event":"server_shutdown","payload":{"at":1}}`:                          {Name: "server_shutdown", Payload: []byte(`{"at":1}`)},
		`{"character":"A","event":"server_shutdown","time":2,"payload":{"at":1}}`: {Name: "server_shutdown", Payload: []byte(`{"at":1}`)},
		`{"name":"server_shutdown","payload":{"at":1}}`:                           {Name: "server_shutdown", Payload: []byte(`{"at":1}`)},
		`{"name":"server_shutdown","data":{"at":1}}`:                              {Name: "server_shutdown", Payload: []byte(`{"at":1}`)},
		`{"event":"server_shutdown","at":1,"seconds_left":2}`:                     {Name: "server_shutdown", Payload: []byte(`{"event":"server_shutdown","at":1,"seconds_left":2}`)},
		`{"name":"industry_job_ready","job_id":5}`:                                {Name: "industry_job_ready", Payload: []byte(`{"name":"industry_job_ready","job_id":5}`)},
		// Unknown shapes are passed on empty, to be counted.
		`not json`:          {},
		`[1]`:               {},
		`{"kind":"x"}`:      {},
		`{"event":{"a":1}}`: {},
	} {
		got, ok := parseEvent([]byte(line))
		if !ok || got.Name != want.Name || string(got.Payload) != string(want.Payload) {
			t.Errorf("%s: %q %s %v", line, got.Name, got.Payload, ok)
		}
	}
	for _, line := range []string{``, `  `, `{"event":"chat_message","payload":{}}`} {
		if _, ok := parseEvent([]byte(line)); ok {
			t.Errorf("%q passed on", line)
		}
	}
}

// lines leaves out the items about the program itself.
func lines(got []Event) (out []Event) {
	for _, e := range got {
		if !e.Started && e.End == nil && e.Fault == nil {
			out = append(out, e)
		}
	}
	return out
}

func runEvents(t *testing.T, env map[string]string, prove time.Duration) (got []Event, records []Record) {
	t.Helper()
	e := newFake(t, env).exec()
	e.proveAfter = prove
	e.OnCall = func(r Record) { records = append(records, r) }
	ch, err := e.Events(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return drain(t, ch), records
}

func TestEventsFailedStarts(t *testing.T) {
	long := strings.Repeat("y", 500)
	for name, c := range map[string]struct {
		env     map[string]string
		kind    ErrKind
		exit    int
		message string
	}{
		"usage":         {map[string]string{"GP_MODE": "usage"}, Usage, 2, "unknown event (not in the catalog or outside --groups): server_shutdown"},
		"exit 0":        {map[string]string{"GP_MODE": "exit0"}, Pipe, 0, "exited at once with status 0"},
		"stderr":        {map[string]string{"GP_STDERR": "noise\nwine: cannot open\n", "GP_EXIT": "1"}, Pipe, 1, "wine: cannot open"},
		"not paired":    {map[string]string{"GP_STDERR": `{"data":{"code":"not_paired"},"message":"pair first"}`, "GP_EXIT": "1"}, NotPaired, 1, "pair first"},
		"long message":  {map[string]string{"GP_STDOUT": `{"code":"usage","message":"` + long + `"}`, "GP_EXIT": "2"}, Usage, 2, truncate(long, maxReason)},
		"large reply":   {map[string]string{"GP_STDOUT": `{"data":{"code":"usage","detail":"` + strings.Repeat("z", 8<<10) + `"},"message":"big"}`, "GP_EXIT": "2"}, Usage, 2, "big"},
		"silent status": {map[string]string{"GP_EXIT": "3"}, Pipe, 3, "exited at once with status 3"},
	} {
		t.Run(name, func(t *testing.T) {
			got, records := runEvents(t, c.env, 0)
			if len(got) != 1 || got[0].End == nil {
				t.Fatalf("%+v", got)
			}
			if end := got[0].End; !end.Failed || end.Kind != c.kind || end.ExitCode != c.exit || end.Message != c.message {
				t.Errorf("%+v", end)
			}
			if len(records) != 1 {
				t.Fatalf("%+v", records)
			}
			if r := records[0]; r.Command != "events" || r.Kind != c.kind || r.ExitCode != c.exit || r.Reason != c.message || r.Duration <= 0 || !r.Ended {
				t.Errorf("%+v", r)
			}
		})
	}
}

func TestEventsStreamProvesItself(t *testing.T) {
	f := newFake(t, map[string]string{"GP_MODE": "stream"})
	var mu sync.Mutex
	var records []Record
	e := f.exec()
	e.OnCall = func(r Record) { mu.Lock(); defer mu.Unlock(); records = append(records, r) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := e.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := func() Event {
		select {
		case e := <-ch:
			return e
		case <-time.After(4 * time.Second):
			t.Fatal("nothing streamed")
			return Event{}
		}
	}
	if first := next(); !first.Started {
		t.Fatalf("%+v", first)
	}
	for range 2 {
		got := next()
		if got.Name != "industry_job_ready" || !got.Time.Equal(time.UnixMilli(1798332733636)) ||
			string(got.Payload) != `{"ended_early":false,"job_id":111111,"module_id":2222222,"runs":25.0,"runs_made":25.0}` {
			t.Errorf("%+v", got)
		}
	}
	mu.Lock()
	if len(records) != 1 || records[0].Kind != OK || records[0].Reason != "events started" {
		t.Errorf("%+v", records)
	}
	mu.Unlock()
	cancel()
	drain(t, ch)
	if len(records) != 2 || records[1].Kind != OK || !strings.HasPrefix(records[1].Reason, "events stopped after ") {
		t.Errorf("%+v", records)
	}
}

func TestEventsProvenByTimeAlone(t *testing.T) {
	got, records := runEvents(t, map[string]string{"GP_SLEEP": "600ms"}, 100*time.Millisecond)
	if len(got) != 2 || !got[0].Started || got[1].End == nil || got[1].End.Failed || got[1].End.ExitCode != 0 || got[1].End.Lived < 600*time.Millisecond {
		t.Fatalf("%+v", got)
	}
	if len(records) != 2 || records[0].Reason != "events started" || records[0].Ended || records[1].Kind != OK || !records[1].Ended || !strings.HasPrefix(records[1].Reason, "events ended after ") {
		t.Errorf("%+v", records)
	}
}

func TestSilentFailureAfterAWhile(t *testing.T) {
	got, _ := runEvents(t, map[string]string{"GP_SLEEP": "600ms", "GP_EXIT": "1"}, 100*time.Millisecond)
	if len(got) != 2 || got[1].End == nil || got[1].End.Message != "exited with status 1" {
		t.Fatalf("%+v", got)
	}
}

const errorLine = `{"data":{"code":"pipe_error"},"message":"the pipe broke"}`

func linger(t *testing.T, first, late string) ([]Event, []Record) {
	t.Helper()
	return lingerFor(t, first, late, 300*time.Millisecond, 600*time.Millisecond)
}

func lingerFor(t *testing.T, first, late string, prove, stay time.Duration) ([]Event, []Record) {
	t.Helper()
	return runEvents(t, map[string]string{"GP_MODE": "linger", "GP_STDOUT": first, "GP_STDOUT_LATE": late, "GP_LINGER": stay.String()}, prove)
}

func TestOnlyEnvelopesProveTheStream(t *testing.T) {
	// The proof by time is far off: nothing but a line could give it.
	got, records := runEvents(t, map[string]string{"GP_MODE": "linger", "GP_STDOUT": "warming up\n{\"kind\":\"x\"}\n[1]\n", "GP_LINGER": "50ms"}, 0)
	for _, e := range got {
		if e.Started {
			t.Errorf("proven: %+v", got)
		}
	}
	if len(records) != 1 || records[0].Reason == "events started" {
		t.Errorf("%+v", records)
	}
	// A line of an event that is not wanted is an envelope all the same.
	got, records = runEvents(t, map[string]string{"GP_MODE": "linger", "GP_STDOUT": `{"event":"chat_message","payload":{}}` + "\n", "GP_LINGER": "50ms"}, 0)
	if len(got) != 2 || !got[0].Started || len(records) != 2 {
		t.Errorf("%+v %+v", got, records)
	}
}

func TestErrorFromALivingProgram(t *testing.T) {
	for name, line := range map[string]string{"code": errorLine, "message only": `{"message":"the pipe broke"}`} {
		t.Run(name, func(t *testing.T) {
			// The window is long enough for a slow helper to print in: it must not
			// be proven by time while a failure stands.
			got, records := lingerFor(t, line+"\n"+line+"\n", line+"\n", time.Second, 1300*time.Millisecond)
			if len(got) != 2 || got[0].Fault == nil || got[0].Fault.Message != "the pipe broke" || got[0].Fault.Kind != Pipe ||
				got[1].End == nil || !got[1].End.Failed || got[1].End.Message != "the pipe broke" {
				t.Fatalf("%+v", got)
			}
			if len(records) != 2 || records[0].Kind != Pipe || records[0].Reason != "the pipe broke" || records[0].Ended ||
				!records[1].Ended || records[1].Kind != Pipe || records[1].Reason != "the pipe broke" {
				t.Errorf("%+v", records)
			}
		})
	}
}

func TestStreamRecoversWithARealLine(t *testing.T) {
	got, records := linger(t, readyLine+"\n", errorLine+"\n"+`{"event":"chat_message"}`+"\n")
	if len(got) != 5 || !got[0].Started || got[1].Name != "industry_job_ready" || got[2].Fault == nil || !got[3].Started ||
		got[4].End == nil || got[4].End.Failed {
		t.Fatalf("%+v", got)
	}
	if len(records) != 3 || records[1].Reason != "the pipe broke" || records[2].Kind != OK {
		t.Errorf("%+v", records)
	}
}

func TestEachNewFaultIsWrittenOnce(t *testing.T) {
	other := `{"code":"pipe_error","message":"the pipe broke again"}`
	ready := readyLine + "\n"
	got, records := linger(t, errorLine+"\n", ready+other+"\n"+ready+errorLine+"\n"+ready+other+"\n")
	var faults []string
	for _, e := range got {
		if e.Fault != nil {
			faults = append(faults, e.Fault.Message)
		}
	}
	if want := []string{"the pipe broke", "the pipe broke again", "the pipe broke", "the pipe broke again"}; !slices.Equal(faults, want) {
		t.Errorf("%q", faults)
	}
	var written []string
	for _, r := range records {
		if r.Reason != "events started" {
			written = append(written, r.Reason)
		}
	}
	// Each text once, then the end with the last one.
	if want := []string{"the pipe broke", "the pipe broke again", "the pipe broke again"}; !slices.Equal(written, want) {
		t.Errorf("%q", written)
	}
}
