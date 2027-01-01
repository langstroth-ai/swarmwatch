package ligus

import (
	"strconv"
	"strings"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Workflows: a `workflowRun` state fact is a run's status and times as
// Ligus folded them; each of its stages follows as a `workflowStage` fact
// (node id, kind, dependencies by node id, status, attempts, the turn or
// gate proposal behind it). Definition and stage names are content and
// are not exported: runs are labelled by definition id and stages by node
// id.

var runStatuses = set("running", "awaitingGate", "completed", "failed", "halted", "canceled")
var stageStatuses = set("pending", "running", "awaitingApproval", "succeeded", "failed", "rejected", "skipped")

func isStageTerminal(s string) bool {
	return s == "succeeded" || s == "failed" || s == "rejected" || s == "skipped"
}

func isRunTerminal(s string) bool {
	return s == "completed" || s == "failed" || s == "halted" || s == "canceled"
}

// workflowName labels a run by its definition id (the name is content).
func workflowName(defID string) string {
	if len(defID) >= 8 {
		return "workflow-" + defID[:8]
	}
	return "workflow"
}

func (m *Mapper) workflowRun(f Fact) {
	id, chat := uuidAttr(f, "ligus.workflow.run_id"), uuidAttr(f, "ligus.chat.id")
	status := f.str("ligus.workflow.status")
	if id == "" || chat == "" || !runStatuses[status] {
		return
	}
	obs := f.At()
	ws := m.ws(f)
	w, seen := m.st.Workflows[id]
	at := f.ms("ligus.workflow.updated_at_ms")
	if at.IsZero() {
		at = obs
	}
	if !seen {
		w = &wfState{Stages: map[string]*stageState{}}
		m.st.Workflows[id] = w
		def := uuidAttr(f, "ligus.workflow.definition_id")
		w.Row = store.LigusWorkflowRun{
			ID: id, WorkspaceID: ws, ChatID: chat, DefinitionID: def, Name: workflowName(def),
			RunID: RunIDFor(chat, workflowAgent(id)), StartedAt: f.ms("ligus.workflow.started_at_ms"),
		}
		if w.Row.StartedAt.IsZero() {
			w.Row.StartedAt = at
		}
	}
	prev := w.Row
	if !seen || prev.Status != status {
		t := at
		if !seen {
			t = w.Row.StartedAt
		}
		a := map[string]string{
			AttrWorkflowRunID: id, AttrWorkflowStatus: workflowStatus(status), "agent.name": w.Row.Name, AttrWorkspace: ws,
		}
		if f.has("ligus.workflow.lease_epoch") {
			a["ligus.workflow.lease_epoch"] = i64(f.int("ligus.workflow.lease_epoch"))
		}
		m.out(EventWorkflowStatus, chat, workflowAgent(id), t, a)
	}
	w.Row.Status, w.Row.UpdatedAt = status, at
	if isRunTerminal(status) && w.Row.EndedAt.IsZero() {
		w.Row.EndedAt = at
		m.workflowSpan(w)
	}
	if !seen || w.Row != prev {
		m.upd.wfs[id] = w.Row
	}
}

func (m *Mapper) workflowStage(f Fact) {
	run, node := uuidAttr(f, "ligus.workflow.run_id"), f.str("ligus.stage.id")
	status := f.str("ligus.stage.status")
	w, ok := m.st.Workflows[run]
	if !ok || !slugRE.MatchString(node) || !stageStatuses[status] {
		return // a stage follows its run's fact in the same export
	}
	chat := w.Row.ChatID
	at := w.Row.UpdatedAt
	if at.IsZero() {
		at = f.At()
	}
	s, seen := w.Stages[node]
	if !seen && len(w.Stages) >= maxStagesPerWorkflow {
		return // bounded: a run with this many stages is not a real workflow
	}
	if !seen {
		agent := ""
		kind := oneOf(f.str("ligus.stage.kind"), set("agent", "gate"), "agent")
		if kind == "agent" {
			agent = m.agentOf(f)
		}
		s = &stageState{Row: store.LigusStageRun{
			WorkflowRunID: run, NodeID: node, ChatID: chat, Name: node, Kind: kind, AgentID: agent, Status: "pending",
			RunID: RunIDFor(chat, stageAgent(run, node)),
		}}
		for _, d := range f.strs("ligus.stage.depends_on") {
			if slugRE.MatchString(d) {
				s.DependsOn = append(s.DependsOn, d)
			}
		}
		w.Stages[node] = s
		m.stageEdges(w, s)
	}
	prev := s.Row
	sr := &s.Row
	sr.Attempts = int(f.int("ligus.stage.attempts"))
	if msg := uuidAttr(f, "ligus.turn.id"); msg != "" {
		sr.MessageID = msg
		if t, ok := m.st.Turns[msg]; ok {
			sr.TurnRunID = t.Row.RunID
		}
	}
	if sr.TurnRunID == "" && sr.AgentID != "" {
		sr.TurnRunID = RunIDFor(chat, sr.AgentID)
	}
	if p := uuidAttr(f, "ligus.proposal.id"); p != "" && sr.ProposalID == "" {
		sr.ProposalID = p
		m.gateReason(w, node, p)
	}
	if !seen || status != prev.Status {
		sr.Status, sr.StatusSince = status, at
		if sr.StartedAt.IsZero() && status != "pending" {
			sr.StartedAt = at
		}
		a := stageAttrs(s, w.Row.WorkspaceID)
		a["agent.name"] = node
		m.batch.Events = append(m.batch.Events, model.Event{
			Name: EventStageStatus, Runtime: model.RuntimeLigus, Time: at, SessionID: chat,
			AgentID: stageAgent(run, node), ParentAgent: workflowAgent(run), Attributes: a,
		})
		if isStageTerminal(status) && sr.EndedAt.IsZero() {
			sr.EndedAt = at
			m.stageSpan(w, s)
		}
	}
	if !seen || *sr != prev {
		m.upd.stages[run+"|"+node] = *sr
	}
}

func stageOutcome(status string) (model.Outcome, bool) {
	switch status {
	case "succeeded", "completed":
		return model.OutcomeSuccess, false
	case "failed":
		return model.OutcomeError, true
	}
	return model.OutcomeUnknown, false
}

func (m *Mapper) workflowSpan(w *wfState) {
	r := w.Row
	out, isErr := stageOutcome(r.Status)
	m.batch.Spans = append(m.batch.Spans, model.Span{
		TraceID: wfTrace(r.ID), SpanID: spanOf("workflow|" + r.ID), Name: "invoke_workflow " + r.Name,
		Kind: model.KindInvokeWorkflow, Runtime: model.RuntimeLigus, SessionID: r.ChatID, AgentID: workflowAgent(r.ID),
		AgentName: r.Name, Start: r.StartedAt, End: r.EndedAt, StatusError: isErr, Outcome: out,
		Attributes: map[string]string{
			AttrWorkflowRunID: r.ID, AttrWorkflowStatus: workflowStatus(r.Status),
			"ligus.workflow.definition_id": r.DefinitionID, AttrWorkspace: r.WorkspaceID,
		},
	})
}

func (m *Mapper) stageSpan(w *wfState, s *stageState) {
	sr := s.Row
	out, isErr := stageOutcome(sr.Status)
	start := sr.StartedAt
	if start.IsZero() {
		start = sr.EndedAt
	}
	m.batch.Spans = append(m.batch.Spans, model.Span{
		TraceID: wfTrace(sr.WorkflowRunID), SpanID: spanOf("stage|" + sr.WorkflowRunID + "|" + sr.NodeID),
		ParentSpanID: spanOf("workflow|" + sr.WorkflowRunID), Name: "stage " + sr.Name, Kind: model.KindInvokeWorkflow,
		Runtime: model.RuntimeLigus, SessionID: w.Row.ChatID, AgentID: stageAgent(sr.WorkflowRunID, sr.NodeID),
		ParentAgent: workflowAgent(sr.WorkflowRunID), AgentName: sr.Name, Start: start, End: sr.EndedAt,
		StatusError: isErr, Outcome: out, Attributes: stageAttrs(s, w.Row.WorkspaceID),
	})
}

// stageAttrs are the run-graph attributes of a stage record.
func stageAttrs(s *stageState, workspace string) map[string]string {
	sr := s.Row
	a := map[string]string{
		AttrWorkflowRunID: sr.WorkflowRunID, AttrStageID: sr.NodeID, AttrStageKind: sr.Kind,
		AttrStageStatus: stageStatus(sr.Status), "swarmwatch.workflow.attempts": strconv.Itoa(sr.Attempts),
		AttrWorkspace: workspace,
	}
	if len(s.DependsOn) > 0 {
		a[AttrStageDependsOn] = strings.Join(s.DependsOn, ",")
	}
	if sr.ProposalID != "" {
		a[AttrProposalID] = sr.ProposalID
	}
	if sr.AgentID != "" {
		a["gen_ai.agent.id"] = sr.AgentID
	}
	return a
}

// stageEdges records a new stage's edges: workflow → stage for a root
// stage, else dependency → stage (a gate edge when the dependency is a
// gate). Ligus exports stages in definition order, so a dependency is
// normally known; an unknown one is taken as an agent stage.
func (m *Mapper) stageEdges(w *wfState, s *stageState) {
	chat, run := w.Row.ChatID, w.Row.ID
	to := RunIDFor(chat, stageAgent(run, s.Row.NodeID))
	if len(s.DependsOn) == 0 {
		m.edge(chat, model.Edge{From: RunIDFor(chat, workflowAgent(run)), To: to, Kind: model.EdgeStage,
			Evidence: model.EvidenceExplicit, Confidence: 1, Reason: "workflow root stage " + s.Row.NodeID})
		return
	}
	for _, d := range s.DependsOn {
		from := RunIDFor(chat, stageAgent(run, d))
		if dep, ok := w.Stages[d]; ok && dep.Row.Kind == "gate" {
			m.edge(chat, model.Edge{From: from, To: to, Kind: model.EdgeGate, Evidence: model.EvidenceExplicit,
				Confidence: 1, Reason: "gate " + d + " blocks " + s.Row.NodeID})
			continue
		}
		m.edge(chat, model.Edge{From: from, To: to, Kind: model.EdgeStage, Evidence: model.EvidenceExplicit, Confidence: 1,
			Reason: s.Row.NodeID + " dependsOn " + d})
	}
}

// gateReason names the proposal on a gate's edges once it is known.
func (m *Mapper) gateReason(w *wfState, gate, proposal string) {
	chat, run := w.Row.ChatID, w.Row.ID
	from := RunIDFor(chat, stageAgent(run, gate))
	for _, s := range w.Stages {
		for _, d := range s.DependsOn {
			if d == gate {
				m.edge(chat, model.Edge{From: from, To: RunIDFor(chat, stageAgent(run, s.Row.NodeID)), Kind: model.EdgeGate,
					Evidence: model.EvidenceExplicit, Confidence: 1,
					Reason: "gate " + gate + " blocks " + s.Row.NodeID + " (proposal " + proposal + ")"})
			}
		}
	}
}
