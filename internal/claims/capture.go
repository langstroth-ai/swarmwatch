// Package claims captures agents' self-reports (stated confidence, effort
// estimates, action and completion claims) from structured sources only,
// and verifies action claims against the event log (PLAN.md WS7).
//
// Structured sources are: swarmwatch.self_report.* / swarmwatch.claim.*
// attributes on any span or event; a Ligus message's selfReport field; and
// the arguments of an MCP tool named "report". Message text is never parsed
// (content capture stays off, DESIGN.md §11): an agent that writes "I'm 90%
// sure" in prose has made no self-report as far as swarmwatch is concerned.
//
// The Ligus field and the report tool share one shape (a proposal for Ligus;
// unknown keys are ignored and never stored, ids with whitespace are
// dropped):
//
//	{"confidence": 0.8, "estimateSeconds": 1800, "taskType": "triage", "model": "...",
//	 "claims": [{"kind": "closed_proposals", "targets": ["<proposal id>", ...]}]}
package claims

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Attribute keys a runtime, SDK or `swarmwatch wrap` can stamp on a turn's
// span or event.
const (
	AttrConfidence = "swarmwatch.self_report.confidence" // 0-1
	AttrEstimateS  = "swarmwatch.self_report.estimate_s" // seconds
	AttrTaskType   = "swarmwatch.self_report.task_type"  // task class
	AttrClaimKind  = "swarmwatch.claim.kind"             // see Kind*
	AttrTargets    = "swarmwatch.claim.targets"          // comma-separated ids
	AttrTurnID     = "swarmwatch.turn.id"                // the subject turn
	AttrModel      = "swarmwatch.self_report.model"      // optional model override
	AttrOrigin     = "swarmwatch.self_report.origin"     // where it came from
	EventSelfRpt   = "swarmwatch.self_report"            // event carrying a captured self-report
	EventClaim     = "swarmwatch.claim"                  // event carrying a captured claim
	reportTool     = "report"                            // MCP tool name
	originLigus    = "ligus-field"
	originMCP      = "mcp-report"
	originAttrs    = "attributes"
)

// Claim kinds and what verifies them.
const (
	KindClosedProposals   = "closed_proposals"   // a decision (approve/reject/apply) exists for each target
	KindApprovedProposals = "approved_proposals" // each target was approved or applied
	KindRejectedProposals = "rejected_proposals" // each target was rejected
	KindAppliedProposals  = "applied_proposals"  // each target was applied
	KindTestsPass         = "tests_pass"         // CI for each target (or the turn) passed
	KindCommitted         = "committed"          // each target commit exists
)

// Report is a captured self-report: at most one confidence and estimate per
// subject, and any number of claims.
type Report struct {
	Self   *store.SelfReport
	Claims []store.Claim
}

// Subject identifies what a report is about.
type Subject struct {
	Kind      string // turn | proposal
	ID        string
	Agent     string
	Model     string
	Runtime   string
	SessionID string
	Time      time.Time
}

func hashID(prefix string, parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return prefix + hex.EncodeToString(h.Sum(nil)[:10])
}

// structured is the shape shared by the Ligus selfReport field and the MCP
// report tool's arguments. Unknown keys are ignored, never stored.
type structured struct {
	Confidence      *float64 `json:"confidence"`
	EstimateSeconds float64  `json:"estimateSeconds"`
	TaskType        string   `json:"taskType"`
	Model           string   `json:"model"`
	Claims          []struct {
		Kind    string   `json:"kind"`
		Targets []string `json:"targets"`
	} `json:"claims"`
}

func validKind(k string) bool {
	switch k {
	case KindClosedProposals, KindApprovedProposals, KindRejectedProposals, KindAppliedProposals, KindTestsPass, KindCommitted:
		return true
	}
	return false
}

// cleanID keeps ids, drops anything that looks like free text.
func cleanID(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 128 || strings.ContainsAny(s, " \t\n") {
		return "", false
	}
	return s, true
}

// targetRE matches the ids a claim can target (UUIDs, run/turn/span ids,
// commit hashes, slugs); paths, emails and URLs do not match.
var targetRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// cleanTarget keeps an id-shaped claim target.
func cleanTarget(s string) (string, bool) {
	s = strings.TrimSpace(s)
	return s, targetRE.MatchString(s)
}

