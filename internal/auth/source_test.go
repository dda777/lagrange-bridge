package auth

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/dda777/lagrange-bridge/internal/site"
)

func contains(s, sub string) bool { return strings.Contains(s, sub) }

type memory struct {
	mu      sync.Mutex
	t       *Tokens
	saveErr error
}

func (m *memory) Load() (Tokens, error) {
	if m.t == nil {
		return Tokens{}, ErrNoTokens
	}
	return *m.t, nil
}

func (m *memory) Save(t Tokens) error {
	if m.saveErr != nil {
		return m.saveErr
	}
	m.t = &t
	return nil
}

func (m *memory) Clear() error { m.t = nil; return nil }

func (m *memory) Lock(context.Context) (func(), error) {
	m.mu.Lock()
	return m.mu.Unlock, nil
}

// pair is a token pair of f whose access token ends in left.
func pair(c *clock, f *fake, name string, left time.Duration) Tokens {
	return Tokens{Access: "lgo_" + name, Refresh: "lgor_" + name, IssuedAt: c.t.Add(left - time.Hour), ExpiresIn: time.Hour, Issuer: f.client.Issuer()}
}

func stored(c *clock, f *fake, left time.Duration) *memory {
	t := pair(c, f, "old", left)
	return &memory{t: &t}
}

func TestTokenStillValid(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t)
	s := &Source{Store: stored(c, f, 5*time.Minute+time.Second), Client: f.client}
	got, err := s.Token(context.Background())
	if err != nil || got != "lgo_old" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestTokenRefreshesAheadAndSavesFirst(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, ok)
	m := stored(c, f, 5*time.Minute)
	s := &Source{Store: m, Client: f.client}
	got, err := s.Token(context.Background())
	if err != nil || got != "lgo_new" {
		t.Fatalf("%q %v", got, err)
	}
	if m.t.Access != "lgo_new" || m.t.Refresh != "lgor_new" || !m.t.IssuedAt.Equal(c.t) || m.t.ExpiresIn != time.Hour || m.t.Issuer != f.client.Issuer() {
		t.Errorf("stored %+v", m.t)
	}
	want := map[string]string{"grant_type": "refresh_token", "refresh_token": "lgor_old"}
	if !reflect.DeepEqual(f.asked, []map[string]string{want}) {
		t.Errorf("requests %v", f.asked)
	}
}

func TestRefreshRetriesWithSameToken(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replies []reply
		waits   []time.Duration
	}{
		{"network", []reply{{}, {}, ok}, seconds(2, 5)},
		{"server error", []reply{failure(500, "internal"), ok}, seconds(2)},
		{"rate limit backs off", []reply{failure(429, "rate_limited"), failure(429, "rate_limited"), ok}, seconds(7, 15)},
	} {
		c := fakeTime(t)
		f := newFake(t, tc.replies...)
		m := stored(c, f, 0)
		got, err := (&Source{Store: m, Client: f.client}).Token(context.Background())
		if err != nil || got != "lgo_new" || m.t.Refresh != "lgor_new" {
			t.Errorf("%s: %q %v", tc.name, got, err)
		}
		if !reflect.DeepEqual(c.waits, tc.waits) {
			t.Errorf("%s: waits %v", tc.name, c.waits)
		}
		for _, r := range f.asked {
			if r["refresh_token"] != "lgor_old" {
				t.Errorf("%s: sent %q", tc.name, r["refresh_token"])
			}
		}
	}
}

func TestRefreshGivesUpAndKeepsTokens(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, failure(503, "unavailable"))
	m := stored(c, f, 0)
	before := *m.t
	_, err := (&Source{Store: m, Client: f.client}).Token(context.Background())
	if err == nil || errors.Is(err, ErrUnlinked) {
		t.Fatalf("%v", err)
	}
	if len(f.asked) != 4 || !reflect.DeepEqual(c.waits, seconds(2, 5, 10)) {
		t.Errorf("%d requests, waits %v", len(f.asked), c.waits)
	}
	if !reflect.DeepEqual(*m.t, before) {
		t.Errorf("stored %+v", m.t)
	}
}

