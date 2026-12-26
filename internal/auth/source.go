package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
)

// refreshAhead is how long before its end an access token is replaced.
const refreshAhead = 5 * time.Minute

var retryWaits = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second}

// ErrUnlinked means the site no longer accepts the link. The stored tokens are
// removed.
var ErrUnlinked = errors.New("the link was revoked, run `lagrange-bridge link` again")

// Source gives a valid access token. It is safe for concurrent use.
type Source struct {
	Store  Store
	Client *site.Client

	mu sync.Mutex
}

// Token returns the stored access token, or refreshes it first if it ends
// within 5 minutes. A new pair is saved before it is returned.
func (s *Source) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tokens, err := s.Store.Load()
	if err != nil {
		return "", err
	}
	if tokens.AccessExpires.Sub(now()) > refreshAhead {
		return tokens.Access, nil
	}
	fresh, err := s.refresh(ctx, tokens.Refresh)
	if _, code := errorCode(err); code == "invalid_grant" {
		if err := s.Store.Clear(); err != nil {
			return "", errors.Join(ErrUnlinked, err)
		}
		return "", ErrUnlinked
	}
	if err != nil {
		return "", fmt.Errorf("refreshing the token: %w", err)
	}
	if err := s.Store.Save(fresh); err != nil {
		return "", fmt.Errorf("saving the new token: %w", err)
	}
	return fresh.Access, nil
}

// refresh repeats a failed request with the same refresh token: the site
// accepts it again for a short time, in case only the reply was lost.
func (s *Source) refresh(ctx context.Context, token string) (Tokens, error) {
	request := map[string]string{"grant_type": "refresh_token", "refresh_token": token}
	var backOff time.Duration
	for attempt := 0; ; attempt++ {
		tokens, err := requestTokens(ctx, s.Client, request)
		if err == nil {
			return tokens, nil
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
