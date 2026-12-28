// Package nearby makes of the game's replies about objects in space what may
// leave the computer: things to pick up, and what came of picking one up. Ships,
// pilots and names given by players end here.
package nearby

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
)

const (
	// Reach is how near the ship has to be, in metres, to take or loot something.
	Reach = 2500
	// Radius is how far around the ship is looked, in metres: four times the
	// reach. What is just out of reach is seen, and a pile the ship flies to does
	// not first appear when it is there.
	Radius = 10_000
	// MaxItems is also the most the game lists.
	MaxItems = 100
	MaxBytes = 16 << 10
	maxName  = 64
	// step is what distances are rounded up to: a ship that drifts by a metre is
	// not news. Reach is a multiple of it, so rounding moves nothing across it.
	step = 10
	// maxTypeID is the largest whole number the site can hold exactly.
	maxTypeID = 1<<53 - 1
)

// The kinds of objects that are kept.
const (
	Ore       = "ore"
	Wreck     = "wreck"
	Container = "container"
)

// Categories of the game that hold these kinds. Ships (6) are none of them and
// are not even asked for.
const (
	celestial = 2
	entity    = 11
	asteroid  = 25
)

// regoliths are the groups of the chunks mining leaves in space. The whole
// asteroids are of the same category, but of other groups.
var regoliths = regexp.MustCompile(`^[A-Z][a-z]+ Regoliths$`)

// Item is all that is told about an object.
type Item struct {
	ID     string `json:"id"`
	TypeID int64  `json:"typeId"`
	// Name is that of the type, never of the object.
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Distance int64  `json:"distance"`
}

// Args are the arguments of the reading.
func Args() map[string]json.RawMessage {
	return map[string]json.RawMessage{
		"distance":     json.RawMessage(strconv.Itoa(Radius)),
		"category_ids": json.RawMessage(`[2,11,25]`),
	}
}

// Command is the one that picks up an object of this kind, or empty.
func Command(kind string) string {
	switch kind {
	case Ore:
		return "take"
	case Wreck, Container:
		return "loot"
	}
	return ""
}

func kindOf(category, group int64, groupName string) string {
	switch {
	case category == asteroid && regoliths.MatchString(groupName):
		return Ore
	case category == celestial && group == 186:
		return Wreck
	// What was thrown out of a hold, and the containers the game puts into space.
	case category == celestial && group == 12, category == entity && group == 306:
		return Container
	}
	return ""
}

var (
	errNoList = errors.New("the list_nearby reply has no list of objects")
	digits    = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// Filter picks the objects that can be picked up out of a list_nearby reply, the
// nearest first. What it cannot read it leaves out.
func Filter(raw []byte) ([]Item, error) {
	var reply struct {
		Objects *[]json.RawMessage `json:"objects"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Objects == nil {
		return nil, errNoList
	}
	items := []Item{}
	seen := map[string]bool{}
	for _, object := range *reply.Objects {
		var in struct {
			Ball      json.RawMessage `json:"ball_id"`
			Category  int64           `json:"category_id"`
			Group     int64           `json:"group_id"`
			GroupName string          `json:"group_name"`
			Type      int64           `json:"type_id"`
			TypeName  string          `json:"type_name"`
			Distance  *float64        `json:"distance"`
			Emptied   bool            `json:"emptied"`
		}
		if json.Unmarshal(object, &in) != nil || in.Emptied {
			continue
		}
		id := string(bytes.Trim(in.Ball, `"`))
		kind := kindOf(in.Category, in.Group, in.GroupName)
		if kind == "" || !digits.MatchString(id) || seen[id] || in.Type <= 0 || in.Type > maxTypeID ||
			in.Distance == nil || *in.Distance < 0 || *in.Distance > Radius {
			continue
		}
		seen[id] = true
		items = append(items, Item{ID: id, TypeID: in.Type, Name: cut(in.TypeName), Kind: kind, Distance: int64(math.Ceil(*in.Distance/step)) * step})
	}
	slices.SortFunc(items, func(a, b Item) int { return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.ID, b.ID)) })
	items = items[:min(len(items), MaxItems)]
	for {
		if out, err := json.Marshal(items); err != nil || len(out) <= MaxBytes {
			return items, err
		}
		items = items[:len(items)*3/4]
	}
}