func TestRefreshInvalidGrantUnlinks(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, failure(400, "invalid_grant"))
	m := stored(c, f, 0)
	_, err := (&Source{Store: m, Client: f.client}).Token(context.Background())
	if !errors.Is(err, ErrUnlinked) || !contains(err.Error(), "lagrange-bridge link") {
		t.Fatalf("%v", err)
	}
	if m.t != nil || len(f.asked) != 1 {
		t.Errorf("stored %+v after %d requests", m.t, len(f.asked))
	}
}

func TestRefreshOtherRefusalKeepsTokens(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, failure(403, ""))
	m := stored(c, f, 0)
	_, err := (&Source{Store: m, Client: f.client}).Token(context.Background())
	if err == nil || errors.Is(err, ErrUnlinked) || m.t == nil || len(f.asked) != 1 {
		t.Fatalf("%v, %d requests", err, len(f.asked))
	}
}

func TestTokenWithoutLink(t *testing.T) {
	_, err := (&Source{Store: &memory{}}).Token(context.Background())
	if !errors.Is(err, ErrNoTokens) {
		t.Fatalf("%v", err)
	}
}

func TestRefreshHonoursContext(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, failure(500, "internal"))
	ctx, cancel := context.WithCancel(context.Background())
	sleep = func(ctx context.Context, _ time.Duration) error { cancel(); return ctx.Err() }
	_, err := (&Source{Store: stored(c, f, 0), Client: f.client}).Token(ctx)
	if !errors.Is(err, context.Canceled) || len(f.asked) != 1 {
		t.Fatalf("%v, %d requests", err, len(f.asked))
	}
}

func TestOneRefreshAtATime(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, ok)
	s := &Source{Store: stored(c, f, 0), Client: f.client}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got, err := s.Token(context.Background()); got != "lgo_new" {
				t.Errorf("%q %v", got, err)
			}
		})
	}
	wg.Wait()
	if len(f.asked) != 1 {
		t.Errorf("%d refresh requests", len(f.asked))
	}
}

func token(t *testing.T, s *Source, want string) {
	t.Helper()
	if got, err := s.Token(context.Background()); err != nil || got != want {
		t.Fatalf("got %q %v, want %q", got, err, want)
	}
}

func TestTokensOfAnotherSiteAreNeitherSentNorCleared(t *testing.T) {
	for _, issuer := range []string{"https://lagrange.social/api", ""} {
		c := fakeTime(t)
		f := newFake(t)
		for _, left := range []time.Duration{0, time.Hour} {
			m := stored(c, f, left)
			m.t.Issuer = issuer
			before := *m.t
			got, err := (&Source{Store: m, Client: f.client}).Token(context.Background())
			if got != "" || !errors.Is(err, ErrWrongSite) || !contains(err.Error(), "LAGRANGE_API") || !contains(err.Error(), issuer) {
				t.Errorf("%q: %q %v", issuer, got, err)
			}
			if m.t == nil || !reflect.DeepEqual(*m.t, before) {
				t.Errorf("%q: stored %v", issuer, m.t)
			}
		}
		if len(f.asked) != 0 {
			t.Errorf("%q: %d requests", issuer, len(f.asked))
		}
	}
}

func TestTokenFromTheFutureIsRefreshed(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, ok)
	m := stored(c, f, time.Hour)
	s := &Source{Store: m, Client: f.client}
	c.t = c.t.Add(-time.Minute)
	token(t, s, "lgo_old")
	c.t = c.t.Add(-time.Second)
	token(t, s, "lgo_new")
}

func TestInvalidate(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, ok)
	s := &Source{Store: stored(c, f, time.Hour), Client: f.client}
	s.Invalidate("lgo_other")
	token(t, s, "lgo_old")
	s.Invalidate("lgo_old")
	token(t, s, "lgo_new")
	s.Invalidate("lgo_old")
	token(t, s, "lgo_new")
	if len(f.asked) != 1 {
		t.Errorf("%d requests", len(f.asked))
	}
}

func TestStaleInvalidGrantKeepsNewerPair(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, failure(400, "invalid_grant"))
	m := stored(c, f, 0)
	newer := pair(c, f, "linked", time.Hour)
	f.handled = func() { m.t = &newer }
	token(t, &Source{Store: m, Client: f.client}, "lgo_linked")
	if m.t == nil || m.t.Refresh != "lgor_linked" {
		t.Fatalf("stored %v", m.t)
	}
}

