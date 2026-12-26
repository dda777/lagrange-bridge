package bridge

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/dda777/lagrange-bridge/internal/auth"
	"github.com/dda777/lagrange-bridge/internal/site"
)

// fatalAuth reports an error of Auth after which nothing can be sent.
func fatalAuth(err error) bool {
	return errors.Is(err, auth.ErrUnlinked) || errors.Is(err, auth.ErrNoTokens) || errors.Is(err, auth.ErrWrongSite)
}

func status(err error) int {
	var api *site.APIError
	if errors.As(err, &api) {
		return api.Status
	}
	return 0
}

// post sends one snapshot. Its events leave the queue once the site has taken
// them. The error is one the loop cannot go on after.
func (l *Loop) post(ctx context.Context, s site.Snapshot) error {
	l.fit(&s)
	var poll int
	token, err := l.Auth.Token(ctx)
	if err == nil {
		l.lastPost = l.now()
		poll, err = l.Site.PostState(ctx, token, s)
		if status(err) == http.StatusUnauthorized {
			l.Auth.Invalidate(token)
			if token, err = l.Auth.Token(ctx); err == nil {
				poll, err = l.Site.PostState(ctx, token, s)
			}
		}
	}
	switch {
	case ctx.Err() != nil:
		return nil
	case fatalAuth(err):
		return err
	case err == nil:
		l.sent(s)
		l.poll = min(max(time.Duration(poll)*time.Millisecond, minPoll), maxPoll)
		at := l.now()
		l.status.LastPostAt = &at
		l.setSite("ok", "")
		return nil
	case errors.Is(err, site.ErrTooLarge):
		if s.Cargo != nil {
			l.cargoRefused = len(s.Cargo)
		} else {
			// Without cargo there is nothing to shrink: give the events up.
			l.sent(s)
		}
	case status(err) == http.StatusTooManyRequests:
		l.postAfter = l.now().Add(rateWait)
	case status(err) == http.StatusBadRequest:
		// An event the site will never take must not block the ones after it.
		l.sent(s)
	}
	l.setSite("offline", err.Error())
	return nil
}

func (l *Loop) sent(s site.Snapshot) {
	l.queue = slices.Delete(l.queue, 0, len(s.Events))
}
