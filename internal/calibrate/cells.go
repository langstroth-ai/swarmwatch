package calibrate

import (
	"sort"
)

// Cell levels, most specific first. A cell with fewer than the minimum
// outcomes reports insufficient data and falls back one level.
const (
	LevelAgentModelTask = "agent_model_task"
	LevelAgentModel     = "agent_model"
	LevelAgent          = "agent"
)

// DefaultMinN is the maintainer-confirmed minimum number of outcomes per cell.
const DefaultMinN = 30

// Cell is one agent × model × task-type calibration.
type Cell struct {
	Agent    string `json:"agent"`
	Model    string `json:"model"`
	TaskType string `json:"task_type"`
	N        int    `json:"n"`
	// Insufficient is true when N is below the minimum; Score is then nil
	// and Fallback, when set, is the nearest coarser cell with enough data.
	Insufficient bool      `json:"insufficient"`
	Score        *Result   `json:"score,omitempty"`
	Fallback     *Fallback `json:"fallback,omitempty"`
}

// Fallback is a coarser cell used when a cell has too little data.
type Fallback struct {
	Level string `json:"level"` // agent_model | agent
	N     int    `json:"n"`
	Score Result `json:"score"`
}

// TaskTypeOf is the task type used when a source gives none: the agent name,
// until a task classifier exists (PLAN.md WS7).
func TaskTypeOf(taskType, agent string) string {
	if taskType != "" {
		return taskType
	}
	return agent
}

// Cells scores every agent × model × task-type cell present in ps. ps must
// be a single source (live or offline): callers split them first.
func Cells(ps []Prediction, minN int, opt Options) []Cell {
	if minN <= 0 {
		minN = DefaultMinN
	}
	type key struct{ a, m, t string }
	byCell := map[key][]Prediction{}
	byAM := map[[2]string][]Prediction{}
	byA := map[string][]Prediction{}
	for _, p := range ps {
		p.TaskType = TaskTypeOf(p.TaskType, p.Agent)
		k := key{p.Agent, p.Model, p.TaskType}
		byCell[k] = append(byCell[k], p)
		byAM[[2]string{p.Agent, p.Model}] = append(byAM[[2]string{p.Agent, p.Model}], p)
		byA[p.Agent] = append(byA[p.Agent], p)
	}
	keys := make([]key, 0, len(byCell))
	for k := range byCell {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].a != keys[j].a {
			return keys[i].a < keys[j].a
		}
		if keys[i].m != keys[j].m {
			return keys[i].m < keys[j].m
		}
		return keys[i].t < keys[j].t
	})
	var out []Cell
	for _, k := range keys {
		cps := byCell[k]
		c := Cell{Agent: k.a, Model: k.m, TaskType: k.t, N: len(cps)}
		if len(cps) >= minN {
			s := Score(cps, opt)
			c.Score = &s
		} else {
			c.Insufficient = true
			if am := byAM[[2]string{k.a, k.m}]; len(am) >= minN {
				c.Fallback = &Fallback{Level: LevelAgentModel, N: len(am), Score: Score(am, opt)}
			} else if a := byA[k.a]; len(a) >= minN {
				c.Fallback = &Fallback{Level: LevelAgent, N: len(a), Score: Score(a, opt)}
			}
		}
		out = append(out, c)
	}
	return out
}

// SplitSources separates live and offline predictions.
func SplitSources(ps []Prediction) map[string][]Prediction {
	out := map[string][]Prediction{}
	for _, p := range ps {
		src := p.Source
		if src == "" {
			src = SourceLive
		}
		out[src] = append(out[src], p)
	}
	return out
}
