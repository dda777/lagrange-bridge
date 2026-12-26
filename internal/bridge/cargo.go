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
// aggregateCargo returns is the only part of it that leaves the computer.

const (
	maxCargoRows = 2000
	maxTypeName  = 64
	maxUnit      = 16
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

// text is raw as a string of at most limit characters, or "" if it is not one.
func text(raw json.RawMessage, limit int) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return truncate(s, limit)
}
