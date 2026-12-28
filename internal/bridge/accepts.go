package bridge

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"

	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/observe"
)

// This file tells the site how much of the cargo the game takes for a recipe. A stack can
// lose the trait an input asks for, and its type does not show that: only the list of
// stacks in list_recipes does. What the engine asks for anyway is used; see refresh for
// what is asked for besides.

const (
	// The most the site takes of a list, and of each part of it.
	maxAcceptRecipes = 200
	maxAcceptInputs  = 16
	maxAcceptTypes   = 64
	maxAcceptBytes   = 32 << 10
	// maxAsked is how many recipes are asked for anew at one reading of the cargo.
	maxAsked = 8
)

type stack struct {
	typeID   int64
	quantity float64
}

// asked is what the game said about the input of one recipe.
type asked struct {
	id     int64
	module json.RawMessage // where it was asked for
	inputs [][]string      // by input: the stacks that qualify
	types  map[int64]bool  // whatever could be an input, qualified or not
	// base holds the stacks of these types in the cargo then.
	base map[string]stack
	// stale: the cargo has got something since that the game was not asked about. tried:
	// it was asked again, with no usable answer, and the cargo has not changed since.
	stale, tried bool
	turn         int
}

type accepts struct {
	// taken: the site has said that it takes the list.
	taken   bool
	recipes map[string]*asked
	cargo   map[string]stack // the last reading, nil if there is none
	turns   int
	rest    rest            // of refresh, while list_recipes gets no answer
	list    json.RawMessage // for the site, nil if there is nothing to tell
}

// hear takes a reply to list_recipes. It counts only for a recipe whose inputs all come
// with their stacks: the game lists them if it is asked for that recipe alone.
func (a *accepts) hear(args map[string]json.RawMessage, raw []byte) {
	var reply struct {
		Recipes []struct {
			ID     observe.ID `json:"recipe_id"`
			Inputs []struct {
				TypeID     int64 `json:"type_id"`
				Qualifying []struct {
					TypeID int64 `json:"type_id"`
				} `json:"qualifying_types"`
				Stacks []struct {
					ID       observe.ID `json:"item_id"`
					TypeID   int64      `json:"type_id"`
					Quantity float64    `json:"quantity"`
				} `json:"stacks"`
			} `json:"inputs_per_run"`
		} `json:"recipes"`
	}
	if a.cargo == nil || json.Unmarshal(raw, &reply) != nil {
		return
	}
	for _, r := range reply.Recipes {
		id, err := strconv.ParseInt(string(r.ID), 10, 64)
		if err != nil || id <= 0 || id > maxTypeID || len(r.Inputs) == 0 || len(r.Inputs) > maxAcceptInputs {
			continue
		}
		a.turns++
		told := &asked{id: id, module: args["module_id"], types: map[int64]bool{}, base: map[string]stack{}, turn: a.turns}
		for _, in := range r.Inputs {
			if in.Stacks == nil {
				told = nil
				break
			}
			told.types[in.TypeID] = true
			for _, q := range in.Qualifying {
				told.types[q.TypeID] = true
			}
			ids := []string{}
			for _, s := range in.Stacks {
				told.types[s.TypeID] = true
				told.base[string(s.ID)] = stack{s.TypeID, s.Quantity}
				ids = append(ids, string(s.ID))
			}
			told.inputs = append(told.inputs, ids)
		}
		if told == nil {
			continue
		}
		for id, s := range a.cargo {
			if _, listed := told.base[id]; !listed && told.types[s.typeID] {
				told.base[id] = s
			}
		}
		if a.recipes == nil {
			a.recipes = map[string]*asked{}
		}
		a.recipes[string(r.ID)] = told
	}
	for len(a.recipes) > maxAcceptRecipes {
		oldest := ""
		for id, r := range a.recipes {
			if oldest == "" || r.turn < a.recipes[oldest].turn {
				oldest = id
			}
		}
		delete(a.recipes, oldest)
	}
}

