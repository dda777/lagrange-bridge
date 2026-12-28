package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock/clocktest"
)

const (
	id      = "AAAAAAAAAAAAAAAAAAAAAA"
	started = `{"job_id":5,"runs":2}`
	start   = `{"module_id":7,"recipe_id":1,"runs":2}`
)

type game struct {
	reply string
	err   error
	calls []string
	// during runs while the game works.
	during func()
}

func (g *game) Call(ctx context.Context, command string, args map[string]json.RawMessage) (gp.Reply, error) {
	text, _ := json.Marshal(args)
	g.calls = append(g.calls, command+string(text))
	if g.during != nil {
		g.during()
	}
	return gp.Reply{Raw: json.RawMessage(g.reply)}, g.err
}

// memory is a Store that outlives a restart.
type memory struct {
	entries []Entry
	saves   []string
	fail    bool
	loadErr error
	onSave  func()
}

func (m *memory) Load() ([]Entry, error) { return slices.Clone(m.entries), m.loadErr }

func (m *memory) Save(e Entry) error {
	if m.onSave != nil {
		m.onSave()
	}
	if m.fail {
		return errors.New("disk full")
	}
	m.saves = append(m.saves, e.Command+":"+e.Kind)
	m.entries = slices.DeleteFunc(m.entries, func(old Entry) bool { return old.ID == e.ID })
	m.entries = append(m.entries, e)
	return nil
}

type rig struct {
	*Calls
	t     *testing.T
	clock *clocktest.Clock
	game  *game
	store *memory
	mu    sync.Mutex
	posts []string
	// answers of the site to the posts, one after the other; then nil.
	answers []error
	records []gp.Record
	notes   []string
}

func newRig(t *testing.T, store *memory) *rig {
	r := &rig{t: t, clock: clocktest.New(), game: &game{reply: started}, store: store}
	r.Calls = &Calls{
		Game: r.game, Produce: true, Store: store, Clock: r.clock,
		Post: func(_ context.Context, id string, result site.CallResult) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			text, _ := json.Marshal(result)
			r.posts = append(r.posts, strings.TrimPrefix(id, id[:len(id)-1])+" "+string(text))
			if len(r.answers) == 0 {
				return nil
			}
			err := r.answers[0]
			r.answers = r.answers[1:]
			return err
		},
		Record: func(record gp.Record) { r.records = append(r.records, record) },
		Note:   func(text string) { r.mu.Lock(); defer r.mu.Unlock(); r.notes = append(r.notes, text) },
	}
	return r
}

func (r *rig) begin() *rig {
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(func() { cancel(); r.Wait() })
	r.Start(ctx)
	r.hello()
	return r
}

func (r *rig) hello() {
	r.Hello(json.RawMessage(fmt.Sprintf(`{"serverTime":%d}`, r.clock.Now().UnixMilli())), r.clock.Now())
}

func (r *rig) event(id, command, args string, expires time.Duration) site.ServerEvent {
	at := r.clock.Now().Add(expires).UnixMilli()
	return site.ServerEvent{Name: "call", ID: id, Data: json.RawMessage(fmt.Sprintf(`{"id":%q,"command":%q,"arguments":%s,"sentAt":%d,"expiresAt":%d}`, id, command, args, at-30_000, at))}
}

// work executes what is waiting, as the loop does.
func (r *rig) work() {
	for {
		select {
		case c := <-r.Pending():
			r.Execute(context.Background(), c)
		default:
			return
		}
	}
}

// sent waits for the results to be sent and gives them.
func (r *rig) sent() []string {
	r.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.posts)
}

func (r *rig) want(calls int, posts ...string) {
	r.t.Helper()
	if got := r.sent(); !slices.Equal(got, posts) {
		r.t.Errorf("posted\n %q\nwant\n %q", got, posts)
	}
	if len(r.game.calls) != calls {
		r.t.Errorf("%d game calls, want %d: %q", len(r.game.calls), calls, r.game.calls)
	}
}

const ok = `A {"reply":` + started + `,"kind":"ok"}`

func TestFreshCallIsExecutedOnce(t *testing.T) {
	r := newRig(t, &memory{}).begin()
	r.game.during = func() {
		if want := []string{"start_job:"}; !slices.Equal(r.store.saves, want) {
			t.Errorf("saved before the call: %q", r.store.saves)
		}
	}
	r.Accept(r.event(id, "start_job", start, 30*time.Second))
	r.work()
	r.want(1, ok)
	if r.game.calls[0] != "start_job"+start {
		t.Error(r.game.calls[0])
	}
	if want := []string{"start_job:", "start_job:ok"}; !slices.Equal(r.store.saves, want) {
		t.Errorf("%q", r.store.saves)
	}
}

