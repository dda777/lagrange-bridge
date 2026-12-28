package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/site"
)

// clock is a time that moves only when the test says so.
type clock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*timer
	// created counts all timers ever made.
	created int
}

type timer struct {
	c    *clock
	at   time.Time
	ch   chan time.Time
	done bool
}

func newClock() *clock { return &clock{now: time.UnixMilli(1_700_000_000_000)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) NewTimer(d time.Duration) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &timer{c: c, at: c.now.Add(d), ch: make(chan time.Time, 1)}
	c.timers = append(c.timers, t)
	c.created++
	c.fire()
	return t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.fire()
}

func (c *clock) fire() {
	for _, t := range c.timers {
		if !t.done && !t.at.After(c.now) {
			t.done = true
			t.ch <- c.now
		}
	}
	c.timers = slices.DeleteFunc(c.timers, func(t *timer) bool { return t.done })
}

func (t *timer) C() <-chan time.Time { return t.ch }

func (t *timer) Stop() {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	t.done = true
	t.c.timers = slices.DeleteFunc(t.c.timers, func(o *timer) bool { return o == t })
}

func (c *clock) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.created
}

// await waits until something waits for a timer of d.
func (c *clock) await(t *testing.T, d time.Duration) {
	t.Helper()
	eventually(t, fmt.Sprintf("a timer of %v", d), func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return slices.ContainsFunc(c.timers, func(x *timer) bool { return x.at.Sub(c.now) == d })
	})
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !f(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s", what)
		}
	}
}

func fixture(name string) string {
	b, err := os.ReadFile("../gp/testdata/" + name + ".json")
	if err != nil {
		panic(err)
	}
	return string(b)
}

func industry(state, jobID string) string {
	job := "null"
	if jobID != "" {
		job = fmt.Sprintf(`{"job_id":%s,"recipe":"Lens","recipe_id":1,"state":%q,"runs":5.0,"runs_done":0}`, jobID, state)
	}
	return `{"modules":[{"module_id":1,"name":"Printer","online":true,"kind":"printer","job":` + job + `}]}`
}

const (
	pipeError = `{"code":"pipe_error"}`
	notPaired = `{"code":"not_paired"}`
	noClient  = `{"code":"no_client"}`
)

type game struct {
	mu      sync.Mutex
	clients int
	replies map[string]string
	calls   []string
	// hung is closed by a call that then waits for its context, if not nil.
	hung chan struct{}
	// onList runs in running.
	onList  func()
	listErr error
}

func (g *game) Call(ctx context.Context, command string, args map[string]json.RawMessage) (gp.Reply, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if hung := g.hung; hung != nil {
		g.hung = nil
		close(hung)
		<-ctx.Done()
		return gp.Reply{}, ctx.Err()
	}
	if args != nil {
		return gp.Reply{}, errors.New("the reads take no arguments")
	}
	g.calls = append(g.calls, command)
	return gp.Reply{Raw: json.RawMessage(g.replies[command])}, nil
}

func (g *game) set(command, reply string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.replies[command] = reply
}

func (g *game) count(command string) (n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.calls {
		if c == command {
			n++
		}
	}
	return n
}

func (g *game) running(context.Context) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, "list")
	if g.onList != nil {
		g.onList()
	}
	return g.clients, g.listErr
}

func (g *game) setClients(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.clients = n
}

type conn struct {
	ctx    context.Context
	token  string
	events chan site.ServerEvent
	end    chan error
}

func (c conn) send(name string) {
	select {
	case c.events <- site.ServerEvent{Name: name, Data: json.RawMessage(`{}`)}:
	case <-c.ctx.Done():
	}
}

type fakeSite struct {
	mu       sync.Mutex
	posts    []site.Snapshot
	attempts []string
	fail     []error
	down     bool
	pollMs   int
	// needCargo is asked for once, by the next post that is taken.
	needCargo bool
	// takesSpace: the site knows the room in the cargo.
	takesSpace bool
	// takesContainers: the site knows the room in each container.
	takesContainers bool
	// takesAccepts: the site knows what the game takes for a recipe.
	takesAccepts bool
	// takesNearby: the site knows what lies nearby; needNearby is asked for once.
	takesNearby, needNearby bool
	// takesDocked: the site knows Nearby.Docked.
	takesDocked bool
	// takesPlace: the site knows Nearby.Place.
	takesPlace bool
	// takesOnly: the site knows the ids of --only.
	takesOnly bool
	// takesRefine: the site knows Bridge.Refine.
	takesRefine bool
	// takesActions: the site knows Bridge.Actions.
	takesActions bool
	// gzipRefused is reported once; wire replaces the size on the wire.
	gzipRefused bool
	wire        func(site.Snapshot) int
	// refuse gives the error for a snapshot that is not to be taken, or nil.
	refuse func(site.Snapshot) error
	conns  chan conn
	// hung is closed by a post that then waits for its context, if not nil.
	hung   chan struct{}
	onPost func()
}

