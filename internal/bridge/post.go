package bridge

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"slices"
	"strconv"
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

// omitKnownCargo replaces cargo the site has acknowledged by a note that it is
// unchanged. It still goes out whole if the next post may come too late for
// fullCargoEvery.
func (l *Loop) omitKnownCargo(s *site.Snapshot) {
	if s.Cargo == nil || l.ackedAt.IsZero() || sha256.Sum256(s.Cargo) != l.ackedCargo {
		return
	}
	if l.fullCargoDue(l.ackedAt) {
		return
	}
	s.Cargo, s.CargoSame = nil, true
}

// fullCargoDue tells whether fullCargoEvery since the cargo last went out at
// last would be over before the post after this one.
func (l *Loop) fullCargoDue(last time.Time) bool {
	return l.now().Add(max(l.poll, minPoll)).After(last.Add(fullCargoEvery))
}

// withholdRefusedCargo leaves out cargo the site has just refused, so that it
// does not hold up the rest. It is tried again when it changed or after
// fullCargoEvery.
func (l *Loop) withholdRefusedCargo(s *site.Snapshot) {
	if s.Cargo == nil || l.refusedCargoAt.IsZero() || sha256.Sum256(s.Cargo) != l.refusedCargo || l.fullCargoDue(l.refusedCargoAt) {
		return
	}
	dropCargo(s)
}

// post sends one snapshot. Its events leave the queue once the site has taken
// them. The error is one the loop cannot go on after.
func (l *Loop) post(ctx context.Context, s site.Snapshot) error {
	l.omitKnownCargo(&s)
	l.withholdRefusedCargo(&s)
	l.fit(&s)
	l.keepStatusFresh()
	token, err := l.Auth.Token(ctx)
	if err != nil {
		return l.noToken(ctx, err)
	}
	// The link may have ended meanwhile: nothing is sent then.
	if ctx.Err() != nil {
		return nil
	}
	l.lastPost = l.now()
	// A poll that arrives from here on may be about something the reply lacks.
	asked := l.polls.Load()
	reply, err := l.postState(ctx, token, s)
	if status(err) == http.StatusUnauthorized {
		l.Auth.Invalidate(token)
		if token, err = l.Auth.Token(ctx); err != nil {
			return l.noToken(ctx, err)
		}
		reply, err = l.postState(ctx, token, s)
	}
	if status(err) == http.StatusBadRequest && s.Bridge.Refine && (!l.refineTaken || s.Cargo == nil) {
		// An older site refuses the field, and the rest of the snapshot must not wait. If
		// the site took it before, the cargo is the likelier cause and goes first.
		l.refineRefused, l.refineTaken, s.Bridge.Refine = true, false, false
		reply, err = l.postState(ctx, token, s)
	}
	// After a post with the cargo, or without cargo that did not fit, it is not
	// known what the site has until it says it took this one.
	if s.Cargo != nil || s.CargoDropped {
		l.forgetCargo()
	}
	if err != nil {
		l.nearbyPosted(s, nil)
	}
	switch {
	case ctx.Err() != nil:
		return nil
	case err == nil:
		l.sent(s)
		l.nearbyPosted(s, &reply)
		if s.Cargo != nil {
			l.ackedCargo, l.ackedAt = sha256.Sum256(s.Cargo), l.lastPost
			l.refusedCargoAt = time.Time{}
		}
		if reply.NeedCargo {
			l.forgetCargo()
		}
		l.answered = asked
		l.takesSpace, l.takesContainers, l.takesOnly = reply.CargoSpace, reply.CargoContainers, reply.Only
		l.takesActions = reply.Actions
		l.accepts.taken = reply.CargoAccepts
		l.refineTaken = reply.Refine
		l.refineRefused = l.refineRefused && !reply.Refine
		l.heard(reply.Production)
		l.refusedNoted = false
		l.poll = min(max(time.Duration(reply.PollMs)*time.Millisecond, minPoll), maxPoll)
		at := l.now()
		l.status.LastPostAt = &at
		l.setSite("ok", "")
		return nil
	case (errors.Is(err, site.ErrTooLarge) || status(err) == http.StatusBadRequest) && l.nearbyRefused(s, err):
		// The rest goes out with the next snapshot.
	case status(err) == http.StatusBadRequest && (s.Bridge.Only != nil || s.Bridge.Actions != 0):
		// An older site refuses the fields. If it was something else, the next snapshot
		// tells, and a site that takes them says so again.
		l.takesOnly, l.takesActions = false, false
	case errors.Is(err, site.ErrTooLarge):
		if s.Cargo != nil {
			l.cargoRefused = len(s.Cargo)
		} else {
			// Without cargo there is nothing to shrink: give the events up.
			l.sent(s)
		}
	case status(err) == http.StatusTooManyRequests:
		l.postAfter = l.now().Add(rateWait)
	case status(err) == http.StatusBadRequest && s.Cargo != nil:
		// The cargo is the likely cause: the events wait for a post without it.
		l.refusedCargo, l.refusedCargoAt = sha256.Sum256(s.Cargo), l.lastPost
		l.note("site", "refused the cargo, sending without it for a while", err.Error())
	case status(err) == http.StatusBadRequest:
		// An event the site will never take must not block the ones after it.
		l.sent(s)
		if len(s.Events) > 0 && !l.refusedNoted {
			l.note("site", "refused a snapshot, "+strconv.Itoa(len(s.Events))+" events dropped", err.Error())
			l.refusedNoted = true
		}
	}
	l.setSite("offline", err.Error())
	return nil
}

func (l *Loop) postState(ctx context.Context, token string, s site.Snapshot) (site.Reply, error) {
	reply, err := l.Site.PostState(ctx, token, s)
	if reply.GzipRefused {
		l.note("site", "does not take compressed snapshots, sending them uncompressed", "")
	}
	return reply, err
}

// noToken handles a failure to get a token. It says nothing about the snapshot,
// so the events stay queued, whatever the site answered to a refresh.
func (l *Loop) noToken(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return nil
	case fatalAuth(err):
		return err
	}
	l.setSite("offline", err.Error())
	return nil
}

// forgetCargo makes the next post carry the cargo.
func (l *Loop) forgetCargo() { l.ackedAt = time.Time{} }

func (l *Loop) sent(s site.Snapshot) {
	l.queue = slices.Delete(l.queue, 0, len(s.Events))
}
