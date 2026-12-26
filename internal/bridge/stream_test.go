package bridge

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/site"
)

func (h *harness) posted(n int) {
	h.t.Helper()
	eventually(h.t, "snapshot", func() bool { return h.site.count() >= n })
}

// follow runs the stream alone, so the only timers are its own.
func (h *harness) follow() {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.loop.follow(ctx, make(chan struct{}, 1), func(error) {})
	}()
	h.t.Cleanup(func() {
		cancel()
		<-done
	})
}

// arrive sends an event to a stream that runs alone and waits until it is
// handled: each event starts the silence timer anew.
func (h *harness) arrive(c conn, name string) {
	h.t.Helper()
	n := h.clock.count()
	c.send(name)
	eventually(h.t, "handling of "+name, func() bool { return h.clock.count() > n })
}

func TestPollAsksForASnapshot(t *testing.T) {
	h := newHarness(t)
	stop, _ := h.start()
	c := h.conn()
	c.send("hello")
	h.posted(1)
	h.clock.await(t, 15*second)
	h.clock.advance(6 * second)
	c.send("poll")
	h.posted(2)
	if h.game.count("list_industry") != 2 || h.game.count("list_cargo") != 1 {
		t.Error("a poll 6 s after the cargo was read reads the industry only")
	}
	// Within 5 s of the last post it waits.
	c.send("poll")
	h.clock.await(t, 5*second)
	if h.site.count() != 2 {
		t.Error("posted at once")
	}
	h.clock.advance(5 * second)
	h.posted(3)
	if err := stop(); err != nil {
		t.Error(err)
	}
	if _, live, _ := h.events.state(); live != 0 {
		t.Error("the event stream lives on")
	}
	if s, err := ReadStatus(h.loop.StateDir); err != nil || !s.Stopped {
		t.Errorf("%+v %v", s, err)
	}
}

func TestSilentStreamIsReconnected(t *testing.T) {
	h := newHarness(t)
	h.follow()
	c := h.conn()
	h.arrive(c, "hello")
	h.clock.advance(30 * second)
	h.arrive(c, site.Ping)
	h.clock.advance(44 * second)
	if c.ctx.Err() != nil {
		t.Fatal("dropped although pinged")
	}
	h.clock.advance(second)
	eventually(t, "drop", func() bool { return c.ctx.Err() != nil })
	h.clock.await(t, second)
	h.clock.advance(second)
	h.conn()
}

func TestReconnectBackoffIsResetByHello(t *testing.T) {
	h := newHarness(t)
	h.follow()
	fail := func(c conn) { c.end <- &site.NetworkError{Host: "test", Err: errors.New("reset")} }
	reconnect := func(d time.Duration) conn {
		t.Helper()
		h.clock.await(t, d)
		h.clock.advance(d)
		return h.conn()
	}
	c := h.conn()
	for _, d := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
		fail(c)
		c = reconnect(d * second)
	}
	h.arrive(c, "hello")
	h.clock.advance(5 * second)
	fail(c)
	reconnect(second)
}

func TestByeReconnectsAtOnce(t *testing.T) {
	h := newHarness(t)
	h.follow()
	c := h.conn()
	h.arrive(c, "hello")
	h.clock.advance(5 * second)
	c.send("bye")
	c = h.conn()
	// Without hello it is not to be trusted: wait.
	c.send("bye")
	h.noConn()
	h.clock.await(t, second)
}

func TestShortLivedStreamsAreReconnectedSlowerAndSlower(t *testing.T) {
	h := newHarness(t)
	h.follow()
	c := h.conn()
	for i, d := range []time.Duration{second, 2 * second, 4 * second, 8 * second} {
		c.send("hello")
		if i%2 == 0 {
			c.send("bye")
		} else {
			c.end <- nil
		}
		h.noConn()
		h.clock.await(t, d)
		h.clock.advance(d)
		c = h.conn()
	}
}