func (s *fakeSite) PostState(ctx context.Context, token string, snap site.Snapshot) (site.Reply, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.onPost != nil {
		s.onPost()
	}
	if hung := s.hung; hung != nil {
		s.hung = nil
		close(hung)
		<-ctx.Done()
		return site.Reply{}, ctx.Err()
	}
	s.attempts = append(s.attempts, token)
	if s.down {
		return site.Reply{}, &site.NetworkError{Host: "test", Err: errors.New("refused")}
	}
	if len(s.fail) > 0 {
		err := s.fail[0]
		s.fail = s.fail[1:]
		if err != nil {
			return site.Reply{}, err
		}
	}
	if s.refuse != nil {
		if err := s.refuse(snap); err != nil {
			return site.Reply{}, err
		}
	}
	s.posts = append(s.posts, snap)
	reply := site.Reply{PollMs: s.pollMs, NeedCargo: s.needCargo, CargoSpace: s.takesSpace, CargoContainers: s.takesContainers, CargoAccepts: s.takesAccepts, Nearby: s.takesNearby, NeedNearby: s.needNearby, Docked: s.takesDocked, Place: s.takesPlace, Only: s.takesOnly, Refine: s.takesRefine, Actions: s.takesActions, GzipRefused: s.gzipRefused}
	s.needCargo, s.gzipRefused, s.needNearby = false, false, false
	return reply, nil
}

func (s *fakeSite) WireSize(snap site.Snapshot) int {
	if s.wire != nil {
		return s.wire(snap)
	}
	return (&site.Client{}).WireSize(snap)
}

func (s *fakeSite) Stream(ctx context.Context, token string, on func(site.ServerEvent)) error {
	c := conn{ctx: ctx, token: token, events: make(chan site.ServerEvent), end: make(chan error)}
	select {
	case s.conns <- c:
	case <-ctx.Done():
		return ctx.Err()
	}
	for {
		select {
		case e := <-c.events:
			on(e)
		case err := <-c.end:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *fakeSite) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.posts)
}

func (s *fakeSite) last(t *testing.T) site.Snapshot {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.posts) == 0 {
		t.Fatal("nothing posted")
	}
	return s.posts[len(s.posts)-1]
}

func (s *fakeSite) setDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

type fakeAuth struct {
	mu          sync.Mutex
	token       string
	next        string
	err         error
	invalidated []string
	forgotten   int
}

func (a *fakeAuth) Token(context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.token, a.err
}

func (a *fakeAuth) Invalidate(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.invalidated = append(a.invalidated, token)
	if token == a.token && a.next != "" {
		a.token, a.next = a.next, ""
	}
}

func (a *fakeAuth) Forget(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forgotten++
	return nil
}

type fakeEvents struct {
	mu     sync.Mutex
	starts int
	ch     chan gp.Event
	live   int
}

func (f *fakeEvents) Events(ctx context.Context) (<-chan gp.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	f.live++
	in, out := make(chan gp.Event), make(chan gp.Event)
	f.ch = in
	go func() {
		defer func() {
			f.mu.Lock()
			f.live--
			f.mu.Unlock()
			close(out)
		}()
		for {
			select {
			case e, ok := <-in:
				if !ok {
					return
				}
				select {
				case out <- e:
				case <-ctx.Done():
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

func (f *fakeEvents) state() (starts, live int, ch chan gp.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts, f.live, f.ch
}

type harness struct {
	t      *testing.T
	clock  *clock
	game   *game
	site   *fakeSite
	auth   *fakeAuth
	events *fakeEvents
	loop   *Loop
	logMu  sync.Mutex
	log    strings.Builder
}

func newHarness(t *testing.T) *harness {
	h := &harness{
		t:     t,
		clock: newClock(),
		game: &game{clients: 1, replies: map[string]string{
			"list_industry":  industry("", ""),
			"list_cargo":     fixture("list_cargo"),
			"get_ship_state": fixture("get_ship_state"),
		}},
		site:   &fakeSite{pollMs: 15000, conns: make(chan conn)},
		auth:   &fakeAuth{token: "lgo_a"},
		events: &fakeEvents{},
	}
	h.loop = &Loop{
		GP: h.game, Clients: h.game.running, Events: h.events, Site: h.site, Auth: h.auth, Clock: h.clock,
		StateDir: t.TempDir(), Version: "1.0",
		Log: func(format string, args ...any) {
			h.logMu.Lock()
			defer h.logMu.Unlock()
			fmt.Fprintf(&h.log, format+"\n", args...)
		},
	}
	t.Cleanup(h.loop.stopEvents)
	return h
}

// tick runs one cycle of the loop without its goroutines.
func (h *harness) tick() {
	h.t.Helper()
	if err := h.loop.tick(context.Background()); err != nil {
		h.t.Fatal(err)
	}
}

// wait moves the clock to the next cycle, if it is ahead, runs it and tells how
// far that was.
func (h *harness) wait() time.Duration {
	h.t.Helper()
	d := max(0, h.loop.nextTick.Sub(h.clock.Now()))
	h.clock.advance(d)
	h.tick()
	return d
}

// start runs the loop; the returned function stops it and gives its error.
func (h *harness) start() (stop func() error, done <-chan error) {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	finished := make(chan struct{})
	var err error
	go func() {
		err = h.loop.Run(ctx)
		result <- err
		close(finished)
	}()
	stop = func() error {
		h.t.Helper()
		cancel()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			h.t.Fatal("the loop did not stop")
		}
		return err
	}
	h.t.Cleanup(func() { stop() })
	return stop, result
}

func (h *harness) conn() conn {
	h.t.Helper()
	select {
	case c := <-h.site.conns:
		return c
	case <-time.After(5 * time.Second):
		h.t.Fatal("the stream was not opened")
		return conn{}
	}
}

func (h *harness) noConn() {
	h.t.Helper()
	select {
	case <-h.site.conns:
		h.t.Fatal("the stream was opened again")
	case <-time.After(30 * time.Millisecond):
	}
}

func eventKinds(s site.Snapshot) (kinds []string) {
	for _, e := range s.Events {
		kinds = append(kinds, e.Kind)
	}
	return kinds
}
