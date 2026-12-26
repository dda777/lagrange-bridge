package site

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// Snapshot is the body of POST /bridge/state. The site refuses fields it does
// not know, so what is listed here is all that can be sent.
type Snapshot struct {
	V      int    `json:"v"`
	At     int64  `json:"at"`
	Bridge Bridge `json:"bridge"`
	// Game is "closed" or "running".
	Game string `json:"game"`
	Ship *Ship  `json:"ship"`
	// Industry is the game's list_industry reply as it is. Cargo is the totals
	// per item type made of list_cargo. Either may be nil.
	Industry     json.RawMessage `json:"industry"`
	IndustryAt   *int64          `json:"industryAt"`
	Cargo        json.RawMessage `json:"cargo"`
	CargoAt      *int64          `json:"cargoAt"`
	CargoDropped bool            `json:"cargoDropped,omitempty"`
	Events       []Event         `json:"events"`
}

type Bridge struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
	Engine   string `json:"engine"`
}

// Ship is all that is told about the ship: no position and no ids.
type Ship struct {
	Name     *string `json:"name"`
	TypeName *string `json:"typeName"`
	InSpace  bool    `json:"inSpace"`
	Berthed  bool    `json:"berthed"`
}

type Event struct {
	At   int64          `json:"at"`
	Kind string         `json:"kind"`
	Data map[string]any `json:"data"`
}

// ErrTooLarge means the site refused a snapshot for its size.
var ErrTooLarge = errors.New("the snapshot is too large for the site")

// PostState sends a snapshot and returns how often the site wants the next ones,
// in milliseconds.
func (c *Client) PostState(ctx context.Context, token string, s Snapshot) (pollMs int, err error) {
	var reply struct {
		PollMs int `json:"pollMs"`
	}
	err = c.Do(ctx, http.MethodPost, "/bridge/state", token, s, &reply)
	var api *APIError
	if errors.As(err, &api) && api.Status == http.StatusRequestEntityTooLarge {
		return 0, fmt.Errorf("%w: %w", ErrTooLarge, err)
	}
	return reply.PollMs, err
}
