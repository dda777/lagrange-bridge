package gp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestControlUsesFixedArguments(t *testing.T) {
	for subcommand, want := range map[string]string{
		"status":  "--program Lagrange --controller bridge-1 control status",
		"claim":   "--program Lagrange --controller bridge-1 control claim --seconds 90",
		"release": "--program Lagrange --controller bridge-1 control release",
	} {
		f := newFake(t, map[string]string{"GP_STDOUT": `{"draining":false,"required":false,"writer":null}`})
		e := f.exec()
		e.Produce = true
		var records []Record
		e.OnCall = func(r Record) { records = append(records, r) }
		reply, err := e.Control(context.Background(), subcommand, "bridge-1")
		if err != nil || Reason(reply) != "" {
			t.Fatal(string(reply.Raw), err)
		}
		if argv := f.argv(); !slices.Equal(argv, []string{want}) {
			t.Errorf("%q", argv)
		}
		if len(records) != 1 || records[0].Command != "control "+subcommand || records[0].Kind != OK {
			t.Errorf("%+v", records)
		}
	}
}

func TestControlRefusesTheRest(t *testing.T) {
	f := newFake(t, map[string]string{"GP_STDOUT": `{}`})
	on, off := f.exec(), f.exec()
	on.Produce = true
	for name, call := range map[string]func() (Reply, error){
		"renew":            func() (Reply, error) { return on.Control(context.Background(), "renew", "a") },
		"id":               func() (Reply, error) { return on.Control(context.Background(), "claim", "a b") },
		"no id":            func() (Reply, error) { return on.Control(context.Background(), "status", "") },
		"flag":             func() (Reply, error) { return on.Control(context.Background(), "status", "--x y") },
		"claim, read only": func() (Reply, error) { return off.Control(context.Background(), "claim", "a") },
	} {
		if _, err := call(); !errors.Is(err, ErrControl) || !errors.Is(err, ErrNotStarted) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if argv := f.argv(); argv != nil {
		t.Errorf("started %q", argv)
	}
}

func TestOnlyProductionCallsCarryTheClaim(t *testing.T) {
	f := newFake(t, map[string]string{"GP_STDOUT": `{}`})
	e := f.exec()
	e.Produce = true
	ctx := WithController(context.Background(), "bridge-1")
	_, _ = e.Call(ctx, "list_industry", nil)
	_, _ = e.Call(ctx, "stack_all", nil)
	_, _ = e.Call(context.Background(), "stack_all", nil)
	argv := f.argv()
	if len(argv) != 3 || strings.Contains(argv[0], "--controller") || !strings.HasSuffix(argv[1], " --controller bridge-1 call-json") || strings.Contains(argv[2], "--controller") {
		t.Errorf("%q", argv)
	}
}

func TestSourceOfACall(t *testing.T) {
	f := newFake(t, map[string]string{"GP_STDOUT": `{}`})
	var records []Record
	e := f.exec()
	e.OnCall = func(r Record) { records = append(records, r) }
	ctx := WithSource(context.Background(), "server")
	_, _ = e.Call(ctx, "list_industry", nil)
	_, _ = e.Call(context.Background(), "list_industry", nil)
	if len(records) != 2 || records[0].Source != "server" || records[1].Source != "" {
		t.Errorf("%+v", records)
	}
	long := json.RawMessage(`"` + strings.Repeat("x", 9000) + `"`)
	r := Refusal(ctx, time.Now(), strings.Repeat("y", 100), map[string]json.RawMessage{"name": long}, "no")
	if !r.Refused || r.Kind != NotSent || r.Source != "server" || r.Reason != "no" || len(r.Args) > maxArgs || len(r.Command) > maxCommand || !json.Valid(r.Args) {
		t.Errorf("%+v", r)
	}
}
