package calibrate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

func signals(os []store.Outcome) []Signal {
	out := make([]Signal, 0, len(os))
	for _, o := range os {
		out = append(out, Signal{Kind: o.Kind, Success: o.Success, Time: o.Time})
	}
	return out
}

// Predictions pairs stored self-reports that state a confidence with their
// subject's resolved outcome (hard signals first). Reports without an
// outcome yet are skipped. The prediction's time is the report's.
func Predictions(rows []store.CalibrationRow) []Prediction {
	var out []Prediction
	for _, r := range rows {
		if r.Report.Confidence == nil {
			continue
		}
		ok, _, has := Resolve(signals(r.Outcomes))
		if !has {
			continue
		}
		out = append(out, Prediction{
			Agent: r.Report.Agent, Model: r.Report.Model, TaskType: TaskTypeOf(r.Report.TaskType, r.Report.Agent),
			Source: r.Report.Source, Confidence: *r.Report.Confidence, Success: ok, Time: r.Report.Time,
		})
	}
	return out
}

// Estimates pairs effort estimates with the actual duration an outcome
// recorded.
func Estimates(rows []store.CalibrationRow) []Estimate {
	var out []Estimate
	for _, r := range rows {
		if r.Report.EstimateS <= 0 {
			continue
		}
		for _, o := range r.Outcomes {
			if o.ActualS > 0 {
				out = append(out, Estimate{Agent: r.Report.Agent, Model: r.Report.Model, TaskType: r.Report.TaskType,
					EstimatedSeconds: r.Report.EstimateS, ActualSeconds: o.ActualS})
				break
			}
		}
	}
	return out
}

// JudgePairs collects subjects graded by both the LLM judge and a human.
func JudgePairs(rows []store.CalibrationRow) []JudgedPair {
	var out []JudgedPair
	for _, r := range rows {
		var judge, human *bool
		for _, o := range r.Outcomes {
			if o.Kind != SignalJudge {
				continue
			}
			v := o.Success
			if o.HumanGraded {
				human = &v
			} else {
				judge = &v
			}
		}
		if judge != nil && human != nil {
			out = append(out, JudgedPair{Judge: *judge, Human: *human})
		}
	}
	return out
}

// OfflineItem is one line of an offline benchmark import (JSON Lines): a
// fixed task graded by a judge-graded harness.
type OfflineItem struct {
	ItemID        string    `json:"item_id"`
	Agent         string    `json:"agent"`
	Model         string    `json:"model"`
	TaskType      string    `json:"task_type"`
	Confidence    *float64  `json:"confidence"`
	EstimateS     float64   `json:"estimate_seconds,omitempty"`
	ActualS       float64   `json:"actual_seconds,omitempty"`
	Success       bool      `json:"success"`
	JudgeModel    string    `json:"judge_model,omitempty"`
	PromptVersion string    `json:"judge_prompt_version,omitempty"`
	Time          time.Time `json:"time"`
}

// ReadOffline parses an offline import into self-reports and outcomes with
// source=offline, so they form their own series and never mix with live
// ones.
func ReadOffline(r io.Reader) ([]store.SelfReport, []store.Outcome, error) {
	var reps []store.SelfReport
	var outs []store.Outcome
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	line := 0
	for sc.Scan() {
		line++
		if len(sc.Bytes()) == 0 {
			continue
		}
		var it OfflineItem
		dec := json.NewDecoder(bytes.NewReader(sc.Bytes()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&it); err != nil {
			return nil, nil, fmt.Errorf("line %d: %w", line, err)
		}
		if it.ItemID == "" || it.Agent == "" {
			return nil, nil, fmt.Errorf("line %d: item_id and agent are required", line)
		}
		if it.Confidence != nil && (*it.Confidence < 0 || *it.Confidence > 1) {
			return nil, nil, fmt.Errorf("line %d: confidence outside [0,1]", line)
		}
		subj := it.Agent + "/" + it.Model + "/" + it.ItemID + "/" + strconv.FormatInt(it.Time.UnixNano(), 10)
		reps = append(reps, store.SelfReport{ID: "sro_" + subj, SubjectKind: "item", SubjectID: subj, Agent: it.Agent, Model: it.Model,
			TaskType: it.TaskType, Confidence: it.Confidence, EstimateS: it.EstimateS, Source: store.CalibrationOffline,
			Origin: "offline-import", Time: it.Time})
		outs = append(outs, store.Outcome{ID: "oo_" + subj, SubjectKind: "item", SubjectID: subj, Kind: SignalGraded,
			Success: it.Success, ActualS: it.ActualS, Source: store.CalibrationOffline, Time: it.Time, JudgeModel: it.JudgeModel,
			JudgePromptVersion: it.PromptVersion})
	}
	return reps, outs, sc.Err()
}
