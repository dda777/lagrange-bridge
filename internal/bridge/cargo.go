package bridge

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
)

// This file is all that is made of the game's list_cargo reply: what
// aggregateCargo and withSpace return is the only part of it that leaves the
// computer.

const (
	maxCargoRows = 2000
	maxTypeName  = 64
	maxUnit      = 16
	// maxContainers is how many containers are listed by their size.
	maxContainers = 32
	// maxTypeID is the largest whole number the site can hold exactly.
	maxTypeID = 1<<53 - 1
)

// cargoRow is the total of one type of item.
type cargoRow struct {
	TypeID   int64   `json:"type_id"`
	TypeName string  `json:"type_name"`
	Quantity float64 `json:"quantity"`
	Unit     string  `json:"unit"`
}

// cargoStats counts what was left out: rows of the reply that could not be
// used, and types over maxCargoRows.
type cargoStats struct{ skipped, cut int }

var errNotCargo = errors.New("the list_cargo reply has no list of items")

// aggregateCargo turns a list_cargo reply into {"items":[...]} with one row per
// type, sorted by type_id. The same cargo always gives the same bytes, in
// whatever order the game lists it.
func aggregateCargo(raw []byte) ([]byte, cargoStats, error) {
	var stats cargoStats
	var reply struct {
		Items *[]json.RawMessage `json:"items"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Items == nil {
		return nil, stats, errNotCargo
	}

	stacks := map[int64][]float64{}
	names, units := map[int64]string{}, map[int64]string{}
	for _, item := range *reply.Items {
		var in struct {
			TypeID   json.RawMessage `json:"type_id"`
			TypeName json.RawMessage `json:"type_name"`
			Quantity json.RawMessage `json:"quantity"`
			Unit     json.RawMessage `json:"unit"`
		}
		if json.Unmarshal(item, &in) != nil {
			stats.skipped++
			continue
		}
		// The texts of the numbers are parsed, so a string or a null is no
		// number, and type_id has to be a whole one.
		id, errID := strconv.ParseInt(string(bytes.TrimSpace(in.TypeID)), 10, 64)
		quantity, errQuantity := strconv.ParseFloat(string(bytes.TrimSpace(in.Quantity)), 64)
		if errID != nil || id <= 0 || id > maxTypeID || errQuantity != nil || quantity < 0 || math.IsInf(quantity, 0) || math.IsNaN(quantity) {
			stats.skipped++
			continue
		}
		name, unit := text(in.TypeName, maxTypeName), text(in.Unit, maxUnit)
		// Stacks of one type that disagree get the first name in order.
		if _, seen := stacks[id]; !seen || name < names[id] {
			names[id] = name
		}
		if _, seen := stacks[id]; !seen || unit < units[id] {
			units[id] = unit
		}
		stacks[id] = append(stacks[id], quantity)
	}

	rows := make([]cargoRow, 0, len(stacks))
	for id, quantities := range stacks {
		// The sum of floats depends on the order of its terms.
		slices.Sort(quantities)
		total := 0.0
		for _, q := range quantities {
			if math.IsInf(total+q, 0) {
				stats.skipped++
				continue
			}
			total += q
		}
		rows = append(rows, cargoRow{TypeID: id, TypeName: names[id], Quantity: total, Unit: units[id]})
	}
	if len(rows) > maxCargoRows {
		slices.SortFunc(rows, func(a, b cargoRow) int {
			return cmp.Or(cmp.Compare(b.Quantity, a.Quantity), cmp.Compare(a.TypeID, b.TypeID))
		})
		stats.cut = len(rows) - maxCargoRows
		rows = rows[:maxCargoRows]
	}
	slices.SortFunc(rows, func(a, b cargoRow) int { return cmp.Compare(a.TypeID, b.TypeID) })

	out, err := json.Marshal(struct {
		Items []cargoRow `json:"items"`
	}{rows})
	return out, stats, err
}

// cargoSpace is the room in all containers together, in m3. Largest is the free
// room of the one that has most.
type cargoSpace struct {
	Capacity float64 `json:"capacity"`
	Used     float64 `json:"used"`
	Free     float64 `json:"free"`
	Largest  float64 `json:"largest"`
	// Containers holds the largest containers first. One unit of an item cannot
	// be split between two of them.
	Containers []containerSpace `json:"containers,omitempty"`
}

// containerSpace is all that is told about one container: no name, no id and
// nothing of what is in it.
type containerSpace struct {
	Capacity float64 `json:"capacity"`
	Free     float64 `json:"free"`
}

// withSpace adds the room in the cargo to totals, which aggregateCargo made of the
// same reply: spaced has the sums, listed each container too. Containers for one
// kind of item only do not count. If any other cannot be read, the totals stay as
// they are: half a number would mislead.
func withSpace(totals, raw []byte) (spaced, listed []byte) {
	var reply struct {
		Containers []struct {
			Capacity, Used, Free *float64
			Dedicated            *bool
		}
	}
	if json.Unmarshal(raw, &reply) != nil {
		return totals, totals
	}
	var s cargoSpace
	var containers []containerSpace
	for _, c := range reply.Containers {
		if c.Dedicated != nil && *c.Dedicated {
			continue
		}
		if c.Dedicated == nil || c.Capacity == nil || c.Used == nil || c.Free == nil || min(*c.Capacity, *c.Used) < 0 {
			return totals, totals
		}
		// A container filled past its room has a free room below zero: it takes
		// nothing, and that says nothing about the others.
		*c.Free = max(*c.Free, 0)
		containers = append(containers, containerSpace{liters(*c.Capacity), liters(*c.Free)})
		s.Capacity, s.Used, s.Free = s.Capacity+*c.Capacity, s.Used+*c.Used, s.Free+*c.Free
		s.Largest = max(s.Largest, *c.Free)
	}
	if len(containers) == 0 {
		return totals, totals
	}
	// In whole litres: the order of the containers must not show in the sum.
	for _, v := range []*float64{&s.Capacity, &s.Used, &s.Free, &s.Largest} {
		*v = liters(*v)
	}
	spaced = addSpace(totals, s)
	slices.SortFunc(containers, func(a, b containerSpace) int {
		return cmp.Or(cmp.Compare(b.Capacity, a.Capacity), cmp.Compare(b.Free, a.Free))
	})
	s.Containers = containers[:min(len(containers), maxContainers)]
	return spaced, addSpace(totals, s)
}

func liters(v float64) float64 { return math.Round(v*1000) / 1000 }

func addSpace(totals []byte, s cargoSpace) []byte {
	var cargo struct {
		Items json.RawMessage `json:"items"`
		Space cargoSpace      `json:"space"`
	}
	cargo.Space = s
	if json.Unmarshal(totals, &cargo) != nil {
		return totals
	}
	out, err := json.Marshal(cargo)
	if err != nil {
		return totals
	}
	return out
}

// text is raw as a string of at most limit characters, or "" if it is not one.
func text(raw json.RawMessage, limit int) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return truncate(s, limit)
}