func TestTheEndOfTheLinkCancelsTheCycle(t *testing.T) {
	for name, want := range map[string]error{"replaced": ErrReplaced, "revoked": ErrRevoked} {
		for _, where := range []string{"game", "post"} {
			t.Run(name+" during a hung "+where, func(t *testing.T) {
				h := newHarness(t)
				hung := make(chan struct{})
				if where == "game" {
					h.game.hung = hung
				} else {
					h.site.hung = hung
				}
				_, done := h.start()
				c := h.conn()
				<-hung
				c.send("hello")
				c.send(name)
				select {
				case err := <-done:
					if !errors.Is(err, want) {
						t.Errorf("%v", err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("the loop waits for the cycle")
				}
				if h.site.count() != 0 {
					t.Error("posted after the end")
				}
			})
		}
	}
}

func TestAHungGameCallDoesNotHoldTheShutdown(t *testing.T) {
	h := newHarness(t)
	hung := make(chan struct{})
	h.game.hung = hung
	stop, _ := h.start()
	<-hung
	// stop fails the test after 5 s.
	if err := stop(); err != nil {
		t.Error(err)
	}
}

func TestUnknownStreamEventIsIgnored(t *testing.T) {
	h := newHarness(t)
	h.start()
	c := h.conn()
	c.send("hello")
	c.send("something_new")
	c.send(site.Ping)
	h.noConn()
	if c.ctx.Err() != nil {
		t.Error("dropped")
	}
}

func TestRevokedForgetsAndStops(t *testing.T) {
	h := newHarness(t)
	_, done := h.start()
	c := h.conn()
	c.send("hello")
	c.send("revoked")
	if err := <-done; !errors.Is(err, ErrRevoked) || h.auth.forgotten != 1 {
		t.Errorf("%v, forgotten %d", err, h.auth.forgotten)
	}
}

func TestRevokedOldLinkKeepsTheNewOne(t *testing.T) {
	h := newHarness(t)
	h.start()
	c := h.conn()
	c.send("hello")
	// Another link was made while the stream of the old one was open.
	h.auth.mu.Lock()
	h.auth.token, h.auth.next = "lgo_new", "lgo_newer"
	h.auth.mu.Unlock()
	c.send("revoked")
	h.clock.await(t, second)
	h.clock.advance(second)
	if c = h.conn(); c.token != "lgo_newer" || h.auth.forgotten != 0 {
		t.Errorf("%s, forgotten %d", c.token, h.auth.forgotten)
	}
}

func TestReplacedStopsWithoutReconnecting(t *testing.T) {
	h := newHarness(t)
	_, done := h.start()
	c := h.conn()
	c.send("hello")
	c.send("replaced")
	if err := <-done; !errors.Is(err, ErrReplaced) || h.auth.forgotten != 0 {
		t.Errorf("%v", err)
	}
	h.noConn()
}

func TestStreamRateLimitAndUnauthorized(t *testing.T) {
	h := newHarness(t)
	h.auth.next = "lgo_b"
	h.follow()
	c := h.conn()
	c.end <- &site.APIError{Status: 401}
	if c = h.conn(); c.token != "lgo_b" {
		t.Errorf("token %s", c.token)
	}
	c.end <- &site.APIError{Status: 429}
	h.clock.await(t, 60*second)
	h.clock.advance(60 * second)
	h.conn()
}

func TestSnapshotsGoOnWithoutTheStream(t *testing.T) {
	h := newHarness(t)
	h.start()
	c := h.conn()
	c.end <- errors.New("broken")
	h.posted(1)
	for i := 2; i <= 4; i++ {
		h.clock.await(t, 15*second)
		h.clock.advance(15 * second)
		h.posted(i)
		select {
		case c := <-h.site.conns:
			c.end <- errors.New("broken")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestGameEventWakesTheLoop(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.conn().send("hello")
	h.posted(1)
	h.clock.await(t, 15*second)
	h.clock.advance(6 * second)
	_, _, ch := h.events.state()
	ch <- gp.Event{Name: "server_shutdown"}
	h.posted(2)
	if got := eventKinds(h.site.last(t)); len(got) != 1 || got[0] != "server_shutdown" {
		t.Errorf("%v", got)
	}
}
