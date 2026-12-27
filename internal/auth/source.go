package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
)

const (
	// refreshAhead is how long before its end an access token is replaced.
	refreshAhead = 5 * time.Minute
	// clockSlack is how far the clock may step back before a token counts as
	// issued in the future.
	clockSlack = time.Minute
	// keptRejected bounds the list of refused access tokens.
	keptRejected = 8
)

// The site accepts the previous refresh token for 60 s after a rotation. If a
// reply is lost, the next attempts must arrive within that time: with 10 s per
// attempt and these waits they start at most 12, 27 and 47 s after the first,
// and the whole sequence takes 10+2+10+5+10+10+10 = 57 s. Answers 429 add to
// the waits and can push the last attempt past the 60 s.
const attemptTimeout = 10 * time.Second

var retryWaits = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second}

var (
	// ErrUnlinked means the site no longer accepts the link. The stored tokens
	// are removed.
	ErrUnlinked = errors.New("the link was revoked, run `lagrange-bridge link` again")
	// ErrWrongSite means the stored tokens were issued by another site than the
	// client talks to. Nothing is sent and nothing is removed.
	ErrWrongSite = errors.New("these tokens belong to another site")
)

type wrongSite struct{ issuer string }

func (e wrongSite) Error() string {
	issuer := e.issuer
	if issuer == "" {
		issuer = "an unknown site"
	}
	return fmt.Sprintf("these tokens belong to %s; unset LAGRANGE_API or run `lagrange-bridge link --force`", issuer)
}

func (e wrongSite) Is(target error) bool { return target == ErrWrongSite }

// Source gives a valid access token. It is safe for concurrent use, and other
// processes may use the same Store.
type Source struct {
	Store  Store
	Client *site.Client

	mu sync.Mutex
	// rejected are the latest access tokens the site did not accept. More than
	// one is kept: a slow caller may report a token that was replaced meanwhile.
	rejected []string
	// unsaved is a pair that could not be saved, replaced is the refresh token
	// it was made from, which the store still holds.
	unsaved  *Tokens
	replaced string
}

// Invalidate makes the next Token call refresh if access is still the current
// token. Call it when the site answers 401.
func (s *Source) Invalidate(access string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Contains(s.rejected, access) {
		return
	}
	s.rejected = append(s.rejected, access)
	if len(s.rejected) > keptRejected {
		s.rejected = s.rejected[1:]
	}
}

// Forget removes the stored tokens: the site has revoked the link.
func (s *Source) Forget(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Without the lock the tokens are removed all the same.
	if unlock, err := s.Store.Lock(ctx); err == nil {
		defer unlock()
	}
	s.unsaved = nil
	return s.Store.Clear()
}

// Scope returns what the stored link may do, by the site's last word.
func (s *Source) Scope() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens, err := s.load()
	return tokens.Scope, err
}

// Token returns the current access token, or refreshes it first if it ends
// within 5 minutes. A new pair is saved before it is returned; if saving fails
// it is kept in memory and saved by a later call.
func (s *Source) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tokens, err := s.load()
	if err != nil {
		return "", err
	}
	if s.unsaved == nil && s.usable(tokens) {
		return tokens.Access, nil
	}
	unlock, err := s.Store.Lock(ctx)
	if err != nil {
		if s.usable(tokens) {
			return tokens.Access, nil
		}
		return "", err
	}
	defer unlock()

	// Another process may have refreshed while this one waited for the lock.
	if tokens, err = s.load(); err != nil {
		return "", err
	}
	if s.unsaved != nil && s.Store.Save(*s.unsaved) == nil {
		s.unsaved = nil
	}
	if s.usable(tokens) {
		return tokens.Access, nil
	}

	fresh, err := s.refresh(ctx, tokens.Refresh)
	if _, code := errorCode(err); code == "invalid_grant" {
		return s.unlink(tokens.Refresh)
	}
	if err != nil {
		return "", fmt.Errorf("refreshing the token: %w", err)
	}
	if s.Store.Save(fresh) != nil {
		if s.unsaved == nil {
			s.replaced = tokens.Refresh
		}
		s.unsaved = &fresh
	} else {
		s.unsaved = nil
	}
	return fresh.Access, nil
}

// load returns the newest pair, and fails if it is of another site.
func (s *Source) load() (Tokens, error) {
	tokens, err := s.Store.Load()
	if s.unsaved != nil {
		// A new link or an unlink by another process wins over the memory.
		if errors.Is(err, ErrNoTokens) || err == nil && tokens.Refresh != s.replaced {
			s.unsaved = nil
		} else {
			tokens, err = *s.unsaved, nil
		}
	}
	if err != nil {
		return Tokens{}, err
	}
	if tokens.Issuer != s.Client.Issuer() {
		return Tokens{}, wrongSite{tokens.Issuer}
	}
	return tokens, nil
}

func (s *Source) usable(t Tokens) bool {
	at := now()
	return !slices.Contains(s.rejected, t.Access) && !at.Before(t.IssuedAt.Add(-clockSlack)) && at.Before(t.IssuedAt.Add(t.ExpiresIn-refreshAhead))
}

// unlink removes the tokens, unless a newer pair than the rejected one has
// been stored meanwhile.
func (s *Source) unlink(rejected string) (string, error) {
	current, err := s.load()
	switch {
	case errors.Is(err, ErrNoTokens):
		return "", ErrUnlinked
	case err != nil:
		return "", err
	case current.Refresh != rejected:
		if s.usable(current) {
			return current.Access, nil
		}
		return "", errors.New("the link changed while refreshing, try again")
	}
	s.unsaved = nil
	if err := s.Store.Clear(); err != nil {
		return "", errors.Join(ErrUnlinked, err)
	}
	return "", ErrUnlinked
}

// refresh repeats a failed request with the same refresh token: the site
// accepts it again for a short time, in case only the reply was lost.
func (s *Source) refresh(ctx context.Context, token string) (Tokens, error) {
	request := map[string]string{"grant_type": "refresh_token", "refresh_token": token}
	var backOff time.Duration
	for attempt := 0; ; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
		tokens, err := requestTokens(attemptCtx, s.Client, request)
		cancel()
		if err == nil {
			return tokens, nil
		}
		if ctx.Err() != nil {
			return Tokens{}, ctx.Err()
		}
		if attempt == len(retryWaits) || !site.Retryable(err) {
			return Tokens{}, err
		}
		if status, _ := errorCode(err); status == http.StatusTooManyRequests {
			backOff += backOffStep
		}
		if err := sleep(ctx, min(retryWaits[attempt]+backOff, maxInterval)); err != nil {
			return Tokens{}, err
		}
	}
}
