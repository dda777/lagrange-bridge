// Package remote executes the game calls the site's server asks for, each of
// them at most once.
//
// The site sends a call on the event stream and may send it again after the
// connection broke. So the id of a call is on the disk before the game is called:
// an id met again is answered with what is known about it and never executed.
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/nearby"
	"github.com/dda777/lagrange-bridge/internal/reply"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

const (
	// Source marks the calls of the site in the journal, but for those of the pilot.
	Source = "server"
	// The origins of a call. A site that names none means its engine.
	originEngine, originPilot = "engine", "pilot"
	// executeWithin is the longest a call may wait for its execution, whatever
	// its expiresAt says.
	executeWithin = 30 * time.Second
	// actionWithin is how long ghostprotocol may take over an action. It leaves
	// room within answerWithin, which readings, with 60 s, nearly fill.
	actionWithin = 45 * time.Second
	// answerWithin is how long the site waits for a result.
	answerWithin = 90 * time.Second
	retryFirst   = time.Second
	retryMax     = 15 * time.Second
	// maxPending: the site sends one call at a time.
	maxPending = 4
	// keptIDs is how many calls are remembered, keptReplies how many of them with
	// the reply. The site asks again only for the call it sent last.
	keptIDs     = 200
	keptReplies = 16
)

var callID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Entry is what is known about a call that got as far as the game.
type Entry struct {
	ID      string    `json:"id"`
	Command string    `json:"command,omitempty"`
	At      time.Time `json:"at"`
	// Kind is empty while the game has not been heard of.
	Kind   string          `json:"kind,omitempty"`
	Reason string          `json:"reason,omitempty"`
	Reply  json.RawMessage `json:"reply,omitempty"`
}

// Store keeps the entries between two runs of the program.
type Store interface {
	// Load returns the latest entries, the oldest first.
	Load() ([]Entry, error)
	// Save returns once the entry would survive the end of the program. An entry
	// saved again replaces the first.
	Save(Entry) error
}

// Call is one call of the site that waits for its execution.
type Call struct {
	id, command, origin string
	args                map[string]json.RawMessage
	badArgs             bool
	// expires is by the clock of the site.
	expires time.Time
}

// Acts tells whether the call is one that changes something in the game.
func (c Call) Acts() bool { return allow.Acts(c.command) }

// PicksUp tells whether the call is about something in space.
func (c Call) PicksUp() bool {
	class, _ := allow.ClassOf(c.command)
	return class == allow.Look || class == allow.Loot
}

// known is a call in memory: not executed yet while result is nil.
type known struct {
	command string
	at      time.Time // when it came
	result  *site.CallResult
}

// Calls takes the calls from the event stream and hands them to the goroutine
// that owns the game. The exported fields are set before Start.
type Calls struct {
	// Game is the one caller of the game, also of the bridge's own readings.
	Game gp.Caller
	// Produce is the pilot's local switch: without it no production command
	// passes the allow list.
	Produce bool
	// Loot is the other local switch, for what lies in space.
	Loot bool
	// Allowed gives a reason not to execute a command now. gp.ByPilot tells it
	// whose the call is.
	Allowed func(ctx context.Context, command string, args map[string]json.RawMessage) error
	// Post sends a result to the site. It is used from other goroutines.
	Post  func(ctx context.Context, id string, r site.CallResult) error
	Store Store
	Clock wallclock.Clock
	// Record takes the calls that were not passed on to Game; it may be nil, and
	// so may Note, which is told what the pilot should know.
	Record func(gp.Record)
	Note   func(text string)

	ctx     context.Context
	sending sync.WaitGroup
	pending chan Call

	mu    sync.Mutex
	known map[string]*known
	order []string // the ids in known, the oldest first
	// posting holds the ids whose results are on their way.
	posting map[string]bool
	// broken says why what was executed before is not known, or is empty.
	broken string
	// serverAt is the site's clock when the stream was asked for, at askedAt.
	serverAt, askedAt time.Time
}

