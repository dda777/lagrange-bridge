package gp

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"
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
	got := drain(t, ch)
	if len(got) != 3 || got[0].Name != "industry_job_ready" || string(got[0].Payload) != `{"recipe":"Lens"}` || got[1].Name != "" || got[2].Name != "server_shutdown" {
		t.Errorf("%+v", got)
	}
	want := "--program Lagrange --groups industry,cargo,ship,nav,api events --events industry_job_ready,server_shutdown"
	if argv := f.argv(); !slices.Equal(argv, []string{want}) {
		t.Errorf("argv=%q", argv)
	}
	if len(records) != 1 || records[0].Command != "events" || records[0].Kind != OK {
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
	for produce, scopes := range map[bool]string{false: "observe", true: "observe,industry,cargo"} {
		f := newFake(t, map[string]string{"GP_STDOUT": "click Allow\n"})
		var out strings.Builder
		if err := f.exec().Pair(context.Background(), produce, &out, io.Discard); err != nil {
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
	if err := f.exec().Pair(context.Background(), false, io.Discard, os.Stderr); err == nil {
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
