package engine

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"

	"github.com/dda777/lagrange-bridge/internal/observe"
)

// ErrHalted: production has been paused or switched off since the engine was last told.
var ErrHalted = errors.New("production does not run any more")

// Planner turns the cargo and the production state into the jobs still to run.
// Both arguments are the game's replies to list_cargo and list_industry; the
// modules the pilot excluded are left out of the latter. ErrHalted says that nothing
// is to be planned now, which is no failure.
type Planner interface {
	Plan(ctx context.Context, cargo, industry json.RawMessage) (Plan, error)
}

// Plan is the work still to be done, in the order to start it.
type Plan struct {
	Steps   []Step
	Missing []string
	Summary string
	// Goal is the version of the goal the plan was made for, if the reply names it.
	Goal string
	// Blocked names the items that cannot be made for lack of a producer.
	Blocked []string
	// Skipped counts the rows that cannot be run in the current modules.
	Skipped int
	// Incomplete: the plan leaves work out, so an empty Steps does not mean the
	// goal is reached.
	Incomplete bool
}

// Step is a number of runs of one recipe in one module. Ids are decimal text:
// some are above 2^53.
type Step struct {
	ModuleID string
	RecipeID string
	Runs     int
	Name     string
	// ItemIDs are the cargo stacks to take the input from, if the plan names them.
	ItemIDs []string
	// Refine: the recipe takes Name apart instead of making it. The goal is the level of
	// that input: Keep units of it stay in the cargo, whatever the runs.
	Refine bool
	Keep   int

	// The same ids as the plan spelled them. They are used only while they
	// agree with the text above, so a Step may be built or changed by hand.
	recipeRaw json.RawMessage
	itemsRaw  []json.RawMessage
}

// kindRefine marks a row of the plan that refines.
const kindRefine = "refine"

var (
	errPlanShape = errors.New("the reply holds no print order")
	moduleSuffix = regexp.MustCompile(`#([0-9]+)$`)
)

// ParsePlan reads the reply of the site's plan command.
func ParsePlan(raw json.RawMessage) (Plan, error) {
	var reply struct {
		Summary    string `json:"summary"`
		Goal       string `json:"goal"`
		PrintOrder []struct {
			// Kind is missing for a print.
			Kind  string `json:"kind"`
			Input struct {
				Leave float64 `json:"leave"`
			} `json:"input"`
			Module       string            `json:"module"`
			Item         string            `json:"item"`
			RecipeID     json.RawMessage   `json:"recipeId"`
			Runs         float64           `json:"runs"`
			TotalRuns    float64           `json:"totalRuns"`
			NeedsInstall any               `json:"needsInstall"`
			ItemIDs      []json.RawMessage `json:"itemIds"`
		} `json:"printOrder"`
		Missing struct {
			Materials []struct {
				Need any `json:"need"`
			} `json:"materials"`
			Ores []struct {
				Item any `json:"item"`
			} `json:"ores"`
			NoSource []struct {
				Need any `json:"need"`
			} `json:"noSource"`
		} `json:"missing"`
		Blocked   []json.RawMessage `json:"blocked"`
		Remaining []json.RawMessage `json:"remaining"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.PrintOrder == nil {
		return Plan{}, errPlanShape
	}
	plan := Plan{Summary: reply.Summary, Goal: reply.Goal}
	for _, row := range reply.PrintOrder {
		module := moduleSuffix.FindStringSubmatch(row.Module)
		recipe, ok := idText(row.RecipeID)
		if module == nil || !ok || truthy(row.NeedsInstall) || row.Kind != "" && row.Kind != kindRefine {
			plan.Skipped++
			continue
		}
		step := Step{ModuleID: module[1], RecipeID: recipe, Runs: int(row.Runs), Name: row.Item, recipeRaw: row.RecipeID}
		if row.Kind == kindRefine {
			step.Refine, step.Keep = true, max(0, int(math.Ceil(row.Input.Leave)))
		}
		if row.TotalRuns > 0 {
			step.Runs = int(row.TotalRuns)
		}
		if step.Runs < 1 {
			plan.Skipped++
			continue
		}
		for _, item := range row.ItemIDs {
			id, ok := idText(item)
			if !ok {
				return Plan{}, errPlanShape
			}
			step.ItemIDs = append(step.ItemIDs, id)
			step.itemsRaw = append(step.itemsRaw, item)
		}
		plan.Steps = append(plan.Steps, step)
	}
	for _, m := range reply.Missing.Materials {
		plan.addMissing(m.Need)
	}
	for _, o := range reply.Missing.Ores {
		plan.addMissing(o.Item)
	}
	for _, n := range reply.Missing.NoSource {
		plan.addMissing(n.Need)
	}
	for _, raw := range reply.Blocked {
		plan.addBlocked(raw)
	}
	missing := len(reply.Missing.Materials) + len(reply.Missing.Ores) + len(reply.Missing.NoSource)
	plan.Incomplete = plan.Skipped+missing+len(reply.Blocked) > 0 || len(reply.PrintOrder) == 0 && len(reply.Remaining) > 0
	return plan, nil
}

func (p *Plan) addBlocked(raw json.RawMessage) {
	var row struct {
		Items    []string `json:"items"`
		Producer string   `json:"needsProducer"`
	}
	// A row of another shape still makes the plan incomplete.
	_ = json.Unmarshal(raw, &row)
	for _, item := range row.Items {
		if row.Producer != "" {
			item += " (no " + row.Producer + ")"
		}
		p.Blocked = append(p.Blocked, item)
	}
}

func (p *Plan) addMissing(name any) {
	if s, ok := name.(string); ok && s != "" {
		p.Missing = append(p.Missing, s)
	}
}

// truthy: the row may carry a flag or a text saying what to install.
func truthy(v any) bool { return v != nil && v != false && v != "" }

func idText(raw json.RawMessage) (string, bool) {
	var id observe.ID
	if len(raw) == 0 || json.Unmarshal(raw, &id) != nil {
		return "", false
	}
	return string(id), id != ""
}

// maxSafeDigits is a length every number of which JSON keeps exact.
const maxSafeDigits = 15

// rawID spells an id for the game: as it was received if raw is that id, or
// else the way the game does, a number while it is exact and a string above.
func rawID(id string, raw json.RawMessage) json.RawMessage {
	if text, ok := idText(raw); ok && text == id {
		return raw
	}
	if len(id) <= maxSafeDigits {
		return json.RawMessage(id)
	}
	return json.RawMessage(`"` + id + `"`)
}

func (s Step) recipeArg() json.RawMessage { return rawID(s.RecipeID, s.recipeRaw) }

func (s Step) itemsArg() json.RawMessage {
	ids := make([]json.RawMessage, len(s.ItemIDs))
	for i, id := range s.ItemIDs {
		var raw json.RawMessage
		if i < len(s.itemsRaw) {
			raw = s.itemsRaw[i]
		}
		ids[i] = rawID(id, raw)
	}
	// An id that is not JSON yields nothing, and the allow list refuses that.
	arg, _ := json.Marshal(ids)
	return arg
}
