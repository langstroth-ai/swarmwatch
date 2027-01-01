package metrics

import dto "github.com/prometheus/client_model/go"

// ColonyCatalog is the colony views' metric families
// (docs/brand/bee-inspired-design.md; computed by internal/colony and fed
// through Config.Extra). They join Catalog at init.
var ColonyCatalog = []Desc{
	// §3 tremble: hand-off wait per station (agent, stage or gate).
	{"swarmwatch_handoff_wait_p50_seconds", "Median hand-off wait at a station (output ready to claimed; queued hand-offs count their wait so far), over the tremble window.", dto.MetricType_GAUGE, []string{"station", "kind"}},
	{"swarmwatch_handoff_wait_p90_seconds", "90th-percentile hand-off wait at a station over the tremble window.", dto.MetricType_GAUGE, []string{"station", "kind"}},
	{"swarmwatch_handoff_queued", "Hand-offs waiting at a station now.", dto.MetricType_GAUGE, []string{"station", "kind"}},
	{"swarmwatch_handoff_peak_queue", "Most hand-offs waiting at a station at once during the tremble window.", dto.MetricType_GAUGE, []string{"station", "kind"}},
	{"swarmwatch_tremble_ratio", "Tremble indicator: share of a station's hand-offs that waited over the threshold.", dto.MetricType_GAUGE, []string{"station", "kind"}},
	{"swarmwatch_handoff_produced", "Hand-offs fed into a station within the production window (the upstream side of a bottleneck).", dto.MetricType_GAUGE, []string{"station", "kind"}},
	// §2 dance floor: published scores from measured outcomes, and the hand-off matrix.
	{"swarmwatch_agent_dance_score", "Dance score per agent and task class: recency-weighted Laplace success rate of measured outcomes (0.5 = no evidence). Routers read it; swarmwatch never routes.", dto.MetricType_GAUGE, []string{"agent", "task_class"}},
	{"swarmwatch_agent_dance_outcomes", "Measured outcomes behind a dance score, in the dance window.", dto.MetricType_GAUGE, []string{"agent", "task_class"}},
	{"swarmwatch_agent_acceptance_ratio", "Approved-or-applied share of an agent's decided proposals, in the dance window.", dto.MetricType_GAUGE, []string{"agent", "task_class"}},
	{"swarmwatch_agent_cost_per_success_usd", "Ledger cost of an agent's measured work per success, in the dance window.", dto.MetricType_GAUGE, []string{"agent", "task_class"}},
	{"swarmwatch_handoff_matrix_count", "Hand-offs from one agent (or stage) to another, in the dance window.", dto.MetricType_GAUGE, []string{"from", "to"}},
	{"swarmwatch_handoff_matrix_downstream_success_ratio", "Share of hand-offs whose receiving turn succeeded.", dto.MetricType_GAUGE, []string{"from", "to"}},
	{"swarmwatch_handoff_matrix_added_cost_usd", "Cost of the receiving turns of hand-offs (what the hand-off added).", dto.MetricType_GAUGE, []string{"from", "to"}},
	// §6 role mix.
	{"swarmwatch_agent_role_share", "Share of an agent's activity (turns, votes) in a role over the role-mix window.", dto.MetricType_GAUGE, []string{"agent", "role"}},
	{"swarmwatch_colony_proposals_created", "Proposals opened in the role-mix window.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_colony_review_activities", "Review activities (votes by anyone, reviewer turns) in the role-mix window.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_colony_top_agent_share", "Share of all agent activity done by the busiest agent in the role-mix window.", dto.MetricType_GAUGE, nil},
	// §8 inferred stigmergic edges.
	{"swarmwatch_stigmergy_edges", "Inferred stigmergic edges (one agent changed files another had just changed, no explicit hand-off) in the stigmergy window.", dto.MetricType_GAUGE, []string{"from", "to"}},
	// §9 queenright and dilution.
	{"swarmwatch_coordinator_queenright", "1 while a scope's coordinator lease is fresh (evidence heartbeat) or it had recent activity (evidence activity); 0 otherwise.", dto.MetricType_GAUGE, []string{"scope", "scope_id", "evidence"}},
	{"swarmwatch_coordinator_heartbeat_age_seconds", "Time since a scope's last coordinator heartbeat (or, without heartbeats, its last activity).", dto.MetricType_GAUGE, []string{"scope", "scope_id"}},
	{"swarmwatch_coordinator_lease_seconds", "The coordinator lease the last heartbeat declared.", dto.MetricType_GAUGE, []string{"scope", "scope_id"}},
	{"swarmwatch_coordinator_broadcast_reach_ratio", "Dilution metric: share of known members that received the coordinator's last broadcast within its lease.", dto.MetricType_GAUGE, []string{"scope", "scope_id"}},
	{"swarmwatch_coordinator_holders", "Distinct lease holders heartbeating within the last lease (more than 1 = split brain).", dto.MetricType_GAUGE, []string{"scope", "scope_id"}},
	// §10 smoker mode.
	{"swarmwatch_smoker_windows_active", "Maintenance (smoker) windows muting alert notifications now.", dto.MetricType_GAUGE, nil},
	// §11 guard view.
	{"swarmwatch_guard_decisions", "Boundary decisions (accepts and rejects) by gate and source in the guard window.", dto.MetricType_GAUGE, []string{"gate", "source"}},
	{"swarmwatch_guard_rejects", "Boundary rejects by gate, source and subject (all, nestmate, stranger) in the guard window.", dto.MetricType_GAUGE, []string{"gate", "source", "subject"}},
	{"swarmwatch_guard_false_reject_ratio", "Share of nestmates (real members, devices, approved tools) refused at a gate in the guard window.", dto.MetricType_GAUGE, []string{"gate", "source"}},
	{"swarmwatch_drift_findings", "Drift findings in the drift window: agents in a workspace or repo new to them, hosts serving a workspace they are not registered in.", dto.MetricType_GAUGE, []string{"kind"}},
	// §13 homeostasis bands.
	{"swarmwatch_band_time_in_band_ratio", "Share of the homeostasis window a signal spent inside its band.", dto.MetricType_GAUGE, []string{"band", "series"}},
	{"swarmwatch_band_excursion_seconds", "How long a signal has been continuously out of its band (0 = in band).", dto.MetricType_GAUGE, []string{"band", "series"}},
	// §15 efficiency by binding constraint.
	{"swarmwatch_efficiency_usd_per_accepted", "Ledger spend per accepted proposal by billing model (and experiment arm) over the efficiency window.", dto.MetricType_GAUGE, []string{"billing_model", "arm"}},
	{"swarmwatch_efficiency_kwh_per_accepted", "Local compute energy per accepted proposal (idle energy excluded) over the efficiency window.", dto.MetricType_GAUGE, []string{"arm"}},
	{"swarmwatch_efficiency_window_pct_per_accepted", "Plan-window percentage consumed per accepted proposal on subscriptions over the efficiency window.", dto.MetricType_GAUGE, []string{"window"}},
	{"swarmwatch_compute_idle_share", "Share of local compute energy that was idle (not attributed to work) over the efficiency window.", dto.MetricType_GAUGE, nil},
	// §15 winter stores.
	{"swarmwatch_stores_hours_left", "Hours until a plan window or the monthly budget runs out at the current burn (-1 = not at this burn).", dto.MetricType_GAUGE, []string{"kind", "name"}},
	{"swarmwatch_stores_runs_out_before_reset", "1 when a plan window or the monthly budget is forecast to run out before it refills.", dto.MetricType_GAUGE, []string{"kind", "name"}},
	// §18 nuc mode.
	{"swarmwatch_occupancy", "Occupancy signals for growing past the single local binary (hosts, humans, turns_per_hour, sessions) over the nuc window.", dto.MetricType_GAUGE, []string{"signal"}},
	// §1 decision telemetry (proposal sets).
	{"swarmwatch_decision_sets", "Proposal sets opened in the decisions window, by state (decided, open).", dto.MetricType_GAUGE, []string{"state"}},
	{"swarmwatch_decision_time_to_quorum_seconds", "Median time from a proposal set opening to an alternative reaching the agent quorum.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_decision_time_to_decision_seconds", "Median time from a proposal set opening to its decision.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_decision_rate", "Decision quality rates over decided sets: herding (first-proposed won), agreement (human chose the agents' front-runner), revert (winner later reverted).", dto.MetricType_GAUGE, []string{"rate"}},
	// §4 peril stop signals.
	{"swarmwatch_route_peril", "1 while a firing alert puts a route (endpoint, provider, plan) in peril; dance scores of agents on it are held at the peril floor.", dto.MetricType_GAUGE, []string{"route_kind", "route"}},
	// §10 alarm fan-out cap.
	{"swarmwatch_alert_incidents", "Incidents: groups of two or more active alerts sharing a host or endpoint.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_alert_incident_members", "Active alerts grouped under another alert's incident (their notifications are held while the root fires).", dto.MetricType_GAUGE, nil},
	// §12 hygiene panel.
	{"swarmwatch_hygiene_events", "Hygiene counts per workspace over the hygiene window: redactions, injection detections, blocked egress, secrets in diffs, stale worktrees, stale proposals, abandoned turns.", dto.MetricType_GAUGE, []string{"workspace", "kind"}},
	// §15 marginal value per run.
	{"swarmwatch_colony_output_per_usd", "Colony average useful output (accepted proposals, succeeded stages, reported progress units) per USD of consumption, by task class.", dto.MetricType_GAUGE, []string{"task_class"}},
	{"swarmwatch_runs_past_patch", "Open runs whose recent output per USD fell below their task class's colony average.", dto.MetricType_GAUGE, nil},
	// §17 slack gauge.
	{"swarmwatch_slack_headroom_ratio", "Headroom (bee space): free slot share per endpoint, idle energy share per host, projected unused share of a plan window at reset.", dto.MetricType_GAUGE, []string{"kind", "name"}},
	{"swarmwatch_slack_status", "Headroom verdict: -1 tight (too little), 0 right, 1 loose (too much).", dto.MetricType_GAUGE, []string{"kind", "name"}},
	// §5 exploration report and E2 routing measurement.
	{"swarmwatch_route_explore_ratio", "Share of routed turns in a task class that went to an agent other than the incumbent, over the exploration window.", dto.MetricType_GAUGE, []string{"task_class"}},
	{"swarmwatch_route_shadow_agreement_ratio", "Shadow routing: share of decisions where the router's choice matched the agent that ran.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_route_local_ratio", "Share of routed (live) turns that ran on a local inference endpoint.", dto.MetricType_GAUGE, nil},
	// §7 hand-off efficiency (context parcels).
	{"swarmwatch_handoff_receiver_tokens_mean", "Mean tokens of the receiver's first turn after a hand-off, with or without a context parcel.", dto.MetricType_GAUGE, []string{"parcel"}},
	{"swarmwatch_handoff_receiver_tool_calls_mean", "Mean tool calls of the receiver's first turn after a hand-off, with or without a context parcel.", dto.MetricType_GAUGE, []string{"parcel"}},
	// §13 delayed damage.
	{"swarmwatch_band_damage_failure_ratio", "Failure rate of turns started out of a band divided by the rate of turns started in it (delayed damage).", dto.MetricType_GAUGE, []string{"band", "series"}},
	{"swarmwatch_band_damage_revise_ratio", "Revise-loop rate of proposals opened out of a band divided by the rate of those opened in it.", dto.MetricType_GAUGE, []string{"band", "series"}},
}
