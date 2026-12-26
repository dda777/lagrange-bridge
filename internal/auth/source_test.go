package auth

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func contains(s, sub string) bool { return strings.Contains(s, sub) }

type memory struct {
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

func stored(c *clock, left time.Duration) *memory {
	return &memory{t: &Tokens{Access: "lgb_old", Refresh: "lgbr_old", AccessExpires: c.t.Add(left)}}
}

func TestTokenStillValid(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t)
	s := &Source{Store: stored(c, 5*time.Minute+time.Second), Client: f.client}
	got, err := s.Token(context.Background())
	if err != nil || got != "lgb_old" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestTokenRefreshesAheadAndSavesFirst(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, ok)
	m := stored(c, 5*time.Minute)
	s := &Source{Store: m, Client: f.client}
	got, err := s.Token(context.Background())
	if err != nil || got != "lgb_new" {
		t.Fatalf("%q %v", got, err)
	}
	if m.t.Access != "lgb_new" || m.t.Refresh != "lgbr_new" || !m.t.AccessExpires.Equal(c.t.Add(time.Hour)) {
		t.Errorf("stored %+v", m.t)
	}
	want := map[string]string{"grant_type": "refresh_token", "refresh_token": "lgbr_old"}
	if !reflect.DeepEqual(f.asked, []map[string]string{want}) {
		t.Errorf("requests %v", f.asked)
	}
}

func TestTokenNotReturnedWhenSaveFails(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, ok)
	m := stored(c, 0)
	m.saveErr = errors.New("disk full")
	got, err := (&Source{Store: m, Client: f.client}).Token(context.Background())
	if got != "" || !errors.Is(err, m.saveErr) {
		t.Fatalf("%q %v", got, err)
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
		m := stored(c, 0)
		got, err := (&Source{Store: m, Client: f.client}).Token(context.Background())
		if err != nil || got != "lgb_new" || m.t.Refresh != "lgbr_new" {
			t.Errorf("%s: %q %v", tc.name, got, err)
		}
		if !reflect.DeepEqual(c.waits, tc.waits) {
			t.Errorf("%s: waits %v", tc.name, c.waits)
		}
		for _, r := range f.asked {
			if r["refresh_token"] != "lgbr_old" {
				t.Errorf("%s: sent %q", tc.name, r["refresh_token"])
			}
		}
	}
}

func TestRefreshGivesUpAndKeepsTokens(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, failure(503, "unavailable"))
	m := stored(c, 0)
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
	m := stored(c, 0)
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
	m := stored(c, 0)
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
	_, err := (&Source{Store: stored(c, 0), Client: f.client}).Token(ctx)
	if !errors.Is(err, context.Canceled) || len(f.asked) != 1 {
		t.Fatalf("%v, %d requests", err, len(f.asked))
	}
}

func TestOneRefreshAtATime(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, ok)
	s := &Source{Store: stored(c, 0), Client: f.client}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got, err := s.Token(context.Background()); got != "lgb_new" {
				t.Errorf("%q %v", got, err)
			}
		})
	}
	wg.Wait()
	if len(f.asked) != 1 {
		t.Errorf("%d refresh requests", len(f.asked))
	}
}