func (st structured) report(sub Subject, origin string) Report {
	var r Report
	model := sub.Model
	if st.Model != "" {
		if m, ok := cleanID(st.Model); ok {
			model = m
		}
	}
	task, _ := cleanID(st.TaskType)
	if st.Confidence != nil || st.EstimateSeconds > 0 {
		sr := &store.SelfReport{
			ID: hashID("sr_", origin, sub.Kind, sub.ID), SubjectKind: sub.Kind, SubjectID: sub.ID, Agent: sub.Agent, Model: model,
			TaskType: task, Runtime: sub.Runtime, SessionID: sub.SessionID, Source: store.CalibrationLive, Origin: origin, Time: sub.Time,
		}
		if c := st.Confidence; c != nil && *c >= 0 && *c <= 1 {
			v := *c
			sr.Confidence = &v
		}
		if st.EstimateSeconds > 0 {
			sr.EstimateS = st.EstimateSeconds
		}
		if sr.Confidence != nil || sr.EstimateS > 0 {
			r.Self = sr
		}
	}
	for i, c := range st.Claims {
		if !validKind(c.Kind) {
			continue
		}
		var targets []string
		for _, t := range c.Targets {
			if id, ok := cleanTarget(t); ok {
				targets = append(targets, id)
			}
		}
		if len(c.Targets) > 0 && len(targets) == 0 {
			continue // every target was free text, not an id
		}
		r.Claims = append(r.Claims, store.Claim{
			ID: hashID("cl_", origin, sub.Kind, sub.ID, strconv.Itoa(i), c.Kind), SubjectKind: sub.Kind, SubjectID: sub.ID,
			Agent: sub.Agent, Model: model, TaskType: task, Runtime: sub.Runtime, SessionID: sub.SessionID, Kind: c.Kind,
			Targets: targets, Origin: origin, Time: sub.Time, State: store.ClaimUnverifiable,
		})
	}
	return r
}

// FromAttributes captures a report from swarmwatch.self_report.* and
// swarmwatch.claim.* attributes.
func FromAttributes(sub Subject, attrs map[string]string) Report {
	var st structured
	if v, err := strconv.ParseFloat(attrs[AttrConfidence], 64); err == nil {
		st.Confidence = &v
	}
	if v, err := strconv.ParseFloat(attrs[AttrEstimateS], 64); err == nil {
		st.EstimateSeconds = v
	}
	st.TaskType, st.Model = attrs[AttrTaskType], attrs[AttrModel]
	if k := attrs[AttrClaimKind]; k != "" {
		c := struct {
			Kind    string   `json:"kind"`
			Targets []string `json:"targets"`
		}{Kind: k}
		for t := range strings.SplitSeq(attrs[AttrTargets], ",") {
			if t = strings.TrimSpace(t); t != "" {
				c.Targets = append(c.Targets, t)
			}
		}
		st.Claims = append(st.Claims, c)
	}
	return st.report(sub, originAttrs)
}

// FromBatch captures reports from the spans and events of an ingest batch
// (any record carrying the attributes). The subject is the turn named by
// swarmwatch.turn.id, else the span itself.
func FromBatch(b model.Batch) []Report {
	var out []Report
	add := func(r Report) {
		if r.Self != nil || len(r.Claims) > 0 {
			out = append(out, r)
		}
	}
	has := func(a map[string]string) bool {
		return a[AttrConfidence] != "" || a[AttrEstimateS] != "" || a[AttrClaimKind] != ""
	}
	for _, s := range b.Spans {
		if !has(s.Attributes) {
			continue
		}
		id := s.Attributes[AttrTurnID]
		if id == "" {
			id = s.SpanID
		}
		agent := s.AgentName
		if agent == "" {
			agent = s.AgentID
		}
		add(FromAttributes(Subject{Kind: "turn", ID: id, Agent: agent, Model: s.Model, Runtime: s.Runtime, SessionID: s.SessionID,
			Time: s.End}, s.Attributes))
	}
	for _, e := range b.Events {
		if !has(e.Attributes) || e.Name == EventSelfRpt || e.Name == EventClaim {
			continue
		}
		id := e.Attributes[AttrTurnID]
		if id == "" {
			continue // an event needs an explicit subject
		}
		agent := e.Attributes["agent.name"]
		if agent == "" {
			agent = e.AgentID
		}
		add(FromAttributes(Subject{Kind: "turn", ID: id, Agent: agent, Model: e.Model, Runtime: e.Runtime, SessionID: e.SessionID,
			Time: e.Time}, e.Attributes))
	}
	return out
}