func TestRepeatedFinishedCallIsAnsweredAgain(t *testing.T) {
	r := newRig(t, &memory{}).begin()
	e := r.event(id, "start_job", start, 30*time.Second)
	r.Accept(e)
	r.work()
	r.sent()
	// Also long after it has expired: the id comes first.
	r.clock.Advance(time.Minute)
	r.Accept(e)
	r.work()
	r.want(1, ok, ok)
}

func TestRepeatedRunningCallIsLeftAlone(t *testing.T) {
	r := newRig(t, &memory{}).begin()
	e := r.event(id, "start_job", start, 30*time.Second)
	r.Accept(e)
	r.Accept(e) // Still waiting.
	r.game.during = func() { r.Accept(e) }
	r.work()
	r.want(1, ok)
}

func TestExpiredCallIsNotExecuted(t *testing.T) {
	const late = `A {"reply":{},"kind":"expired","reason":"it came too late"}`
	for name, prepare := range map[string]func(r *rig) site.ServerEvent{
		"in the past": func(r *rig) site.ServerEvent { return r.event(id, "start_job", start, -time.Millisecond) },
		"right now":   func(r *rig) site.ServerEvent { return r.event(id, "start_job", start, 0) },
		"in the queue": func(r *rig) site.ServerEvent {
			e := r.event(id, "start_job", start, 30*time.Second)
			r.Accept(e)
			r.clock.Advance(30 * time.Second)
			return e
		},
		"while its id is saved": func(r *rig) site.ServerEvent {
			r.store.onSave = func() { r.clock.Advance(20 * time.Second) }
			return r.event(id, "start_job", start, 20*time.Second)
		},
		// The clock here is an hour behind the site's.
		"by the site's clock": func(r *rig) site.ServerEvent {
			r.Hello(json.RawMessage(fmt.Sprintf(`{"serverTime":%d}`, r.clock.Now().Add(time.Hour).UnixMilli())), r.clock.Now())
			return r.event(id, "start_job", start, 30*time.Second)
		},
		// hello was read 40 s after the stream was asked for.
		"by the time of the request": func(r *rig) site.ServerEvent {
			asked := r.clock.Now()
			hello := json.RawMessage(fmt.Sprintf(`{"serverTime":%d}`, asked.UnixMilli()))
			e := r.event(id, "start_job", start, 30*time.Second)
			r.clock.Advance(40 * time.Second)
			r.Hello(hello, asked)
			return e
		},
		"a promise too long": func(r *rig) site.ServerEvent {
			e := r.event(id, "start_job", start, 30*time.Second)
			e.Data = json.RawMessage(strings.Replace(string(e.Data), `"expiresAt":17`, `"expiresAt":18`, 1))
			r.clock.Advance(30 * time.Second)
			return e
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, &memory{}).begin()
			r.Accept(prepare(r))
			r.work()
			r.want(0, late)
			if len(r.records) != 1 || !r.records[0].Refused || r.records[0].Source != "server" {
				t.Errorf("%+v", r.records)
			}
		})
	}
	// Without the site's clock nobody knows.
	r := newRig(t, &memory{})
	r.Start(context.Background())
	r.Accept(r.event(id, "start_job", start, 30*time.Second))
	r.work()
	r.want(0, late)
}

func TestRefusedCallsDoNotTouchTheGame(t *testing.T) {
	for name, c := range map[string]struct {
		command, args string
		change        func(*rig)
	}{
		"not in the list":      {"jettison_section", `{}`, nil},
		"a key too many":       {"collect_output", `{"module_id":7,"destination_id":1}`, nil},
		"no runs":              {"start_job", `{"module_id":7,"recipe_id":1}`, nil},
		"arguments of no form": {"list_industry", `[]`, nil},
		"the switch is off":    {"start_job", start, func(r *rig) { r.Produce = false }},
		"a layer is missing": {"start_job", start, func(r *rig) {
			r.Allowed = func(context.Context, string, map[string]json.RawMessage) error {
				return errors.New("the site is paused")
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, &memory{})
			if c.change != nil {
				c.change(r)
			}
			r.begin()
			e := r.event(id, c.command, c.args, 30*time.Second)
			r.Accept(e)
			r.work()
			r.sent()
			r.Accept(e)
			r.work()
			got := r.sent()
			if len(r.game.calls) != 0 || len(got) != 2 || got[0] != got[1] || !strings.Contains(got[0], `"reply":{},"kind":"not_allowed"`) {
				t.Errorf("%q %q", r.game.calls, got)
			}
			if len(r.store.saves) != 0 || len(r.records) != 1 || !r.records[0].Refused || r.records[0].Command != c.command {
				t.Errorf("%q %+v", r.store.saves, r.records)
			}
		})
	}
}

