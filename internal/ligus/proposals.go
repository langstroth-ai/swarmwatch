package ligus

import (
	"strconv"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Proposals: a `proposal` state fact carries the status Ligus's fold
// derived and the counts behind it (current up- and down-votes, change
// requests, comments, diff lines and files). Each observation is compared
// with the previous one: a new proposal is created, a count that grew is a
// vote or a change request, a status that left open is a decision.

var proposalKinds = set("fileDiff", "command", "decision")
var proposalStatuses = set(ProposalOpen, ProposalApproved, ProposalRejected, ProposalApplied)

func (m *Mapper) proposal(f Fact) {
	id, chat := uuidAttr(f, "ligus.proposal.id"), uuidAttr(f, "ligus.chat.id")
	status := f.str("ligus.proposal.status")
	if id == "" || chat == "" || !proposalStatuses[status] {
		return
	}
	obs := f.At()
	ws := m.ws(f)
	agent := m.agentOf(f)
	ps, seen := m.st.Proposals[id]
	if !seen {
		ps = &propState{}
		m.st.Proposals[id] = ps
	}
	prev := ps.Row
	row := store.LigusProposal{
		ID: id, WorkspaceID: ws, ChatID: chat, Kind: oneOf(f.str("ligus.proposal.kind"), proposalKinds, "other"),
		Status: status, Recount: status, ProducingAgentID: agent, RunID: RunIDFor(chat, agent),
		Required: int(f.int("ligus.proposal.required_approvals")), Approvals: int(f.int("ligus.proposal.approvals")),
		Rejections: int(f.int("ligus.proposal.rejections")), Revises: int(f.int("ligus.proposal.revisions_requested")),
		Comments: int(f.int("ligus.proposal.comments")), ParentID: uuidAttr(f, "ligus.proposal.parent_id"),
		SupersededBy: uuidAttr(f, "ligus.proposal.superseded_by"), Dismissed: f.flag("ligus.proposal.dismissed"),
		DiffAdded: int(f.int("ligus.diff.lines_added")), DiffRemoved: int(f.int("ligus.diff.lines_removed")),
		ChangedFiles: int(f.int("ligus.diff.files_changed")), CreatedAt: f.ms("ligus.proposal.created_at_ms"),
		DecidedAt: prev.DecidedAt, AppliedAt: prev.AppliedAt,
	}
	if row.CreatedAt.IsZero() {
		row.CreatedAt = prev.CreatedAt
	}
	if row.CreatedAt.IsZero() {
		row.CreatedAt = obs
	}
	if row.ParentID != "" {
		row.Revision = 1
		if par, ok := m.st.Proposals[row.ParentID]; ok {
			row.Revision = par.Row.Revision + 1
		}
	}
	switch {
	case status == ProposalOpen:
		row.DecidedAt = time.Time{} // reopened (a vote withdrawn)
	case row.DecidedAt.IsZero():
		row.DecidedAt = obs
	}
	if status == ProposalApplied && row.AppliedAt.IsZero() {
		row.AppliedAt = obs
	}
	if s := uuidAttr(f, "ligus.proposal_set.id"); s != "" {
		ps.SetID = s
	}
	ps.TaskClass = TaskClass(f.str("ligus.task.class"))

	base := m.proposalAttrs(ps, row)
	emit := func(name string, at time.Time, a map[string]string) {
		m.out(name, chat, row.ProducingAgentID, at, a)
	}
	if !seen {
		emit(EventProposalCreated, row.CreatedAt, copyAttrs(base))
	}
	// Each vote is reported once, when the count that holds it grows. The
	// voter's role and identity are not exported.
	for i := prev.Approvals; i < row.Approvals; i++ {
		a := copyAttrs(base)
		a["swarmwatch.proposal.vote"] = "true"
		emit(EventProposalVoted, obs, a)
	}
	for i := prev.Rejections; i < row.Rejections; i++ {
		a := copyAttrs(base)
		a["swarmwatch.proposal.vote"] = "false"
		emit(EventProposalVoted, obs, a)
	}
	for i := prev.Revises; i < row.Revises; i++ {
		emit(EventProposalRevise, obs, copyAttrs(base))
	}
	if !row.DecidedAt.IsZero() && !row.DecidedAt.Equal(prev.DecidedAt) {
		a := copyAttrs(base)
		a["swarmwatch.proposal.time_to_decision_ms"] = ms64(row.DecidedAt.Sub(row.CreatedAt))
		emit(EventProposalDecided, row.DecidedAt, a)
	}
	if !row.AppliedAt.IsZero() && prev.AppliedAt.IsZero() {
		emit(EventProposalApplied, row.AppliedAt, copyAttrs(base))
	}
	if r := f.flag("ligus.proposal.reverted"); r && !ps.Reverted {
		ps.Reverted = true
		emit(EventProposalRevert, obs, copyAttrs(base))
	}
	if st := f.flag("ligus.proposal.stale"); st != ps.Stale {
		ps.Stale = st
		if st {
			m.out(EventProposalStale, "", "", obs, map[string]string{AttrProposalID: id, AttrChatID: chat, AttrWorkspace: ws})
		}
	}
	if !seen || row != prev {
		ps.Row = row
		m.upd.proposals[id] = row
	}
}

func (m *Mapper) proposalAttrs(ps *propState, p store.LigusProposal) map[string]string {
	a := map[string]string{
		AttrProposalID:                           p.ID,
		"swarmwatch.proposal.kind":               p.Kind,
		"swarmwatch.proposal.status":             p.Status,
		"swarmwatch.proposal.required_approvals": strconv.Itoa(p.Required),
		"swarmwatch.proposal.revise_count":       strconv.Itoa(p.Revises),
		AttrWorkspace:                            p.WorkspaceID,
	}
	if ps.SetID != "" {
		a[AttrSetID] = ps.SetID
	}
	if ps.TaskClass != "" {
		a[AttrTaskClass] = ps.TaskClass
	}
	return a
}