func TestUnsavedPairIsKeptInMemory(t *testing.T) {
	c := fakeTime(t)
	second := reply{200, `{"access_token":"lgo_second","refresh_token":"lgor_second","expires_in":3600}`}
	f := newFake(t, ok, second)
	m := stored(c, f, 0)
	m.saveErr = errors.New("disk full")
	s := &Source{Store: m, Client: f.client}
	token(t, s, "lgo_new")
	token(t, s, "lgo_new")
	c.t = c.t.Add(time.Hour)
	token(t, s, "lgo_second")
	if got := f.asked[len(f.asked)-1]["refresh_token"]; len(f.asked) != 2 || got != "lgor_new" {
		t.Fatalf("%d requests, last with %q", len(f.asked), got)
	}
	m.saveErr = nil
	token(t, s, "lgo_second")
	if m.t.Refresh != "lgor_second" || len(f.asked) != 2 {
		t.Fatalf("stored %v after %d requests", m.t, len(f.asked))
	}
}

func TestUnsavedPairGivesWayToANewLink(t *testing.T) {
	for _, relinked := range []bool{true, false} {
		c := fakeTime(t)
		f := newFake(t, ok)
		m := stored(c, f, 0)
		m.saveErr = errors.New("disk full")
		s := &Source{Store: m, Client: f.client}
		token(t, s, "lgo_new")
		m.saveErr = nil
		if relinked {
			newer := pair(c, f, "linked", time.Hour)
			m.t = &newer
			token(t, s, "lgo_linked")
			if m.t.Refresh != "lgor_linked" {
				t.Errorf("stored %v", m.t)
			}
			continue
		}
		m.t = nil
		if _, err := s.Token(context.Background()); !errors.Is(err, ErrNoTokens) || m.t != nil {
			t.Errorf("after unlink: %v, stored %v", err, m.t)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEveryRefreshAttemptHasADeadline(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t)
	var left []time.Duration
	f.client.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		deadline, set := r.Context().Deadline()
		if !set {
			t.Error("no deadline")
		}
		left = append(left, time.Until(deadline))
		return nil, context.DeadlineExceeded
	})}
	_, err := (&Source{Store: stored(c, f, 0), Client: f.client}).Token(context.Background())
	if !errors.Is(err, site.ErrNetwork) || len(left) != 4 {
		t.Fatalf("%v after %d attempts", err, len(left))
	}
	for _, d := range left {
		if d > 10*time.Second || d < 9*time.Second {
			t.Errorf("deadline in %v", d)
		}
	}
}

// watched reports when a caller starts to wait for the lock.
type watched struct {
	Store
	locking func()
}

func (w watched) Lock(ctx context.Context) (func(), error) {
	w.locking()
	return w.Store.Lock(ctx)
}

func TestTwoSourcesRefreshOnce(t *testing.T) {
	keyring.MockInitWithError(errors.New("no secret service"))
	c := fakeTime(t)
	f := newFake(t, ok)
	dir := t.TempDir()
	if err := OpenStore(dir).Save(pair(c, f, "old", 0)); err != nil {
		t.Fatal(err)
	}
	requested, waiting := make(chan struct{}), make(chan struct{})
	f.handled = func() {
		close(requested)
		<-waiting
	}
	first := &Source{Store: OpenStore(dir), Client: f.client}
	second := &Source{Store: watched{OpenStore(dir), func() { close(waiting) }}, Client: f.client}
	var wg sync.WaitGroup
	wg.Go(func() { token(t, first, "lgo_new") })
	<-requested
	wg.Go(func() { token(t, second, "lgo_new") })
	wg.Wait()
	if len(f.asked) != 1 {
		t.Errorf("%d refresh requests", len(f.asked))
	}
}

func TestLateInvalidateKeepsTheCurrentOneRejected(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, ok)
	s := &Source{Store: stored(c, f, time.Hour), Client: f.client}
	s.Invalidate("lgo_old")
	// A slow caller reports a token that was replaced long ago.
	s.Invalidate("lgo_older")
	token(t, s, "lgo_new")
}

func TestForgetRemovesTheTokens(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t)
	m := stored(c, f, time.Hour)
	s := &Source{Store: m, Client: f.client}
	if err := s.Forget(context.Background()); err != nil || m.t != nil {
		t.Fatalf("%v %v", err, m.t)
	}
	if _, err := s.Token(context.Background()); !errors.Is(err, ErrNoTokens) {
		t.Errorf("%v", err)
	}
}