func TestOutcomesOfTheGame(t *testing.T) {
	refusal := `{"data":{"code":"game_error","detail":{"reason":"busy"}}}`
	for name, c := range map[string]struct {
		reply string
		err   error
		want  string
	}{
		"refusal":      {refusal, nil, `A {"reply":` + refusal + `,"kind":"game","reason":"busy"}`},
		"no client":    {`{"code":"no_client"}`, nil, `A {"reply":{"code":"no_client"},"kind":"game","reason":"no_client"}`},
		"no scope":     {`{"code":"scope_denied"}`, nil, `A {"reply":{"code":"scope_denied"},"kind":"game","reason":"scope_denied"}`},
		"timeout":      {``, gp.ErrTimeout, `A {"reply":{},"kind":"pipe","reason":"the game did not answer in time"}`},
		"broken pipe":  {`{"code":"pipe_error"}`, nil, `A {"reply":{},"kind":"pipe","reason":"pipe_error"}`},
		"exit status":  {``, fmt.Errorf("%w: C:\\Users\\me", gp.ErrExitStatus), `A {"reply":{},"kind":"pipe","reason":"the game did not answer"}`},
		"cancelled":    {``, context.Canceled, `A {"reply":{},"kind":"pipe","reason":"the game did not answer"}`},
		"no program":   {``, fmt.Errorf("%w: /home/me", gp.ErrNotStarted), `A {"reply":{},"kind":"not_sent","reason":"ghostprotocol was not started"}`},
		"refused here": {``, allow.ErrProduceOff, `A {"reply":{},"kind":"not_allowed","reason":"the bridge does not permit the call"}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, &memory{}).begin()
			r.game.reply, r.game.err = c.reply, c.err
			r.Accept(r.event(id, "start_job", start, 30*time.Second))
			r.work()
			r.want(1, c.want)
		})
	}
}

// pass moves the clock on whenever the sender waits, until it is done.
func (r *rig) pass(step time.Duration) {
	done := make(chan struct{})
	go func() { r.Wait(); close(done) }()
	for {
		select {
		case <-done:
			return
		case <-time.After(time.Millisecond):
			if r.clock.Waiting() > 0 {
				r.clock.Advance(step)
			}
		}
	}
}

func TestResultIsSentUntilTheSiteHasIt(t *testing.T) {
	busy, down, gone := &site.APIError{Status: 429}, &site.NetworkError{Err: errors.New("x")}, &site.APIError{Status: 404}
	big := `A {"reply":{},"kind":"ok","reason":"reply too large"}`
	for name, c := range map[string]struct {
		answers []error
		want    []string
	}{
		"busy, then taken": {[]error{busy, down, &site.APIError{Status: 503}, nil}, []string{ok, ok, ok, ok}},
		"nobody waits":     {[]error{gone}, []string{ok}},
		"no right":         {[]error{&site.APIError{Status: 403}}, []string{ok}},
		"too large":        {[]error{site.ErrTooLarge, nil}, []string{ok, big}},
		"too large, busy":  {[]error{fmt.Errorf("%w: %w", site.ErrTooLarge, &site.APIError{Status: 413}), busy, nil}, []string{ok, big, big}},
		"never small enough": {[]error{fmt.Errorf("%w: %w", site.ErrTooLarge, &site.APIError{Status: 413}), fmt.Errorf("%w: %w", site.ErrTooLarge, &site.APIError{Status: 413})},
			[]string{ok, big}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, &memory{}).begin()
			r.answers = c.answers
			r.Accept(r.event(id, "start_job", start, 30*time.Second))
			r.work()
			r.pass(time.Minute / 4)
			r.want(1, c.want...)
			if name == "nobody waits" && len(r.notes) != 0 {
				t.Errorf("told of a call nobody waits for: %q", r.notes)
			}
		})
	}
	// It gives up when the site waits no longer.
	r := newRig(t, &memory{}).begin()
	r.answers = slices.Repeat([]error{down}, 1000)
	begun := r.clock.Now()
	r.Accept(r.event(id, "start_job", start, 30*time.Second))
	r.work()
	r.pass(time.Second)
	if n, took := len(r.sent()), r.clock.Now().Sub(begun); n < 6 || n > 12 || took > 91*time.Second {
		t.Errorf("%d attempts in %v", n, took)
	}
}

func TestRestartWithAStartedCall(t *testing.T) {
	const unknown = `A {"reply":{},"kind":"pipe","reason":"the bridge stopped before the game answered"}`
	store := &memory{}
	first := newRig(t, store).begin()
	e := first.event(id, "start_job", start, 30*time.Second)
	// The program is killed while the game works.
	first.game.during = func() { store.fail = true }
	first.Accept(e)
	first.work()
	if store.entries[0].Kind != "" {
		t.Fatalf("%+v", store.entries)
	}

	store.fail = false
	second := newRig(t, store)
	second.clock.Advance(10 * time.Second)
	second.begin()
	// The site is told at once, and again when it asks.
	second.want(0, unknown)
	second.Accept(e)
	second.work()
	second.want(0, unknown, unknown)

	// A day later nobody waits for it, but it is still known.
	third := newRig(t, store)
	third.clock.Advance(24 * time.Hour)
	third.begin()
	third.want(0)
	third.Accept(e)
	third.work()
	third.want(0, unknown)
}

func TestWithoutTheListNothingIsExecuted(t *testing.T) {
	const no = `A {"reply":{},"kind":"not_sent","reason":"the bridge cannot keep the list of executed calls"}`
	for name, store := range map[string]*memory{"not written": {fail: true}, "not read": {loadErr: errors.New("damaged")}} {
		r := newRig(t, store).begin()
		e := r.event(id, "start_job", start, 30*time.Second)
		r.Accept(e)
		r.work()
		store.fail = false
		r.sent()
		r.Accept(e)
		r.work()
		t.Log(name)
		r.want(0, no, no)
	}
}

func TestUnreadableCallsAreIgnored(t *testing.T) {
	r := newRig(t, &memory{}).begin()
	good := r.event(id, "start_job", start, 30*time.Second)
	other := good
	other.ID = "BBBBBBBBBBBBBBBBBBBBBB"
	for _, e := range []site.ServerEvent{{Name: "call", ID: id, Data: json.RawMessage(`[]`)}, {Name: "call"}, other, r.event("../x", "stack_all", `{}`, time.Second)} {
		r.Accept(e)
	}
	r.work()
	r.want(0)
	if len(r.notes) != 4 {
		t.Errorf("%q", r.notes)
	}
}

func TestAFloodIsAnswered(t *testing.T) {
	r := newRig(t, &memory{}).begin()
	for i := range maxPending + 1 {
		r.Accept(r.event(fmt.Sprintf("flood_%c", 'A'+i), "stack_all", `{}`, 30*time.Second))
	}
	if got := r.sent(); len(got) != 1 || got[0] != `E {"reply":{},"kind":"not_sent","reason":"too many calls at once"}` {
		t.Errorf("%q", got)
	}
	r.work()
	if len(r.game.calls) != maxPending {
		t.Errorf("%q", r.game.calls)
	}
}

func TestOnlyTheLatestCallsAreKept(t *testing.T) {
	r := newRig(t, &memory{}).begin()
	r.game.reply = `{"modules":[]}`
	name := func(i int) string { return fmt.Sprintf("call_%d", i) }
	for i := range keptIDs + 5 {
		r.Accept(r.event(name(i), "list_industry", `{}`, 30*time.Second))
		r.work()
	}
	r.Wait()
	replies := 0
	for _, k := range r.known {
		if len(k.result.Reply) > 0 {
			replies++
		}
	}
	if len(r.known) != keptIDs || len(r.order) != keptIDs || r.known[name(4)] != nil || r.known[name(5)] == nil || replies != keptReplies {
		t.Errorf("%d ids, %d replies", len(r.known), replies)
	}
}

func TestAStoppedBridgeStartsNoCall(t *testing.T) {
	r := newRig(t, &memory{}).begin()
	r.Accept(r.event(id, "start_job", start, 30*time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.Execute(ctx, <-r.Pending())
	r.want(0)
}

// deadlines records how long each call may take.
type deadlines struct{ left map[string]time.Duration }

func (d deadlines) Call(ctx context.Context, command string, _ map[string]json.RawMessage) (gp.Reply, error) {
	if at, ok := ctx.Deadline(); ok {
		d.left[command] = time.Until(at)
	}
	return gp.Reply{Raw: json.RawMessage(`{}`)}, nil
}

// The site waits 90 s and its margin over a call of 60 s is nothing: an action
// is cut off sooner.
func TestActionsHaveLessTimeThanReadings(t *testing.T) {
	d := deadlines{map[string]time.Duration{}}
	r := newRig(t, &memory{}).begin()
	r.Game = d
	r.Accept(r.event(id, "start_job", start, 30*time.Second))
	r.Accept(r.event("B", "list_cargo", `{}`, 30*time.Second))
	r.work()
	if left := d.left["start_job"]; left <= 40*time.Second || left > 45*time.Second {
		t.Errorf("start_job has %v", left)
	}
	if left, ok := d.left["list_cargo"]; ok {
		t.Errorf("list_cargo is cut after %v", left)
	}
}
