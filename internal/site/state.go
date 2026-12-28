package site

import (
	"bytes"
	"compress/gzip"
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
	// Industry is the known fields of the game's list_industry reply. Cargo is
	// the totals per item type made of list_cargo. Either may be nil.
	Industry   json.RawMessage `json:"industry"`
	IndustryAt *int64          `json:"industryAt"`
	Cargo      json.RawMessage `json:"cargo"`
	CargoAt    *int64          `json:"cargoAt"`
	// CargoSame means the cargo read at CargoAt is what the site already has,
	// so Cargo is nil.
	CargoSame    bool `json:"cargoSame,omitempty"`
	CargoDropped bool `json:"cargoDropped,omitempty"`
	// Nearby is what lies in space around the ship, or nil. It goes out only to a
	// site that has said it takes it, see Reply.
	Nearby *Nearby `json:"nearby,omitempty"`
	Events []Event `json:"events"`
}

// Nearby holds objects that can be picked up, read at At. Same means they are
// those the site already has, so there are no Items.
type Nearby struct {
	At    int64           `json:"at"`
	Items json.RawMessage `json:"items,omitempty"`
	Same  bool            `json:"same,omitempty"`
	// Docked: the ship is docked, so the game refuses every pick-up. nil if that is
	// not known, and towards a site that has not said that it takes it.
	Docked *bool `json:"docked,omitempty"`
	// Place is the number of the place the list was read at. Two lists with the same
	// number were read near each other, so what was within reach in the first and is not
	// in the second is no longer there. nil if that is not known, or the site has not
	// said that it takes it.
	Place *int64 `json:"place,omitempty"`
}

type Bridge struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
	Engine   string `json:"engine"`
	// Loot: whether things may be picked up through this bridge (--loot). nil
	// towards a site that has not said that it takes what lies nearby.
	Loot *bool `json:"loot,omitempty"`
	// Only holds the ids of the only modules this run acts in (--only). It goes out
	// only to a site that has said it takes it; none means every module.
	Only []string `json:"only,omitempty"`
	// Refine: the engine in this program honours the level of a step that refines. The
	// site gives no such steps to a bridge without it.
	Refine bool `json:"refine,omitempty"`
	// Actions is the most jobs the engine in this program collects and starts after one look
	// at the modules. It goes out only to a site that has said it takes it, and only if the
	// engine runs here; without it the site counts with 1.
	Actions int `json:"actions,omitempty"`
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

// ErrTooLarge means the site refused a body for its size, or would.
var ErrTooLarge = errors.New("the data is too large for the site")

// Reply is what the site answers to a snapshot it has taken.
type Reply struct {
	// PollMs is how often the site wants the next snapshots.
	PollMs int `json:"pollMs"`
	// NeedCargo asks for the cargo in the next snapshot.
	NeedCargo bool `json:"needCargo"`
	// CargoSpace: the site takes the room in the cargo along with its totals.
	CargoSpace bool `json:"cargoSpace"`
	// CargoContainers: the site takes the room in each container as well.
	CargoContainers bool `json:"cargoContainers"`
	// CargoAccepts: the site takes, along with the cargo, how much of it the game takes for
	// the recipes it was asked about.
	CargoAccepts bool `json:"cargoAccepts"`
	// Nearby: the site takes Snapshot.Nearby and Bridge.Loot; NeedNearby asks for
	// the list in the next snapshot.
	Nearby     bool `json:"nearby"`
	NeedNearby bool `json:"needNearby"`
	// Docked: the site takes Nearby.Docked.
	Docked bool `json:"docked"`
	// Place: the site takes Nearby.Place.
	Place bool `json:"place"`
	// Only: the site takes Bridge.Only.
	Only bool `json:"only"`
	// Refine: the site takes Bridge.Refine.
	Refine bool `json:"refine"`
	// Actions: the site takes Bridge.Actions.
	Actions bool `json:"actions"`
	// Production is what the pilot has set on the site, or nil if the site did
	// not say or said it in a form that is not understood.
	Production *Production `json:"-"`
	// GzipRefused is set by the call that found the site does not take
	// compressed snapshots; none is compressed after it.
	GzipRefused bool `json:"-"`
}

// MaxWire is the most a body may take on the wire: the site allows 250 KB to a
// snapshot, and the proxy before it 256 KB to anything.
const MaxWire = 250_000

// gzipOver is the size from which a snapshot is sent compressed.
const gzipOver = 1024

// WireSize is the size of the body PostState would send for s.
func (c *Client) WireSize(s Snapshot) int {
	// The replies in s were parsed as JSON when read, so this cannot fail.
	data, _ := json.Marshal(s)
	body, _ := c.pack(data)
	return len(body)
}

// pack compresses data if it is large and the site takes it, and returns the
// body with its Content-Encoding.
func (c *Client) pack(data []byte) ([]byte, string) {
	if len(data) <= gzipOver || c.noGzip.Load() {
		return data, ""
	}
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	// A write to a buffer does not fail.
	_, _ = w.Write(data)
	_ = w.Close()
	return b.Bytes(), "gzip"
}

// PostState sends a snapshot. A site that does not take it compressed gets it
// once more as it is, and nothing compressed after that.
func (c *Client) PostState(ctx context.Context, token string, s Snapshot) (Reply, error) {
	var reply struct {
		Reply
		Production json.RawMessage `json:"production"`
	}
	refused, err := c.postPacked(ctx, "/bridge/state", token, s, MaxWire, &reply)
	if err != nil {
		return Reply{GzipRefused: refused}, err
	}
	reply.GzipRefused = refused
	reply.Reply.Production = parseProduction(reply.Production)
	return reply.Reply, nil
}

// postPacked posts in as JSON, compressed if that is worth it. gzipRefused says
// that this call found the site takes no compressed bodies. Any body that does
// not fit gives ErrTooLarge.
func (c *Client) postPacked(ctx context.Context, path, token string, in any, limit int, out any) (gzipRefused bool, err error) {
	data, err := json.Marshal(in)
	if err != nil {
		return false, err
	}
	post := func(body []byte, encoding string) error {
		return c.send(ctx, http.MethodPost, path, token, body, encoding, out)
	}
	body, encoding := c.pack(data)
	err = post(body, encoding)
	var api *APIError
	if encoding != "" && errors.As(err, &api) && api.Status == http.StatusUnsupportedMediaType {
		c.noGzip.Store(true)
		gzipRefused = true
		if len(data) > limit {
			return true, fmt.Errorf("%w: %w", ErrTooLarge, err)
		}
		err = post(data, "")
	}
	if errors.As(err, &api) && api.Status == http.StatusRequestEntityTooLarge {
		err = fmt.Errorf("%w: %w", ErrTooLarge, err)
	}
	return gzipRefused, err
}
