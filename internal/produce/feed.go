package produce

import (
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
	Post  func(ctx context.Context, decisions []site.Decision) error
	Clock wallclock.Clock
	// Note writes a line to the journal and the screen.
	Note func(text string)

	queue []site.Decision
	// next is when the site may be asked again.
	next time.Time
	last *Decision
}

// Add queues a decision; the oldest makes way for one too many.
func (f *Feed) Add(d engine.Decision) {
	line := d.Text
	if d.Recipe != "" {
		line = fmt.Sprintf("%s x%d: %s", d.Recipe, d.Runs, d.Text)
	}
	if d.At.IsZero() {
		d.At = f.Clock.Now()
	}
	f.last = &Decision{At: d.At, Text: line}
	f.Note(d.Kind + ", " + line)
	out := site.Decision{At: d.At.UnixMilli(), Kind: d.Kind, Recipe: cut(d.Recipe), Runs: max(0, d.Runs), Reason: d.Reason, Text: cut(d.Text)}
	if moduleID.MatchString(d.ModuleID) {
		out.ModuleID = d.ModuleID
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

// Flush sends one batch if it is time. The rest and what the site could not take
// now stay queued.
func (f *Feed) Flush(ctx context.Context) {
	now := f.Clock.Now()
	if len(f.queue) == 0 || now.Before(f.next) {
		return
	}
	f.next = now.Add(flushEvery)
	batch := slices.Clone(f.queue[:min(len(f.queue), site.MaxDecisions)])
	err := f.Post(ctx, batch)
	switch status := site.StatusOf(err); {
	case status == http.StatusTooManyRequests:
		f.next = now.Add(busyFor)
		return
	case status >= 400 && status < 500 && status != http.StatusUnauthorized:
		// It will never take them, and the ones after them must not wait.
		f.Note("the site refused the decisions: " + err.Error())
	case err != nil:
		return
	}
	f.queue = slices.Delete(f.queue, 0, len(batch))
}