// read takes a list_cargo reply.
func (a *accepts) read(raw []byte) {
	var reply struct {
		Items []json.RawMessage `json:"items"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Items == nil {
		return
	}
	cargo := map[string]stack{}
	for _, item := range reply.Items {
		var in struct {
			ID       observe.ID `json:"item_id"`
			TypeID   int64      `json:"type_id"`
			Quantity float64    `json:"quantity"`
		}
		if json.Unmarshal(item, &in) == nil && in.ID != "" && in.TypeID > 0 && in.TypeID <= maxTypeID && in.Quantity >= 0 {
			cargo[string(in.ID)] = stack{in.TypeID, in.Quantity}
		}
	}
	changed := len(cargo) != len(a.cargo)
	for id, s := range cargo {
		changed = changed || a.cargo[id] != s
	}
	a.cargo = cargo
	for _, r := range a.recipes {
		r.tried = r.tried && !changed
		r.follow(cargo)
	}
	a.list = a.make()
}

// follow goes on with what the game said as long as the cargo has only less of it. A new
// stack that could be an input, or one that has grown, may lack the trait or have it.
func (r *asked) follow(cargo map[string]stack) {
	now := map[string]stack{}
	for id, s := range cargo {
		if !r.types[s.typeID] {
			continue
		}
		if was, known := r.base[id]; !known || s.quantity > was.quantity+1e-6 {
			r.stale = true
		}
		now[id] = s
	}
	r.base = now
}

type acceptedType struct {
	TypeID   int64   `json:"type_id"`
	Quantity float64 `json:"quantity"`
}

type acceptedRecipe struct {
	RecipeID int64            `json:"recipe_id"`
	Inputs   [][]acceptedType `json:"inputs"`
}

// make sums the stacks in the cargo by type: neither the id of a stack nor a name goes
// out. The same cargo gives the same bytes.
func (a *accepts) make() json.RawMessage {
	rows := []acceptedRecipe{}
	for _, r := range a.recipes {
		if r.stale {
			continue
		}
		row, fits := acceptedRecipe{RecipeID: r.id, Inputs: [][]acceptedType{}}, true
		for _, ids := range r.inputs {
			byType := map[int64][]float64{}
			for _, id := range ids {
				if s, ok := a.cargo[id]; ok {
					byType[s.typeID] = append(byType[s.typeID], s.quantity)
				}
			}
			input := []acceptedType{}
			for typeID, quantities := range byType {
				slices.Sort(quantities) // The sum of floats depends on the order.
				total := 0.0
				for _, q := range quantities {
					total += q
				}
				fits = fits && !math.IsInf(total, 0)
				input = append(input, acceptedType{typeID, total})
			}
			slices.SortFunc(input, func(x, y acceptedType) int { return int(x.TypeID - y.TypeID) })
			fits = fits && len(input) <= maxAcceptTypes
			row.Inputs = append(row.Inputs, input)
		}
		if fits {
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(x, y acceptedRecipe) int { return int(x.RecipeID - y.RecipeID) })
	for len(rows) > 0 {
		if out, err := json.Marshal(rows); err == nil && len(out) <= maxAcceptBytes {
			return out
		}
		rows = rows[:len(rows)*3/4]
	}
	return nil // The site takes no empty list.
}

// with puts the list into the cargo of a snapshot.
func (a *accepts) with(cargo []byte) []byte {
	if !a.taken || a.list == nil || len(cargo) < 2 || cargo[len(cargo)-1] != '}' {
		return cargo
	}
	return slices.Concat(cargo[:len(cargo)-1], []byte(`,"accepts":`), a.list, []byte(`}`))
}

// refresh asks the game again about the recipes the cargo has got new stacks for. While
// production runs the engine does that itself. Otherwise each recipe the engine has asked
// about in this run is asked about once for a change of the cargo, and no more than
// maxAsked of them at one reading of it, which is once a minute as a rule.
func (l *Loop) refresh(ctx context.Context) outcome {
	a := &l.accepts
	if !a.taken || l.Produce == nil || l.Produce.Gate.Control().State == engine.StateRunning || !a.rest.over(l.now()) {
		return readOK
	}
	var due []*asked
	for _, r := range a.recipes {
		if r.stale && !r.tried {
			due = append(due, r)
		}
	}
	slices.SortFunc(due, func(x, y *asked) int { return x.turn - y.turn })
	for _, r := range due[:min(len(due), maxAsked)] {
		r.tried = true
		args := map[string]json.RawMessage{"module_id": r.module, "recipe_id": json.RawMessage(strconv.FormatInt(r.id, 10))}
		l.keepStatusFresh()
		reply, err := l.GP.Call(ctx, "list_recipes", args)
		if ctx.Err() != nil {
			return readOK
		}
		kind := gp.Kind(reply, err)
		if a.rest.took(kind, l.now()); kind == gp.Pipe {
			break
		}
		switch kind {
		case gp.OK:
			a.hear(args, reply.Raw)
		case gp.Game: // The module is of another ship, it may be.
		default:
			return l.classify(ctx, "list_recipes", reply, err)
		}
	}
	a.list = a.make()
	return readOK
}