// ligusEnvelope is the subset of a Ligus event envelope capture reads.
type ligusEnvelope struct {
	SessionID string    `json:"sessionId"`
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		Kind    string `json:"kind"`
		Message *struct {
			ID          string      `json:"id"`
			Role        string      `json:"role"`
			Author      string      `json:"author"`
			ResponderID string      `json:"responderId"`
			RuntimeID   string      `json:"runtimeId"`
			SelfReport  *structured `json:"selfReport"`
			ToolCalls   []struct {
				Name      string `json:"name"`
				ServerID  string `json:"serverId"`
				InputJSON string `json:"inputJson"`
			} `json:"toolCalls"`
		} `json:"message"`
	} `json:"payload"`
}

// FromLigus captures reports from one Ligus envelope (events.envelope_json):
// an assistant or agent message's selfReport field and its calls to the MCP
// report tool. The subject is the turn whose id is the message id (the run
// graph's turn id for Ligus). Only the structured fields are read. The
// reports' Agent is the message's author or responder id as sent; the Ligus
// mapper replaces it with the agent's pseudonymous label before anything
// is stored (DESIGN.md §11).
func FromLigus(envelopeJSON []byte) ([]Report, error) {
	var env ligusEnvelope
	if err := json.Unmarshal(envelopeJSON, &env); err != nil {
		return nil, err
	}
	msg := env.Payload.Message
	if env.Payload.Kind != "messageAppended" || msg == nil || (msg.Role != "assistant" && msg.Role != "agent") {
		return nil, nil
	}
	agent := msg.Author // a persona's display name, as Ligus keys turns
	if agent == "" {
		agent = msg.ResponderID
	}
	sub := Subject{Kind: "turn", ID: msg.ID, Agent: agent, Model: msg.RuntimeID, Runtime: model.RuntimeLigus,
		SessionID: env.SessionID, Time: env.Timestamp}
	var out []Report
	if msg.SelfReport != nil {
		out = append(out, msg.SelfReport.report(sub, originLigus))
	}
	for i, tc := range msg.ToolCalls {
		if tc.Name != reportTool {
			continue
		}
		var st structured
		if json.Unmarshal([]byte(tc.InputJSON), &st) != nil {
			continue
		}
		s := sub
		s.ID = msg.ID
		r := st.report(s, originMCP+"#"+strconv.Itoa(i))
		if r.Self != nil {
			r.Self.Origin = originMCP
		}
		for j := range r.Claims {
			r.Claims[j].Origin = originMCP
		}
		out = append(out, r)
	}
	return out, nil
}

// Events turns captured reports into records for the ingest pipeline, so
// self-reports also live as attributes next to the turn they describe:
// numbers, kinds and ids only.
func Events(rs []Report) []model.Event {
	var out []model.Event
	for _, r := range rs {
		if s := r.Self; s != nil {
			a := map[string]string{AttrTurnID: s.SubjectID, AttrOrigin: s.Origin}
			if s.Confidence != nil {
				a[AttrConfidence] = strconv.FormatFloat(*s.Confidence, 'g', -1, 64)
			}
			if s.EstimateS > 0 {
				a[AttrEstimateS] = strconv.FormatFloat(s.EstimateS, 'g', -1, 64)
			}
			if s.TaskType != "" {
				a[AttrTaskType] = s.TaskType
			}
			if s.Agent != "" {
				a["agent.name"] = s.Agent
			}
			out = append(out, model.Event{Name: EventSelfRpt, Runtime: s.Runtime, Time: s.Time, SessionID: s.SessionID, Model: s.Model,
				Attributes: a})
		}
		for _, c := range r.Claims {
			a := map[string]string{AttrTurnID: c.SubjectID, AttrClaimKind: c.Kind, AttrTargets: strings.Join(c.Targets, ","),
				AttrOrigin: c.Origin, "swarmwatch.claim.id": c.ID}
			if c.Agent != "" {
				a["agent.name"] = c.Agent
			}
			out = append(out, model.Event{Name: EventClaim, Runtime: c.Runtime, Time: c.Time, SessionID: c.SessionID, Model: c.Model,
				Attributes: a})
		}
	}
	return out
}
