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
	if len(got) != 2 || got[0].Name != "industry_job_ready" || string(got[0].Payload) != `{"recipe":"Lens"}` || got[1].Name != "server_shutdown" {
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