// Truncated is whether the game left objects out of a list_nearby reply: then one that
// is not in it may still be there.
func Truncated(raw []byte) bool {
	var reply struct {
		Truncated bool `json:"truncated"`
	}
	return json.Unmarshal(raw, &reply) != nil || reply.Truncated
}

// Docked is whether a get_dock_status reply says that the ship is docked, nil if it
// does not say. Nothing else of the reply is read: it names the ship docked to.
func Docked(raw []byte) *bool {
	var reply struct {
		Docked *bool `json:"docked"`
	}
	if json.Unmarshal(raw, &reply) != nil {
		return nil
	}
	return reply.Docked
}

func cut(s string) string {
	if runes := []rune(s); len(runes) > maxName {
		return string(runes[:maxName])
	}
	return s
}

var (
	reasonForm     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	gameReasonForm = regexp.MustCompile(`^[A-Za-z0-9_]{1,80}$`)
)

// Reason lets only a code through: any other text of the game becomes "other".
func Reason(reason string) string {
	if reason == "" || reasonForm.MatchString(reason) {
		return reason
	}
	return "other"
}

// row is one stack in a container.
type row struct {
	TypeID   int64    `json:"type_id"`
	TypeName string   `json:"type_name"`
	Quantity *float64 `json:"quantity,omitempty"`
	Volume   *float64 `json:"volume,omitempty"`
}

// result is all the site is told of a reply to take, loot or list_container.
type result struct {
	Pending   bool `json:"pending,omitempty"`
	CargoFull bool `json:"cargo_full,omitempty"`
	// Prompt: the game asks the pilot something. What it asks stays in the game.
	Prompt     bool   `json:"prompt,omitempty"`
	GameReason string `json:"game_reason,omitempty"`
	// Taken is the number of stacks that have arrived, nil if the game did not say.
	Taken *int `json:"taken,omitempty"`
	// Items is what the container holds, nil if that was not understood.
	Items   *[]row `json:"items,omitempty"`
	LeftOut int    `json:"left_out,omitempty"`
}

// field reads one field of a reply. One that is missing or of another type than
// assumed is the zero value, and takes no other field with it.
func field[T any](in map[string]json.RawMessage, key string) (v T) {
	if json.Unmarshal(in[key], &v) != nil {
		var zero T
		return zero
	}
	return v
}

// Result makes of the game's reply to command what is sent to the site.
func Result(command string, raw []byte) json.RawMessage {
	var reply map[string]json.RawMessage
	var out result
	if json.Unmarshal(raw, &reply) == nil {
		detail := field[map[string]json.RawMessage](field[map[string]json.RawMessage](reply, "data"), "detail")
		out.Pending, out.CargoFull = field[bool](reply, "pending"), field[bool](reply, "cargo_full")
		out.Prompt = given(reply["prompt_id"]) || given(detail["prompt_id"]) || field[string](detail, "reason") == "blocked_by_prompt"
		if reason := field[string](detail, "game_reason"); gameReasonForm.MatchString(reason) {
			out.GameReason = reason
		}
		if taken := field[*[]json.RawMessage](reply, "taken"); command == "loot" && taken != nil {
			n := len(*taken)
			out.Taken = &n
		}
		if items := field[*[]json.RawMessage](reply, "items"); command == "list_container" && items != nil {
			out.Items, out.LeftOut = content(*items)
		}
	}
	text, _ := json.Marshal(out)
	return text
}

// given tells whether a reply names a prompt.
func given(id json.RawMessage) bool {
	s := string(bytes.Trim(id, `"`))
	return s != "" && s != "null" && s != "0"
}

func content(stacks []json.RawMessage) (*[]row, int) {
	rows := []row{}
	for _, stack := range stacks {
		var in row
		if json.Unmarshal(stack, &in) != nil || in.TypeID <= 0 || in.TypeID > maxTypeID || len(rows) == MaxItems {
			continue
		}
		in.TypeName, in.Quantity, in.Volume = cut(in.TypeName), amount(in.Quantity), amount(in.Volume)
		rows = append(rows, in)
	}
	return &rows, len(stacks) - len(rows)
}

func amount(v *float64) *float64 {
	if v == nil || *v < 0 {
		return nil
	}
	return v
}
