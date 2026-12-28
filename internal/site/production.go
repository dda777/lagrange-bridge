package site

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/dda777/lagrange-bridge/internal/reply"
)

// Values of Production. Any other State or Mode allows nothing.
const (
	StateIdle    = "idle"
	StateRunning = "running"
	StatePaused  = "paused"
	ModeServer   = "server"
	ModeLocal    = "local"
)

// Production is what the pilot has set on the site.
type Production struct {
	State string `json:"state"`
	// Mode is where the engine runs: ModeServer or ModeLocal.
	Mode string `json:"mode"`
	// Excluded holds the ids of the modules to be left alone.
	Excluded []string `json:"excluded"`
	// Resume grows by one each time the pilot asks to go on.
	Resume uint64 `json:"resume"`
	// Goal names the version of the planner's draft, or is empty without one.
	Goal string `json:"goal"`
	// PausedBy is "goal" while production is paused because the plan was changed
	// by someone else than the pilot on the site; PausedSource says by whom.
	PausedBy     string `json:"pausedBy"`
	PausedSource string `json:"pausedSource"`
	// Waiting holds the stops that only the pilot can end.
	Waiting []Waiting `json:"waiting"`
	// HoldStartsMs is for how long from the moment of the reply no job may be
	// started: the engine has just been moved, or the outcome of an action is not
	// known yet. See HoldFor.
	HoldStartsMs int64 `json:"holdStartsMs"`
}

// maxHoldStarts bounds what one reply may hold. The site repeats a hold that goes
// on in every reply.
const maxHoldStarts = time.Hour

// HoldFor gives a holdStartsMs as a duration.
func HoldFor(ms int64) time.Duration {
	return time.Duration(min(max(ms, 0), maxHoldStarts.Milliseconds())) * time.Millisecond
}

// ParseProduction reads the settings out of raw into p, which is them or has them
// embedded. A site that does not say for how long starts are held is not
// understood.
func ParseProduction(raw []byte, into any, p *Production) error {
	p.HoldStartsMs = -1
	if err := json.Unmarshal(raw, into); err != nil {
		return err
	}
	if p.HoldStartsMs < 0 {
		return errors.New("no usable holdStartsMs")
	}
	return nil
}

// Waiting is one stop of an engine that waits for the pilot to go on.
type Waiting struct {
	Reason string `json:"reason"`
	Recipe string `json:"recipe"`
}

// parseProduction gives nil for anything it cannot read: what is not understood
// allows nothing, and it must not stop the snapshots.
func parseProduction(raw json.RawMessage) *Production {
	var p Production
	if len(raw) == 0 || ParseProduction(raw, &p, &p) != nil {
		return nil
	}
	return &p
}

// Decision is one line of the feed about what the engine did or could not do.
type Decision struct {
	At       int64  `json:"at"`
	Kind     string `json:"kind"`
	ModuleID string `json:"moduleId,omitempty"`
	Recipe   string `json:"recipe,omitempty"`
	RecipeID string `json:"recipeId,omitempty"`
	Runs     int    `json:"runs,omitempty"`
	// Reason says what a decision of kind waiting_pilot waits for, and that one of
	// kind stuck is of an excluded module.
	Reason string `json:"reason,omitempty"`
	// Resume, of a waiting_pilot only, is the last Production.Resume the engine
	// had seen: the site drops one that is older than the pilot's last.
	Resume *uint64 `json:"resume,omitempty"`
	Text   string  `json:"text"`
}

// The most the site takes of decisions in one request, and of their texts.
const (
	MaxDecisions    = 50
	MaxDecisionText = 200
)

// DecisionsReply is what the site did with the decisions: Skipped are those of a
// kind it does not know.
type DecisionsReply struct {
	Stored  int `json:"stored"`
	Skipped int `json:"skipped"`
}

// PostDecisions sends at most MaxDecisions lines.
func (c *Client) PostDecisions(ctx context.Context, token string, decisions []Decision) (DecisionsReply, error) {
	var answer DecisionsReply
	_, err := c.postPacked(ctx, "/bridge/decisions", token, map[string]any{"decisions": decisions}, MaxWire, &answer)
	return answer, err
}

// maxIndustry is the most of the industry in a request for a plan.
const maxIndustry = 1 << 20

// Plan asks the site what is still to be made. cargo and industry are the
// game's replies; only the fields the planner reads leave the computer, and the names of
// containers are none of them. refine says that steps that refine are understood: the
// site leaves them out for a program that does not say so.
func (c *Client) Plan(ctx context.Context, token string, cargo, industry json.RawMessage) (json.RawMessage, error) {
	modules, err := reply.Industry(industry, maxIndustry)
	if err != nil {
		return nil, err
	}
	var plan json.RawMessage
	_, err = c.postPacked(ctx, "/bridge/plan", token, map[string]any{"cargo": reply.Cargo(cargo), "industry": json.RawMessage(modules), "refine": true}, MaxWire, &plan)
	return plan, err
}

// Result kinds of a call the site asked for.
const (
	ResultOK = "ok"
	// ResultGame: the game answered with a refusal.
	ResultGame = "game"
	// ResultPipe: there was no answer, the call may have been executed.
	ResultPipe = "pipe"
	// The rest say that the call was not executed.
	ResultNotAllowed = "not_allowed"
	ResultNotSent    = "not_sent"
	ResultExpired    = "expired"
)

// CallResult is what became of a call.
type CallResult struct {
	// Reply is the game's reply, a JSON object, or {} if there is none.
	Reply  json.RawMessage `json:"reply"`
	Kind   string          `json:"kind"`
	Reason string          `json:"reason,omitempty"`
}

// maxResult is the most a result may take before it is compressed.
const maxResult = 1 << 20

// PostResult answers a call. A result the site would not take gives ErrTooLarge
// without being sent.
func (c *Client) PostResult(ctx context.Context, token, id string, r CallResult) error {
	if !printableID.MatchString(id) {
		return errors.New("the call has no usable id")
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if body, _ := c.pack(data); len(data) > maxResult || len(body) > MaxWire {
		return fmt.Errorf("%w: %d bytes", ErrTooLarge, len(data))
	}
	_, err = c.postPacked(ctx, "/bridge/calls/"+id+"/result", token, r, MaxWire, nil)
	return err
}

// Tokens gives access tokens and is told of refused ones.
type Tokens interface {
	Token(ctx context.Context) (string, error)
	Invalidate(access string)
}

// WithToken runs f with a token, and once more with a new one if the site
// refused the first.
func WithToken(ctx context.Context, tokens Tokens, f func(token string) error) error {
	token, err := tokens.Token(ctx)
	if err != nil {
		return err
	}
	err = f(token)
	if StatusOf(err) != http.StatusUnauthorized {
		return err
	}
	tokens.Invalidate(token)
	if token, err = tokens.Token(ctx); err != nil {
		return err
	}
	return f(token)
}

// StatusOf is the HTTP status of the site's refusal, or 0 for any other error.
func StatusOf(err error) int {
	var api *APIError
	if errors.As(err, &api) {
		return api.Status
	}
	return 0
}

// CodeOf is the site's own code of a refusal, or empty.
func CodeOf(err error) string {
	var api *APIError
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}