// Start reads the calls of the last run and answers the ones the site may still
// wait for. ctx ends the sending of results.
func (c *Calls) Start(ctx context.Context) {
	c.ctx = ctx
	c.pending = make(chan Call, maxPending)
	c.known, c.posting = map[string]*known{}, map[string]bool{}
	entries, err := c.Store.Load()
	if err != nil {
		c.broken = "the list of executed calls cannot be read, so no call of the site is executed until you delete calls.jsonl in the config folder: " + err.Error()
		c.note(c.broken)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range entries {
		r := &site.CallResult{Reply: e.Reply, Kind: e.Kind, Reason: e.Reason}
		if e.Kind == "" {
			r.Kind, r.Reason = site.ResultPipe, "the bridge stopped before the game answered"
		}
		c.add(e.ID, &known{command: e.Command, at: e.At, result: r})
		if age := c.Clock.Now().Sub(e.At); age >= 0 && age < answerWithin {
			c.send(e.ID)
		}
	}
}

// Broken says why no call of the site is executed in this run, or is empty. It
// is for the goroutine that called Start.
func (c *Calls) Broken() string { return c.broken }

// Wait returns when nothing is being sent any more; the ctx of Start is done.
func (c *Calls) Wait() { c.sending.Wait() }

// Hello takes the site's clock from the first event of a stream. askedAt is
// when the stream was asked for: the site's time is then never taken for earlier
// than it is, and a call that has expired is not executed.
func (c *Calls) Hello(data json.RawMessage, askedAt time.Time) {
	var hello struct {
		ServerTime int64 `json:"serverTime"`
	}
	if json.Unmarshal(data, &hello) != nil || hello.ServerTime <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.serverAt, c.askedAt = time.UnixMilli(hello.ServerTime), askedAt
}

// Accept takes a `call` event. It does not touch the game.
func (c *Calls) Accept(e site.ServerEvent) {
	var in struct {
		ID        string          `json:"id"`
		Command   string          `json:"command"`
		Origin    string          `json:"origin"`
		Arguments json.RawMessage `json:"arguments"`
		SentAt    int64           `json:"sentAt"`
		ExpiresAt int64           `json:"expiresAt"`
	}
	if json.Unmarshal(e.Data, &in) != nil || !callID.MatchString(in.ID) || in.ID != e.ID {
		c.note("the site sent a call that cannot be read, it is ignored")
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// First the id: a call that was executed is answered, however old it is.
	if old, ok := c.known[in.ID]; ok {
		if old.result != nil {
			c.send(in.ID)
		}
		return
	}
	next := Call{id: in.ID, command: in.Command, origin: in.Origin, expires: time.UnixMilli(min(in.ExpiresAt, in.SentAt+executeWithin.Milliseconds()))}
	if len(in.Arguments) > 0 {
		next.badArgs = json.Unmarshal(in.Arguments, &next.args) != nil
	}
	c.add(in.ID, &known{command: in.Command, at: c.Clock.Now()})
	select {
	case c.pending <- next:
	default:
		c.settle(in.ID, site.CallResult{Kind: site.ResultNotSent, Reason: "too many calls at once"})
	}
}

// Pending gives the calls to hand to Execute, one after the other.
func (c *Calls) Pending() <-chan Call { return c.pending }

func (c *Calls) on() (classes []allow.Class) {
	if c.Produce {
		classes = append(classes, allow.Produce)
	}
	if c.Loot {
		classes = append(classes, allow.Look, allow.Loot)
	}
	return classes
}

// Execute carries out one call, or says why not. stalled: it was to change
// something and the game did not answer. It is called by the goroutine
// that owns the game, so nothing else calls the game meanwhile.
func (c *Calls) Execute(ctx context.Context, next Call) (stalled bool) {
	if ctx.Err() != nil {
		return false
	}
	source := Source
	if next.origin == originPilot {
		source = gp.SourcePilot
	}
	ctx = gp.WithSource(ctx, source)
	if c.expired(next) {
		c.refuse(ctx, next, site.ResultExpired, "it came too late")
		return false
	}
	err := allow.Check(next.command, next.args, c.on()...)
	if err == nil && siteReplies[next.command] == nil {
		err = fmt.Errorf("%w: the site does not get %q", allow.ErrNotAllowed, next.command)
	}
	if err == nil && next.badArgs {
		err = allow.ErrBadArgument
	}
	if err == nil && !slices.Contains([]string{"", originEngine, originPilot}, next.origin) {
		err = fmt.Errorf("%w: the origin %.20q is not known", allow.ErrNotAllowed, next.origin)
	}
	if err == nil && c.Allowed != nil {
		err = c.Allowed(ctx, next.command, next.args)
	}
	if err != nil {
		c.refuse(ctx, next, site.ResultNotAllowed, err.Error())
		return false
	}
	entry := Entry{ID: next.id, Command: next.command, At: c.Clock.Now()}
	if c.broken != "" || c.Store.Save(entry) != nil {
		c.refuse(ctx, next, site.ResultNotSent, "the bridge cannot keep the list of executed calls")
		return false
	}
	// Writing may have taken its time.
	if c.expired(next) {
		c.refuse(ctx, next, site.ResultExpired, "it came too late")
		c.save(entry, site.CallResult{Kind: site.ResultExpired})
		return false
	}
	call := ctx
	if next.Acts() {
		var cancel context.CancelFunc
		call, cancel = context.WithTimeout(ctx, actionWithin)
		defer cancel()
	}
	// Game looks once more when nothing but the game is left to do.
	call = gp.WithCheck(call, func() error {
		if c.expired(next) {
			return gp.ErrExpired
		}
		return nil
	})
	r := reduced(next.command, resultOf(c.Game.Call(call, next.command, next.args)))
	if r.Kind == site.ResultExpired && c.Record != nil {
		c.Record(gp.Refusal(ctx, c.Clock.Now(), next.command, next.args, r.Kind+": "+r.Reason))
	}
	c.save(entry, r)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settle(next.id, r)
	return next.Acts() && r.Kind == site.ResultPipe
}

// siteReplies are the commands the site may ask for, each with what it gets of
// the reply. The game's replies can name other pilots and their ships, so a
// command that is not here is not executed for the site.
var siteReplies = map[string]func(raw []byte) json.RawMessage{
	"list_industry":  reply.CallIndustry,
	"list_cargo":     reply.CallCargo,
	"list_recipes":   reply.Recipes,
	"start_job":      reply.Started,
	"collect_output": reply.Nothing,
	"pause_job":      reply.Nothing,
	"resume_job":     reply.Nothing,
	"stack_all":      reply.Nothing,
	"take":           pickUp("take"),
	"loot":           pickUp("loot"),
	"list_container": pickUp("list_container"),
}

func pickUp(command string) func([]byte) json.RawMessage {
	return func(raw []byte) json.RawMessage { return nearby.Result(command, raw) }
}

// reduced leaves of what the game said only what the site reads, codes and numbers.
func reduced(command string, r site.CallResult) site.CallResult {
	switch r.Kind {
	case site.ResultOK:
		r.Reply = siteReplies[command](r.Reply)
	case site.ResultGame:
		// A pick-up has its refusals in the same form as its successes.
		if (Call{command: command}).PicksUp() {
			r.Reply = siteReplies[command](r.Reply)
		} else {
			r.Reply = reply.Refusal(r.Reply)
		}
	default:
		return r
	}
	r.Reason = nearby.Reason(r.Reason)
	return r
}

func (c *Calls) save(e Entry, r site.CallResult) {
	e.Kind, e.Reason, e.Reply = r.Kind, r.Reason, r.Reply
	if c.Store.Save(e) != nil {
		// After a restart it is a call without an answer, which is safe.
		c.note("the result of a call of the site could not be saved")
	}
}

// expired tells whether the time to execute is over. Without the site's clock
// that is not known, so it is.
func (c *Calls) expired(next Call) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.serverAt.IsZero() || !c.serverAt.Add(wallclock.Since(c.Clock.Now(), c.askedAt)).Before(next.expires)
}

// refuse answers a call that does not get to the game.
func (c *Calls) refuse(ctx context.Context, next Call, kind, reason string) {
	if c.Record != nil {
		c.Record(gp.Refusal(ctx, c.Clock.Now(), next.command, next.args, kind+": "+reason))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settle(next.id, site.CallResult{Kind: kind, Reason: reason})
}

// resultOf puts the outcome of a call into the site's words. The texts of errors,
// and those of ghostprotocol itself, may name local paths, so they stay here.
func resultOf(reply gp.Reply, err error) site.CallResult {
	r := site.CallResult{Reply: reply.Raw, Reason: gp.Reason(reply)}
	switch kind := gp.Kind(reply, err); {
	case errors.Is(err, gp.ErrExpired):
		return site.CallResult{Kind: site.ResultExpired, Reason: "it came too late"}
	case errors.Is(err, gp.ErrNotStarted):
		return site.CallResult{Kind: site.ResultNotSent, Reason: "ghostprotocol was not started"}
	case kind == gp.NotSent:
		return site.CallResult{Kind: site.ResultNotAllowed, Reason: "the bridge does not permit the call"}
	case errors.Is(err, gp.ErrTimeout):
		return site.CallResult{Kind: site.ResultPipe, Reason: "the game did not answer in time"}
	case err != nil:
		return site.CallResult{Kind: site.ResultPipe, Reason: "the game did not answer"}
	case kind == gp.OK:
		r.Kind = site.ResultOK
	case kind == gp.Pipe:
		r.Kind, r.Reply = site.ResultPipe, nil
	default:
		r.Kind = site.ResultGame
		if !gp.FromGame(reply) {
			// The code says it all.
			r.Reply, _ = json.Marshal(map[string]string{"code": r.Reason})
		}
	}
	r.Reason = short(r.Reason)
	return r
}

func short(s string) string {
	if runes := []rune(s); len(runes) > 200 {
		return string(runes[:200])
	}
	return s
}

// The methods below are called with mu held.

func (c *Calls) add(id string, k *known) {
	if _, ok := c.known[id]; !ok {
		c.order = append(c.order, id)
	}
	c.known[id] = k
	if over := len(c.order) - keptIDs; over > 0 {
		for _, old := range c.order[:over] {
			delete(c.known, old)
		}
		c.order = slices.Delete(c.order, 0, over)
	}
	if n := len(c.order) - keptReplies; n > 0 {
		if old := c.known[c.order[n-1]]; old.result != nil && len(old.result.Reply) > 0 {
			old.result = &site.CallResult{Kind: old.result.Kind, Reason: "the reply is no longer kept"}
		}
	}
}

// settle keeps the result of a call and sends it.
func (c *Calls) settle(id string, r site.CallResult) {
	if k := c.known[id]; k != nil {
		k.result = &r
		c.send(id)
	}
}

// send posts the result of a call unless that is under way.
func (c *Calls) send(id string) {
	if c.posting[id] {
		return
	}
	c.posting[id] = true
	r := *c.known[id].result
	if len(r.Reply) == 0 {
		r.Reply = json.RawMessage(`{}`)
	}
	c.sending.Add(1)
	go func() {
		defer c.sending.Done()
		c.deliver(id, r)
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.posting, id)
	}()
}

// deliver posts a result until the site has it or waits no longer.
func (c *Calls) deliver(id string, r site.CallResult) {
	begun, wait, cut := c.Clock.Now(), retryFirst, false
	for {
		err := c.Post(c.ctx, id, r)
		if err == nil || c.ctx.Err() != nil {
			return
		}
		status := site.StatusOf(err)
		switch {
		case status == http.StatusNotFound:
			return // Nobody waits for it any more.
		case !cut && (errors.Is(err, site.ErrTooLarge) || status == http.StatusBadRequest):
			cut = true
			if r.Reason = "reply too large"; status == http.StatusBadRequest {
				r.Reason = "the site did not take the reply"
			}
			r.Reply = json.RawMessage(`{}`)
			continue
		case status >= 400 && status < 500 && status != http.StatusTooManyRequests:
			c.note("the site refused the result of a call: " + err.Error())
			return
		}
		if wallclock.Since(c.Clock.Now(), begun)+wait >= answerWithin {
			c.note("the result of a call could not be sent in time: " + err.Error())
			return
		}
		timer := c.Clock.NewTimer(wait)
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return
		case <-timer.C():
		}
		wait = min(2*wait, retryMax)
	}
}

func (c *Calls) note(text string) {
	if c.Note != nil {
		c.Note(text)
	}
}
