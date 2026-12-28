// Package observe turns two readings of the production into events. It is pure:
// it calls neither the game nor the site.
package observe

import (
	"encoding/json"
	"errors"
	"time"
)

// Kinds of the events Diff derives.
const (
	JobStarted    = "job_started"
	JobReady      = "job_ready"
	JobCollected  = "job_collected"
	JobPaused     = "job_paused"
	JobResumed    = "job_resumed"
	ModuleOffline = "module_offline"
)

// Job states of the game the rules look at.
const (
	running = "running"
	ready   = "ready"
	paused  = "paused"
)

// Module is one industry module. Ids are kept as strings: some are above 2^53.
type Module struct {
	ID     string
	Name   string
	Online bool
	Job    *Job
}

type Job struct {
	ID       string
	RecipeID string
	Recipe   string
	State    string
	Runs     int
	RunsDone int
}

type Event struct {
	At   time.Time
	Kind string
	Data map[string]any
}

// Diff compares two readings module by module. A module that is in only one of
// them gives no event, so the first reading (prev is nil) gives none, and
// neither does a change of ship or character.
func Diff(prev, cur []Module, at time.Time) []Event {
	before := make(map[string]Module, len(prev))
	for _, m := range prev {
		before[m.ID] = m
	}
	var events []Event
	add := func(kind string, m Module, job *Job) {
		data := map[string]any{"module": m.Name}
		if job != nil {
			data["recipe"], data["recipeId"], data["runs"] = job.Recipe, job.RecipeID, job.Runs
		}
		events = append(events, Event{At: at, Kind: kind, Data: data})
	}
	for _, m := range cur {
		old, ok := before[m.ID]
		if !ok {
			continue
		}
		switch was, is := old.Job, m.Job; {
		case was != nil && is != nil && was.ID == is.ID:
			switch {
			case was.State == is.State:
			case was.State == running && is.State == ready:
				add(JobReady, m, is)
			case is.State == paused:
				add(JobPaused, m, is)
			case was.State == paused && is.State == running:
				add(JobResumed, m, is)
			}
		default:
			if was != nil {
				add(JobCollected, m, was)
			}
			if is != nil {
				add(JobStarted, m, is)
			}
		}
		if old.Online && !m.Online {
			add(ModuleOffline, m, nil)
		}
	}
	return events
}

// ID reads a JSON number or string as text, without ever making it a number.
type ID string

func (i *ID) UnmarshalJSON(raw []byte) error {
	switch {
	case len(raw) > 0 && raw[0] == '"':
		return json.Unmarshal(raw, (*string)(i))
	case len(raw) > 0 && (raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9'):
		*i = ID(raw)
	case string(raw) != "null":
		return errors.New("an id is not a number or a string")
	}
	return nil
}

var errShape = errors.New("the game's reply does not list the industry modules")

// ParseIndustry reads the reply of list_industry.
func ParseIndustry(raw json.RawMessage) ([]Module, error) {
	var reply struct {
		Modules []struct {
			ID     ID     `json:"module_id"`
			Name   string `json:"name"`
			Online bool   `json:"online"`
			Job    *struct {
				ID       ID      `json:"job_id"`
				RecipeID ID      `json:"recipe_id"`
				Recipe   string  `json:"recipe"`
				State    string  `json:"state"`
				Runs     float64 `json:"runs"`
				RunsDone float64 `json:"runs_done"`
			} `json:"job"`
		} `json:"modules"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Modules == nil {
		return nil, errShape
	}
	modules := make([]Module, 0, len(reply.Modules))
	for _, m := range reply.Modules {
		if m.ID == "" {
			return nil, errShape
		}
		module := Module{ID: string(m.ID), Name: m.Name, Online: m.Online}
		if j := m.Job; j != nil {
			module.Job = &Job{ID: string(j.ID), RecipeID: string(j.RecipeID), Recipe: j.Recipe, State: j.State, Runs: int(j.Runs), RunsDone: int(j.RunsDone)}
		}
		modules = append(modules, module)
	}
	return modules, nil
}
