package produce

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

const (
	maxQueued  = 200
	flushEvery = 10 * time.Second
	busyFor    = time.Minute
)

// Feed keeps the decisions until the site has them, and tells the pilot here.
type Feed struct {
	// Post gives how many of the decisions the site skipped.
	Post  func(ctx context.Context, decisions []site.Decision) (skipped int, err error)
	Clock wallclock.Clock
	// Note writes a line to the journal and the screen.
	Note func(text string)

	queue []site.Decision
	// next is when the site may be asked again.
	next time.Time
	last *Decision
	// alone is how many of the oldest are sent one by one: the site refused
	// them together.
	alone int
}

// Add queues a decision; the oldest makes way for one too many.
func (f *Feed) Add(d engine.Decision) {
	line := d.Text
	if d.Recipe != "" {
		// As the site shows it: by the product. The site knows that by the recipe's id.
		line = fmt.Sprintf("%s x%d: %s", cmp.Or(d.Product, d.Recipe), d.Runs, d.Text)
	}
	if d.At.IsZero() {
		d.At = f.Clock.Now()
	}
	f.last = &Decision{At: d.At, Text: line}
	kind := d.Kind
	if d.Reason == engine.ReasonExcluded {
		kind = "waiting" // The pilot has chosen it so: nothing is stuck.
	}
	f.Note(kind + ", " + line)
	out := site.Decision{At: d.At.UnixMilli(), Kind: d.Kind, Recipe: cut(d.Recipe), Runs: max(0, d.Runs), Reason: d.Reason, Text: cut(d.Text)}
	if d.Kind == engine.WaitingPilot {
		out.Resume = &d.Resume
	}
	if moduleID.MatchString(d.ModuleID) {
		out.ModuleID = d.ModuleID
	}
	if moduleID.MatchString(d.RecipeID) {
		out.RecipeID = d.RecipeID
	}
	f.queue = append(f.queue, out)
	if over := len(f.queue) - maxQueued; over > 0 {
		f.queue = slices.Delete(f.queue, 0, over)
	}
}

// cut keeps a text within what the site takes, counted in characters.
func cut(s string) string {
	if runes := []rune(s); len(runes) > site.MaxDecisionText {
		return string(runes[:site.MaxDecisionText])
	}
	return s
}

// Hurry lets the next Flush send at once: the program ends.
func (f *Feed) Hurry() { f.next = time.Time{} }

// Flush sends one batch if it is time. The rest and what the site could not take
// now stay queued. A batch with a line the site refuses is sent again line by
// line, so that only that line is lost.
func (f *Feed) Flush(ctx context.Context) {
	now := f.Clock.Now()
	if len(f.queue) == 0 || now.Before(f.next) {
		return
	}
	f.next = now.Add(flushEvery)
	for len(f.queue) > 0 {
		n := min(len(f.queue), site.MaxDecisions)
		if f.alone > 0 {
			n = 1
		}
		batch := slices.Clone(f.queue[:n])
		skipped, err := f.Post(ctx, batch)
		switch status := site.StatusOf(err); {
		case status == http.StatusTooManyRequests:
			f.next = now.Add(busyFor)
			return
		case status == http.StatusBadRequest && n > 1:
			f.alone = n
			continue
		case status == http.StatusBadRequest:
			f.Note(fmt.Sprintf("the site refused a decision, it is dropped (%s: %s): %v", batch[0].Kind, batch[0].Text, err))
		case status >= 400 && status < 500 && status != http.StatusUnauthorized:
			// It will never take them, and the ones after them must not wait.
			f.Note("the site refused the decisions: " + err.Error())
		case err != nil:
			return
		case skipped > 0:
			f.Note(fmt.Sprintf("warning: the site skipped %d decisions of a kind it does not know", skipped))
		}
		f.queue = slices.Delete(f.queue, 0, n)
		if f.alone == 0 {
			return
		}
		f.alone--
		if f.alone == 0 {
			return
		}
	}
	f.alone = 0
}
