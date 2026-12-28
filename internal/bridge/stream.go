package bridge

import (
	"context"
	"net/http"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
)

const (
	silence = 45 * time.Second
	// stableAfter is how long a stream lives before it counts as a good one.
	stableAfter    = 5 * time.Second
	reconnectFirst = time.Second
	reconnectMax   = time.Minute
	forgetWait     = 5 * time.Second
)

// connection tells how one stream went.
type connection struct {
	hello bool
	// lasted is how long the stream was open.
	lasted time.Duration
	// last is "bye", "revoked" or "replaced" if the site ended the stream so.
	last string
	err  error
}

// follow keeps the site's event stream open until ctx is done or the site ends
// the link, which it tells to stop. Its failures never stop the snapshots.
func (l *Loop) follow(ctx context.Context, wake chan<- struct{}, stop context.CancelCauseFunc) {
	backoff := reconnectFirst
	refreshed := false
	// pause waits and reports whether to go on.
	pause := func(d time.Duration) bool {
		timer := l.clock().NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C():
			return true
		}
	}
	retry := func() bool {
		d := backoff
		backoff = min(2*backoff, reconnectMax)
		return pause(d)
	}
	for ctx.Err() == nil {
		token, err := l.Auth.Token(ctx)
		if fatalAuth(err) {
			stop(err)
			return
		}
		if err != nil {
			if !retry() {
				return
			}
			continue
		}
		c := l.connect(ctx, token, wake)
		if ctx.Err() != nil {
			return
		}
		// A stream that ends right after hello does not reset the backoff.
		stable := c.hello && c.lasted >= stableAfter
		if stable {
			backoff = reconnectFirst
		}
		if c.hello {
			refreshed = false
		}
		switch {
		case c.last == "replaced":
			stop(ErrReplaced)
			return
		case c.last == "revoked":
			if l.revoked(ctx, token, stop) {
				return
			}
		case c.last == "bye" && stable:
			continue
		case status(c.err) == http.StatusUnauthorized && !refreshed:
			l.Auth.Invalidate(token)
			refreshed = true
			continue
		case status(c.err) == http.StatusTooManyRequests:
			if !pause(rateWait) {
				return
			}
			continue
		}
		if !retry() {
			return
		}
	}
}

// connect reads one stream until it ends, goes silent or ctx is done.
func (l *Loop) connect(ctx context.Context, token string, wake chan<- struct{}) (c connection) {
	ctx, cancel := context.WithCancel(ctx)
	events := make(chan site.ServerEvent)
	done := make(chan error, 1)
	// Both are taken before the stream can deliver anything.
	quiet := l.clock().NewTimer(silence)
	opened := l.now()
	go func() {
		done <- l.Site.Stream(ctx, token, func(e site.ServerEvent) {
			select {
			case events <- e:
			case <-ctx.Done():
			}
		})
	}()
	ended := false
	defer func() {
		c.lasted = l.now().Sub(opened)
		quiet.Stop()
		cancel()
		if !ended {
			<-done
		}
	}()
	for {
		select {
		case e := <-events:
			quiet.Stop()
			quiet = l.clock().NewTimer(silence)
			switch e.Name {
			case "hello":
				c.hello = true
				if l.Calls != nil {
					l.Calls.Hello(e.Data, opened)
				}
			case "call":
				if l.Calls != nil {
					l.Calls.Accept(e)
				}
			case "poll":
				// Counted here, as the loop may be in the middle of a tick.
				l.polls.Add(1)
				select {
				case wake <- struct{}{}:
				default:
				}
			case "bye", "revoked", "replaced":
				c.last = e.Name
				return c
			}
		case c.err = <-done:
			ended = true
			return c
		case <-quiet.C():
			return c
		case <-ctx.Done():
			return c
		}
	}
}

// revoked stops the loop, removes the tokens and reports true, unless the stored
// link is not the one whose stream was open: the pilot may have linked again
// meanwhile, and then the site is asked whether that link stands.
func (l *Loop) revoked(ctx context.Context, streamToken string, stop context.CancelCauseFunc) bool {
	if current, err := l.Auth.Token(ctx); err == nil && current != streamToken {
		l.Auth.Invalidate(current)
		if fresh, err := l.Auth.Token(ctx); err == nil && fresh != current {
			return false
		}
	}
	if ctx.Err() != nil {
		return true
	}
	stop(ErrRevoked)
	// The loop is stopping, the tokens are still to be removed.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forgetWait)
	defer cancel()
	if err := l.Auth.Forget(ctx); err != nil {
		l.logf("warning: removing the tokens: %v", err)
	}
	return true
}
