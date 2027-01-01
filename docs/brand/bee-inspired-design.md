# Bee-inspired design

Status: exploratory note, 2026-11-13. Covers both
projects: the multi-agent workspace (Ligus) and swarmwatch.
Companions: [../DESIGN.md](../DESIGN.md) for swarmwatch's model (run graph,
cost engine, inference health, alerting).

## 0. How to read this

Each concept follows the same shape:

1. **Biology.** Two to four sentences with sources. The biology comes first
   and has to be right on its own terms.
2. **Principle.** What the colony's solution teaches, stated without bees.
3. **Spec ideas.** Concrete features, tagged **[Ligus]** (the workspace that
   acts) or **[sw]** (swarmwatch, which observes).
4. **Grade.** Priority (**now** / **next** / **later**) and analogy strength:
   - **strong**: the mechanism transfers and changes the design;
   - **medium**: a useful prompt for a design we'd probably reach anyway;
   - **branding-only**: a nice name, no engineering content.

Confidence markers used in the biology:

- *[approx]*: the number is an order of magnitude or varies by study,
  population or season.
- *[contested]*: published researchers disagree.
- *[uncertain]*: I'm not confident of the detail; check before quoting.
- *[lore]*: beekeeping practice or rule of thumb, not a peer-reviewed result.

### The division of labour between the two products

swarmwatch's design has a hard non-goal: "We observe; we don't route" and
"We alert" rather than enforce (DESIGN.md §2). Many bee mechanisms are
*controls* (quorum, stop signals, guard thresholds). Those belong in **Ligus**.
swarmwatch's job is the beekeeper's job: read the colony's signals, notice
when it is drifting out of bounds, and tell the keeper. That split keeps the
analogy honest and matches the existing architecture. Where this note
proposes a swarmwatch feature that looks like control, it is a
recommendation or an alert, never an action in the request path.

### Where Ligus is today (anchors used below)

- Proposals (`crates/ligus-core/src/proposals.rs`): `required_approvals`
  qualifying up-votes from members at or above `approval_role_floor`; the
  author can't self-approve; **one qualifying rejection rejects outright**;
  revisions chain via `parent_id` / `superseded_by`; refinements are notes.
  Each proposal is judged alone. There is no notion of *competing
  alternatives*.
- Workflows: a DAG of agent stages and approval gates, cross-device, with
  crash recovery; agents author definitions as reviewable proposals.
- Dispatch: `turn_runs_here` decides which device answers a turn; there is a
  keyless fallback runtime.
- swarmwatch: run graph with `spawn` / `handoff` / `stage` / `gate` /
  `retry` edges, stall detection with reasons, one cost ledger across
  metered, subscription and compute billing, inference health per endpoint
  and GPU, and a rule-based alert engine.

### The big lesson in one paragraph

A honeybee colony is a decentralised system that decides, allocates labour,
controls flow between stages, defends a boundary and holds itself inside
narrow physical limits. It does this with no manager, and with three
recurring tricks:

- **Independent assessment.** No individual compares options. Each scout
  rates one site on its own and reports it.
- **Signals that decay.** Enthusiasm fades on its own schedule unless it is
  renewed by fresh evidence, so stale opinions can't lock the group.
- **Thresholds.** Individuals act when a local stimulus crosses a threshold.
  Thresholds vary between individuals, and that variation is what makes the
  colony's response smooth.

Most of the strong ideas below are one of those three tricks.

---

## 1. Nest-site selection: scouts, quorum, stop signals, piping

**Biology.** When a colony swarms, a cluster of roughly 10,000 bees hangs
from a branch while a few hundred scouts (about 3–5 % of the swarm *[approx]*)
search for cavities and advertise acceptable ones with waggle dances
(Seeley, *Honeybee Democracy*, 2010). The number of dance circuits a scout
performs scales with site quality, and declines by a roughly fixed amount on
each return visit ("dance attrition", on the order of 15 circuits per trip
*[approx]*), so support for a site persists only while new scouts keep being
recruited to it (Seeley 2003, *Behav Ecol Sociobiol* 53:417). The decision is
made not by counting dances on the cluster but by **quorum sensing at the
site**: when roughly 20–30 scouts are present at one cavity at the same time
*[approx]*, scouts there switch from recruiting to preparing for departure
(Seeley & Visscher 2003, 2004, *Behav Ecol Sociobiol* 54:511, 56:594).
Scouts committed to one site deliver **stop signals** (a head-butt with a
brief ~380 Hz vibration) to dancers for *rival* sites. This cross-inhibition
breaks deadlocks between equally good options (Seeley et al. 2012,
*Science* 335:108; Pais et al. 2013, *PLoS ONE*). After quorum, scouts produce
**worker piping**, which makes the cluster warm its flight muscles to about
35 °C. **Buzz-running** then triggers liftoff (Seeley & Tautz 2001,
*J Comp Physiol A*; Rittschof & Seeley 2008, *Anim Behav*). In field tests,
swarms chose the best of five artificial nest boxes in most trials, even
though no single bee visited all five (Seeley & Buhrman 2001, *Behav Ecol
Sociobiol* 49:416). Modelling shows the quorum threshold tunes a
speed–accuracy trade-off (Passino & Seeley 2006, *Behav Ecol Sociobiol*
59:427).

**Principles.**

- Explore with several independent evaluators, then commit with a quorum.
  Count support *at the option*, from evaluators who checked it, not opinion
  in the room.
- Make support decay unless it is renewed. This stops a single early loud
  voice from locking the group in.
- Use cross-inhibition rather than veto for choosing *between* options. Keep
  veto for safety.
- Separate "prepare to commit" from "commit", as two phases.
- Treat the quorum threshold as a tunable speed vs accuracy dial.

**Spec ideas.**

- **[Ligus] Competing proposals ("scout sets").** Today each proposal is
  judged alone. Add a `ProposalSet` (same question, N alternatives), created
  when a human asks "explore options for X" or when two agents propose for
  the same trigger. Each member agent, or a worker on another host, is a
  scout that evaluates *one* alternative independently and posts a scored
  assessment. Scouts must not see each others' scores until they've posted,
  to preserve independence.
- **[Ligus] Support that decays.** An agent's endorsement of an alternative
  carries weight that decays per evaluation round, unless the agent
  re-evaluates against new evidence (a new commit, test results, a human
  comment). Human votes don't decay; they are not scouts.
- **[Ligus] Quorum at the option.** An alternative reaches *agent quorum*
  when k independent agent assessments clear a quality bar. It then moves to
  "piping": it is marked as the front-runner, rivals are frozen (no new agent
  work on them), and the human gate is requested. This replaces "someone
  wins by up-votes".
- **[Ligus] Stop signals.** When an alternative reaches quorum, each scout
  backing a rival gets a stop signal: a system message asking it to
  re-evaluate or stand down. If two alternatives stay tied past a deadline,
  the stop signals still fire in both directions and the higher-value side
  wins; if the values are close, pick either. Pais et al. show this is the
  right behaviour when the options are equal and both good: don't stall.
- **[Ligus] Two-phase commit for workflows.** Piping = pre-flight (run tests
  in the worktree, check the base hasn't moved, confirm hosts are online).
  Buzz-run = apply. Failed pre-flight returns the set to scouting.
- **[Ligus] Quorum dial.** `required_approvals` already exists. Expose it as
  "fast ↔ careful" in the UI for proposal sets, with the agent-quorum k as
  the second knob.
- **[sw] Decision telemetry.** Model the proposal set as a run-graph node
  with `alternative` children, plus a `stop` edge. Show time to quorum,
  number of alternatives explored, how often the eventual winner was the
  first proposed (a herding indicator), and decisions later reverted
  (accuracy).

**Grade.** **now** for Ligus (proposal sets with independent scoring are the
headline experiment, §22 E1); **next** for sw decision telemetry. Analogy
**strong**: independent assessment, decay, quorum-at-option and
cross-inhibition each transfer as mechanisms.

**Caveat.** A swarm has hundreds of scouts; you have 2–6 agents. With small
numbers, a quorum is noisy and correlated, because agents on the same model
share biases. Model diversity among scouts (local model, Claude, Copilot)
is what buys the independence bees get from numbers. See §6 on genetic
diversity.

---

## 2. Waggle dance: advertising quality and location

**Biology.** A returning forager performs a figure-eight dance on the
vertical comb. The angle of the waggle run from vertical encodes the
direction of the food relative to the sun's azimuth, and the duration of the
waggle run encodes distance: roughly 1 s per ~1 km, calibrated differently
across populations *[approx]* (von Frisch, *The Dance Language and
Orientation of Bees*, 1967). The so-called round dance for nearby food is
now treated as a waggle dance with very short runs (Gardner, Seeley &
Calderone 2008, *J Exp Biol*). Bees tune both the number of waggle runs and
the rate at which they produce them to the profitability of the source
(Seeley, Mikheyev & Pagano 2000, *J Comp Physiol A* 186:813). Harmonic radar
confirmed that recruits fly toward the indicated location (Riley et al. 2005,
*Nature* 435:205). But many foragers rely on their own memory over dance
information, and the dance's value to the colony depends on how patchy the
landscape is: disrupting dance orientation hurt foraging in some habitats and
hardly at all in others (Dornhaus & Chittka 2004, *Behav Ecol Sociobiol*;
Grüter & Farina 2009, *Trends Ecol Evol*).

**Principles.**

- Advertise a result with what it is, where it is and how good it was, and
  let the vigour of the advertisement scale with *measured* payoff.
- Recruits sample the advertisement, they aren't commanded.
- Private experience can override public advertising.
- Advertising is worth most when good options are patchy and hard to find.

**Spec ideas.**

- **[Ligus] Hand-off cards.** When an agent hands work to another (a mention,
  a workflow stage), it emits a structured card: *what* (task), *where*
  (repo, worktree branch, files), and *how good* (tests passing, proposal
  approved, cost). Today a hand-off is a chat message; the card makes it
  machine-routable.
- **[Ligus] Waggle-weighted routing.** For a task class (say "refactor in
  Rust", "summarise PR", "write a test"), keep a per-agent dance score: a
  decayed moving average of *externally measured* outcomes. That means
  approval rate, revise loops, tests passing and cost per successful turn,
  never the agent's self-reported confidence *until that agent's
  confidence is calibrated* (see the amendment below). Route new tasks
  probabilistically in proportion to the score (sampling, not argmax), so
  weaker agents still get some traffic and can recover. This is how a
  router chooses between a local llama.cpp agent and a Claude Code
  subscription agent (§22 E2).
- **[Ligus] Private memory wins.** An agent's own history with a repo or
  file overrides the colony score for that repo. A user's explicit choice of
  agent always wins.
- **[sw] The dance floor.** swarmwatch already computes per-agent outcome
  rates and cost per successful turn (DESIGN.md §9, agent leaderboard).
  Publish them per task class as a **dance score** series
  (`swarmwatch_agent_dance_score{agent,task_class}`) that Ligus or any router
  can read. That respects the non-goal: swarmwatch publishes the dance and
  the router decides.
- **[sw] Hand-off edges with quality.** Annotate `handoff` edges with the
  upstream outcome and the downstream outcome, then show a hand-off
  matrix (agent A → agent B: count, downstream success rate, added cost).
  This answers "which hand-offs actually pay?".

**Grade.** **next** for routing (it needs a few weeks of outcome data
first); **now** for the sw dance-score series, since it's mostly a view on
data we already collect. Analogy **strong** for "vigour proportional to
measured payoff, sampled not commanded". It is **medium** for the spatial
encoding: our "location" is just a pointer, so the angle/distance part is
decoration.

**Caveat.** Bees' dances are honest because kin share fitness. An LLM's
"I'm confident" is not calibrated. The score must come from outcomes
swarmwatch or Ligus measures, never from the agent.

> **Amendment (maintainer decision, 2026-11-13): excluded *until calibrated*.**
> Self-reports are excluded from control signals until they are
> calibrated, not forever. swarmwatch's WS7 "Calibration & claims"
> ([PLAN.md](../PLAN.md#ws7--calibration--claims)) records stated
> confidence, completion claims and estimates as attributes, scores them
> against measured outcomes per agent × model × task type (Brier score,
> reliability curves, minimum sample sizes) and verifies action claims
> against the event log. Once a cell has enough data, a router may use the
> calibrated self-report (e.g. re-mapped through its reliability curve) as
> one input; an agent whose claims the log contradicts loses that
> privilege. Measured outcomes still come first.

---

## 3. Tremble dance and search delay: backpressure

**Biology.** A returning nectar forager must find a younger "receiver" bee
to unload to. The time she spends searching measures the colony's
processing capacity relative to its intake (Seeley & Tovey 1994,
*Anim Behav* 47:311). If she finds a receiver quickly, she tends to waggle
dance (recruit more foragers). If she searches a long time, she performs a
**tremble dance**, which recruits more bees into the receiver role and
suppresses waggle dancing (Seeley 1992, *Behav Ecol Sociobiol* 31:375;
Seeley, Kühnholz & Weidenmüller 1996, *Behav Ecol Sociobiol* 39:419). The
reported thresholds are roughly under 20 s to dance and over 50 s to
tremble *[approx]*. Tremble dancers often deliver stop signals to waggle
dancers (Kirchner 1993; Nieh 1993, *Behav Ecol Sociobiol* 33:51). A separate
"shaking" or vibration signal raises activity levels in less active workers,
a general "get ready to work" message *[uncertain about its precise
function]* (Schneider & Lewis 2004, *Apidologie* 35:117).

**Principles.**

- Measure backpressure as the *waiting time at the hand-off point*, not as
  utilisation of either stage.
- When downstream is the bottleneck, do two things at once: recruit
  downstream capacity *and* tell upstream to stop recruiting.
- Keep a separate low-cost "wake up" signal for idle reserve capacity.

**Spec ideas.**

- **[sw] Hand-off wait as a first-class metric.** For every `handoff`,
  `stage` and `gate` edge, record time from "output ready" to "downstream
  claimed". That's the receiver search delay. DESIGN.md already has
  `queue_ms` per turn; extend it to the edge. Plot a **tremble
  indicator** per stage: the share of hand-offs waiting above a threshold.
- **[sw] Bottleneck alert with direction.** Alert as "Review gate is the
  bottleneck: median wait 4 h, 7 proposals queued; the agents feeding it
  produced 12 more this hour". It names where to add capacity *and* where
  to slow down. Today's stall detection says "awaiting a gate"; this says
  whether the colony is out of receivers.
- **[Ligus] Tremble → recruit.** When proposals queue at a human gate,
  notify more eligible approvers (phone push to members at or above the role
  floor). When an agent stage queues on a busy host, offer the stage to an
  idle host or worker. These are opt-in policies.
- **[Ligus] Tremble → stop upstream.** While a gate is over its queue limit,
  agents feeding it get a system note: "the review queue is full; finish
  or refine existing proposals before opening new ones". This is the
  stop-signal half and cheap to build.
- **[Ligus/k8s] Shaking signal = scale from zero.** In the Kubernetes design,
  the signal that warms an idle worker pool (pull the model, start a
  sandbox) should be distinct from the signal that assigns work, so warm-up
  happens before demand arrives.

**Grade.** **now** (sw edge wait-time and the bottleneck alert; Ligus
"stop upstream" note). Analogy **strong**: "waiting time at the hand-off is
the capacity signal, and the response is two-sided" is a real design
insight that queueing theory also supports.

---

## 4. Peril stop signal: negative feedback on a route

**Biology.** Foragers attacked at a food source (in experiments, by
simulated predators or competitors) deliver stop signals to nestmates
dancing for *that* source, reducing recruitment to danger (Nieh 2010,
*Curr Biol* 20:310). Positive feedback (dances) and targeted negative
feedback (stop signals) together let the colony abandon a bad patch faster
than dance decay alone would.

**Principle.** A routing system needs a fast, targeted negative signal,
separate from slow decay of the positive one.

**Spec ideas.**

- **[Ligus] Route stop.** One severe failure on a route can pull that
  agent/model/host out of rotation for a cool-down, without waiting for its
  average to drift down. Examples: an API refusal storm, a provider 5xx
  burst, a local endpoint whose KV cache is pinned, a subscription window at
  100 %.
- **[sw] Peril events.** Emit a `route_peril` event when an alert fires on
  an endpoint, provider or plan window. The dance score (§2) drops to a floor
  for its duration. Routers that read the score get the stop signal for free.

**Grade.** **next**. Analogy **strong**: it's the circuit breaker, but the
bee version adds that the signal is *targeted at advertisers of that one
route*, which keeps the rest of routing undisturbed.

---

## 5. Scouts vs recruits: the exploration budget

**Biology.** Only a fraction of foragers are scouts, who search
independently; the rest are recruits who follow dances. The scout fraction
rises when forage is scarce and falls when good sources are known
(Seeley 1983, *Behav Ecol Sociobiol* 12:253; estimates range from roughly
5 % to over 30 % *[approx]*). With two feeders of different quality,
colonies shift foragers toward the richer one within hours, although no
individual compares the two (Seeley, Camazine & Sneyd 1991, *Behav Ecol
Sociobiol* 28:277).

**Principle.** Keep an explicit, adaptive exploration budget. Spend more on
exploration when known options are poor, less when they're good.

**Spec ideas.**

- **[Ligus] Exploration share in routing.** In waggle-weighted routing (§2),
  reserve ε of tasks for an agent outside the top choice. Raise ε when the
  best known agent's score is low or falling; lower it when the score is
  high and stable. This is a bandit with an adaptive ε, and the bee data
  give a sane prior range.
- **[sw] Exploration report.** "12 % of turns this week went to
  non-preferred agents; 2 of them beat the incumbent." It shows whether
  exploration pays.

**Grade.** **next**. Analogy **medium**: this is the bandit literature
under a bee name, but the bee version makes the useful point that the
budget should *respond to how good the known options are*.

---

## 6. Age polyethism and response thresholds: who does what

**Biology.** Workers move through tasks with age: cell cleaning, then brood
care (nursing), then food handling, comb building and guarding, then
foraging from about three weeks old *[approx]* (Seeley 1982, *Behav Ecol
Sociobiol* 11:287; Winston, *The Biology of the Honey Bee*, 1987). The
schedule is plastic. Remove the foragers and young bees forage early;
remove the nurses and some foragers revert to nursing. These shifts are
mediated by juvenile hormone, vitellogenin and contact with older bees, for
example the forager-produced ethyl oleate that delays maturation (Robinson
1992, *Annu Rev Entomol* 37:637; Huang & Robinson 1992, *PNAS* 89:11726;
Leoncini et al. 2004, *PNAS* 101:17559). **Response-threshold models**
explain the allocation: each individual performs a task when its stimulus
exceeds her personal threshold, and thresholds vary between individuals
(Bonabeau, Theraulaz & Deneubourg 1996, *Proc R Soc B* 263:1565; Beshers &
Fewell 2001, *Annu Rev Entomol* 46:413). Queens mate with many drones, so a
colony contains many patrilines with different thresholds. Genetically
diverse colonies hold brood temperature more stably (Jones et al. 2004,
*Science* 304:402) and are more productive and fit (Mattila & Seeley 2007,
*Science* 317:362).

**Principles.**

- Allocate work by threshold, not assignment: each worker takes a task when
  its local stimulus crosses its own threshold.
- Diversity of thresholds smooths the colony's response; identical workers
  all switch at once and oscillate.
- Roles can follow a default career but must be reversible under shortage.

**Spec ideas.**

- **[Ligus] Task boards with thresholds.** For open, unassigned work (failing
  tests, unreviewed proposals, stale docs), each agent has a threshold per
  task type, set by persona plus a small random offset. An agent picks up a
  task when its stimulus (age of item, number of items, severity) passes
  its threshold. This replaces "assign to primary agent".
- **[Ligus] Deliberate diversity.** Prefer rosters mixing runtimes and
  models, and give otherwise identical agents different thresholds. The
  Jones et al. result is the argument: diversity is a stability feature,
  not just redundancy.
- **[Ligus] Default career, reversible.** A new agent persona starts on low-
  risk duties (review comments, doc fixes, test writing), "graduates" to
  diff proposals after a track record (approval rate over N proposals), and
  is pulled back temporarily when the colony is short of reviewers. This
  also gives a principled on-ramp for a newly added local model.
- **[sw] Role mix view.** Per agent, the share of time spent in each role
  (proposer, reviewer, tool runner, workflow stage), over time. Alert on a
  colony with no reviewers, or one agent doing everything (a single point of
  failure).

**Grade.** **next** (threshold task board), **now** (sw role-mix view,
which is cheap given the run graph). Analogy **strong** for thresholds and
diversity: Mattila & Seeley and Jones et al. are directly about the
property we want. **Medium** for the age schedule itself; "promotion by
track record" is ordinary trust-building.

---

## 7. Trophallaxis: sharing state mouth to mouth

**Biology.** Bees pass liquid food mouth to mouth. Nectar distributes fast:
in a classic tracer experiment, sugar labelled with radioactive phosphorus
fed to six foragers had reached a large share of the colony's foragers
within a day (Nixon & Ribbands 1952, *Proc R Soc B* 140:43; the exact
fraction varies by colony size *[approx]*). Through trophallaxis receivers
also learn the scent of the forager's food, which shapes later foraging
choices (Farina, Grüter & Díaz 2005, *Proc R Soc B* 272:1923). The
receiver's unloading behaviour carries information *back* to the forager
about colony need (§3). The ant literature shows that trophallactic fluid
carries hormones and proteins (LeBoeuf et al. 2016, *eLife*; Camponotus
ants, not honeybees, so its relevance to *Apis* is *[uncertain]*).

**Principles.**

- State sharing should be peer-to-peer and incremental, and every exchange
  should carry context (the "scent") alongside the payload.
- The exchange itself is a feedback channel: how readily a peer accepts is
  information.

**Spec ideas.**

- **[Ligus] Context parcels.** When an agent hands off (§2 card), attach a
  compact, scent-like summary: key files, decisions made, what was ruled
  out. The receiving agent starts primed instead of rereading the chat.
  Measure it in sw as fewer tool calls and tokens in the receiver's first
  turn.
- **[Ligus] Sync acknowledgement as signal.** In E2EE device sync, how fast
  peers ack is already a health signal (a slow peer is "not accepting
  food"). Surface it per device.
- **[sw] Hand-off efficiency.** Compare the receiver's first-turn tokens
  and tools with and without a context parcel.

**Grade.** **next**. Analogy **medium**: "share state peer to peer" is the
existing E2EE event sync; the new bit is the context parcel on hand-off,
and the bee story doesn't really design that. Mostly a good name for sync.

---

## 8. Stigmergy and the comb: coordination through the workspace

**Biology.** Grassé (1959) coined *stigmergy* for termites: work in
progress stimulates and guides further work, so individuals coordinate
through the structure rather than through direct messages. In honeybees the
comb plays this role. The typical pattern (a central brood area, a band of
pollen, honey at the periphery) arises from local deposition and removal
rules, not from a plan (Camazine 1991, *Behav Ecol Sociobiol* 28:61;
Camazine et al., *Self-Organization in Biological Systems*, 2001). The comb
is also the communication medium: the dance floor, the substrate that
carries vibration signals, and a source of the nest odour used in nestmate
recognition (Seeley, *The Wisdom of the Ligus*, 1995; Tautz, *The Buzz about
Bees*, 2008). Wax is expensive, often quoted as several kilograms of honey
per kilogram of wax *[approx; published ratios vary widely]*. How cells
become hexagonal (passive wax flow when warm vs active shaping by bees) is
*[contested]* (Karihaloo et al. 2013, *J R Soc Interface*; Bauer &
Bienefeld 2013, *PNAS*).

**Principles.**

- The shared artefact (code, worktrees, proposals, the chat log) *is* the
  coordination medium. Make its state legible enough that agents can act on
  it without being told.
- Building structure is expensive; reuse it.
- Spatial layout of the shared medium can itself encode policy (brood in
  the middle, stores at the edge).

**Spec ideas.**

- **[Ligus] Workspace marks.** Let agents leave typed marks in the workspace
  rather than in chat: `TODO(agent)` claims, "under construction" locks on a
  file region, "needs review" markers. Other agents read them on their own
  schedule. This is stigmergy proper, and reduces mention spam between
  agents.
- **[Ligus] Comb layout of a repo.** Mark "brood" paths (core, sensitive,
  high review bar) and "stores" paths (docs, tests, generated files, low
  bar). The approval role floor and agent thresholds (§6) can then come
  from where the change lands. Today `approval_role_floor` is per proposal.
- **[Ligus] Reuse comb.** Per-chat worktrees are drawn comb: keep and reuse
  them (warm dependency caches, built artefacts) instead of building fresh.
- **[sw] Inferred stigmergic edges.** When agent B edits a file within T of
  agent A's change with no explicit hand-off, add an `inferred` edge of
  kind `stigmergy`, dashed in the UI. That captures coordination the run
  graph misses today.

**Grade.** **now** for the sw inferred edge (it fits the existing
`evidence=inferred` mechanism); **next** for workspace marks. Analogy
**strong**: it reframes Ligus from "agents chatting" to "agents building one
artefact", which is the right mental model, and it argues for fewer direct
agent-to-agent messages.

---

## 9. Queen mandibular pheromone: the coordinator's heartbeat

**Biology.** The queen's mandibular pheromone (QMP), five components
identified by Slessor et al. (1988, *Nature* 332:354) with further
retinue-pheromone components added by Keeling et al. (2003, *PNAS*
100:4486), is spread through the colony by retinue "messenger" bees who
lick and antennate the queen and then move off through the nest (Seeley
1979, *Behav Ecol Sociobiol* 5:391; Naumann et al. 1991, *Physiol
Entomol*). QMP inhibits the rearing of new queens and, together with brood
pheromone, suppresses worker ovary development. When QMP transmission falls,
because the queen is failing or the nest is crowded, workers start rearing
queens (Winston et al. 1991, *Behav Ecol Sociobiol* 29:325 *[uncertain
which of the Winston papers isolates crowding; check]*). The colony notices
a queen's absence within hours.

**Principles.**

- The coordinator's authority is a continuously refreshed broadcast, and
  its *absence* is the trigger for succession. That is a heartbeat or lease.
- Dilution matters. As the group grows, the heartbeat reaches fewer members
  per unit time, and that alone can trigger a split (§13).

**Spec ideas.**

- **[Ligus] Leases for coordinator roles.** Whatever coordinates a workflow
  run or a workspace (the primary agent, the device that owns a run, the
  serve box, a future k8s controller) holds a lease renewed by heartbeat
  events. Other devices start succession only when the lease lapses. Ligus's
  crash recovery for workflows is the natural first user.
- **[sw] Queenright indicator.** Per workspace and per workflow run:
  "coordinator heartbeat last seen 40 s ago (lease 60 s)". It's the first
  tile in the inspection view (§15).
- **[sw] Dilution metric.** For each coordinator, the share of agents or
  hosts that received its last broadcast within T. A falling share as a
  workspace grows is an early "colony too big" signal.

**Grade.** **now** (sw queenright tile; Ligus leases where crash recovery
already needs them). Analogy **medium**: leases are standard distributed
systems. The bee version adds dilution as a growth signal, which is useful.

---

## 10. Nasonov and alarm pheromones: beacons and alerts

**Biology.** Workers expose the Nasonov gland (7th abdominal tergite) and
fan to broadcast an orientation scent: geraniol, nerol, citral isomers,
geranic and nerolic acids and (E,E)-farnesol (Pickett et al. 1980, *Nature*
287:46). It marks the entrance, water sources and the cluster, and helps a
flying swarm home on its new cavity. A small informed minority of
"streaker" scouts guides the swarm in flight (Beekman, Fathke & Seeley 2006,
*Anim Behav* 71:161). Alarm pheromone, mainly isopentyl acetate from the
sting apparatus (Boch, Shearer & Stone 1962, *Nature* 195:1018), recruits
defenders and spreads fast. 2-heptanone from the mandibles was long
classed as an alarm pheromone but may act as a paralytic on small
intruders (Papachristoforou et al. 2012, *PLoS ONE* 7:e47432 *[contested
role]*). Beekeepers' smoke reduces bees' response to alarm pheromone
(Visscher, Vetter & Robinson 1995, *J Insect Behav* 8:11).

**Principles.**

- A beacon ("here is home") is different from an alarm ("defend here").
  Keep them as different channels.
- A small informed minority can steer the whole group, if it is visible.
- Planned maintenance needs a smoker: suppress alarms deliberately and
  temporarily, so routine work doesn't trigger defensive cascades.

**Spec ideas.**

- **[Ligus] Home beacon.** A device or agent joining or reconnecting gets one
  canonical "home" record per workspace: relay, coordinator lease, current
  branch. Today that state is spread across settings.
- **[sw] Smoker mode.** A maintenance window that mutes alerts for named
  hosts or endpoints, with an expiry and an audit entry. It is planned for
  upgrades, model swaps and GPU driver updates. Smoke wears off; so should
  the mute.
- **[sw] Alarm fan-out cap.** Group correlated alerts (host offline → its
  agents stall → their runs stall) into one incident, so one sting doesn't
  page five times.

**Grade.** Smoker mode **now** (small, and home-lab users will want it the
first week). Alert grouping **next**. Analogy **medium** for the smoker and
beacon; **branding-only** for "Nasonov" as a feature name.

---

## 11. Guard bees and nestmate recognition: the boundary

**Biology.** A small number of workers, typically a few percent at most
and serving as guards for only a day or a few days *[approx]*, inspect
incoming bees at the entrance with their antennae (Butler & Free 1952,
*Behaviour* 4:262; Moore, Breed & Moor 1987, *Anim Behav* 35:1159). They
discriminate nestmates largely by cuticular hydrocarbon odour, part of
which is acquired from the colony's own comb wax (Breed et al. 1998, *Anim
Behav* 55:13). Guards make both kinds of error, and they shift their
acceptance threshold with risk: when nectar is scarce and robbing pressure is
high, colonies post more guards and reject more non-nestmates, at the cost of
rejecting more nestmates too (Downs & Ratnieks 2000, *Behav Ecol* 11:326),
as predicted by Reeve's acceptance-threshold model (1989, *Am Nat*
133:407). Robbing (bees stealing stores from a weaker colony) and drifting
(foragers entering the wrong hive) are real failure modes in apiaries; a
beekeeper reduces the entrance to make guarding easier *[lore]*.

**Principles.**

- Recognition by an earned shared signature, not by appearance.
- The acceptance threshold is a deliberate trade-off between false accept
  and false reject. Tighten it when the environment is hostile, loosen it
  when it is safe, and make the current setting visible.
- A smaller entrance is easier to defend.

**Spec ideas.**

- **[Ligus] Already done well.** E2EE, authz-on-ingest, the worker MCP role
  gate and keys never on the relay are the cryptographic version of nestmate
  recognition, and far stronger than odour. Don't weaken them for the
  metaphor.
- **[Ligus] Dearth mode.** A workspace-level "tight entrance" switch for
  hostile periods (a leaked invite link, an untrusted repo being processed,
  a new worker host): new devices need two approvals, agents lose network
  egress beyond allow-listed MCP servers, proposals touching "brood" paths
  (§8) require a human. Shows a visible banner while on.
- **[Ligus] Small entrance.** Count and minimise the surfaces where external
  content enters an agent's context (web fetch, issue trackers, untrusted
  repos, MCP tools). Prompt injection is the robber bee. Each entrance gets a
  guard: provenance tagging of fetched content, and refusing tool calls
  whose arguments came from untrusted text without a human gate.
- **[sw] Guard view.** Rejected device joins, rejected sync events
  (authz-on-ingest failures), blocked tool calls and dropped MCP tools by
  source. A rising reject rate on the *nestmate* side (real members being
  refused) means the threshold is too tight. That's the Reeve trade-off
  made observable.
- **[sw] Drift detection.** Turns whose run graph shows an agent acting in a
  workspace or repo it has never touched, or a worker host serving a
  workspace it isn't bound to.

**Grade.** sw guard view **now**; dearth mode **next**. Analogy **strong**
for the explicit, adjustable acceptance threshold and for "make the
false-reject rate visible", which security tooling usually hides.
**Branding-only** for the recognition mechanism itself; cryptography is
better than odour.

---

## 12. Propolis and social immunity: hygiene as a colony property

**Biology.** Bees collect plant resins and coat the nest interior with
propolis, which has broad antimicrobial activity (Simone-Finstrom & Spivak
2010, *Apidologie* 41:295). Colonies with a resin envelope show lower
individual immune gene expression, suggesting the colony-level defence
lets individuals invest less in their own (Simone, Evans & Spivak 2009,
*Evolution* 63:3016), and natural propolis envelopes improved colony
health in field trials (Borba et al. 2015, *J Exp Biol* 218:3689). Colonies
challenged with the fungal pathogen *Ascosphaera apis* (chalkbrood)
increased resin foraging, a form of colony self-medication (Simone-Finstrom &
Spivak 2012, *PLoS ONE* 7:e34601). **Hygienic behaviour**, detecting,
uncapping and removing diseased or mite-infested brood, is heritable and
selectable (Rothenbuhler 1964; Spivak & Reuter 2001), including Varroa
Sensitive Hygiene (Harris 2007, *J Apic Res*). Cremer, Armitage &
Schmid-Hempel (2007, *Curr Biol* 17:R693) frame all of this as "social
immunity". Italian bees are generally said to use less propolis than, for
example, Caucasian bees *[lore]*.

**Principles.**

- Put a cheap, always-on protective layer around the whole workspace, so
  individual agents can be simpler and less defensive.
- Increase protection in response to detected infection, not on a fixed
  schedule.
- Remove compromised work early, before it propagates (hygiene).

**Spec ideas.**

- **[Ligus] The envelope.** Every agent runs inside the same sandbox
  envelope: an isolated worktree, a filesystem allow-list, egress policy and
  secret redaction, applied by the workspace rather than configured per
  runtime. This matters because aider, pi and API+MCP agents touch files
  too, not just Claude Code. The k8s design maps this to agent-sandbox.
- **[Ligus] Self-medication.** When a run hits an infection signal (a
  prompt-injection detector fires, a secret appears in a diff, a proposal
  touches CI config unexpectedly), automatically tighten that chat's
  envelope (no egress, human gate on every proposal) until a member clears
  it.
- **[Ligus] Hygienic removal.** Reverted or rejected proposals and abandoned
  worktrees are cleaned up on a schedule, and a proposal whose base has
  diverged too far is marked stale ("capped dead brood") rather than kept
  open.
- **[sw] Hygiene panel.** Redactions applied, injection detections, blocked
  egress, stale worktrees and abandoned runs per workspace.

**Grade.** **next** (the envelope is in progress anyway in the k8s and
hardening work; self-medication is new). Analogy **strong** for "colony
envelope lets individuals be simpler" and "escalate on detected infection";
**medium** for hygiene, which is ordinary garbage collection.

---

## 13. Thermoregulation: homeostasis within narrow bounds

**Biology.** Colonies hold the brood nest at about 34.5–35.5 °C, whatever
the outside temperature (Seeley & Heinrich 1981, in *Insect
Thermoregulation*; Heinrich, *The Hot-Blooded Insects*, 1993). Heater bees
warm brood by shivering their flight muscles, including from inside empty
cells among the brood (Kleinhenz et al. 2003, *J Exp Biol* 206:4217). Cooling
is by fanning, water collection and evaporation, and by bees "bearding"
outside (Lindauer 1954). Pupae reared a degree or so off the set point
become adults with poorer learning (Tautz et al. 2003, *PNAS* 100:7343).
Winter clusters keep a warm core and a cooler mantle, with mantle bees
staying above roughly 10 °C, near chill coma *[approx]* (Stabentheiner et al.
2003, *J Exp Biol* 206:353). As in §6, more diverse colonies hold
temperature more stably because individual thresholds for fanning and
heating differ (Jones et al. 2004).

**Principles.**

- Some variables must be held in a narrow band. Small excursions cause
  delayed damage that shows up much later, so measure the band, not just
  the failures.
- Use many small, distributed actuators with staggered thresholds rather
  than one big regulator that bangs on and off.
- Protect the "brood" (the long-term asset), not every individual.

**Spec ideas.**

- **[sw] Homeostasis bands.** For each colony, define bands and show time
  in band: plan-window burn rate (Claude 5h/7d), daily spend, GPU KV cache
  occupancy, queue depth, error rate. "92 % of the day in band" says more
  than a spike chart. Alert on sustained excursion, not single spikes.
- **[sw] Delayed-damage tracking.** Correlate excursions with later
  outcomes, for example "runs started while KV cache was over 95 % had 3×
  the revise-loop rate". That's the pupal-temperature result: harm appears
  downstream.
- **[Ligus] Staggered throttles.** When a plan window nears its limit, agents
  back off at staggered thresholds by priority (background and exploration
  work first, then workflows, never the human's direct request), instead of
  all agents stopping at 100 %. This is the Jones et al. result applied to
  rate limits.
- **[Ligus] Protect the brood.** The human's direct, interactive turns are
  the brood: they always get capacity; background agent work flexes around
  them.

**Grade.** **now** for sw bands and time-in-band (it's a view over metrics
DESIGN.md already collects); **next** for Ligus staggered throttles. Analogy
**strong**: staggered thresholds and "protect the brood" are concrete design
choices the biology argues for.

---

## 14. Supersedure vs swarming: replacing vs splitting

**Biology.** **Supersedure** replaces a failing queen (old, poorly mated,
injured) without the colony dividing. Workers rear one or a few queen cells,
often mid-comb, and the old and new queens may coexist briefly *[lore for
cell location and counts]*. **Emergency** queens are reared from young
worker larvae, of three days or less, when a queen is lost suddenly.
**Swarming** is reproduction: the old queen leaves with a large fraction of
the workers, commonly cited as around two thirds *[approx]*, and a daughter
queen inherits the nest (Winston 1987; Seeley, *The Lives of Bees*, 2019).
Swarming is promoted by congestion, by reduced spread of queen pheromones
in crowded nests, and by colony age structure. A queen develops from egg to
emergence in about 16 days; swarms usually leave around when the first
queen cells are capped, about 8–9 days after the egg was laid *[approx]*.
If a queenless colony fails to raise a queen, some workers start laying
unfertilised eggs ("laying workers") and the colony declines into drones
only. Wild colonies in small cavities swarm often, and that frequent
swarming plus small nests helps them survive Varroa (Loftus, Smith &
Seeley 2016, *PLoS ONE* 11:e0150362).

**Principles.**

- Separate *replacing a failing coordinator* (keep the group intact, keep
  the state) from *splitting the group* (a reproductive event with its own
  inheritance rules).
- Plan succession before it's needed; emergency succession works, but only
  within a short window and from the right candidates.
- The no-coordinator failure mode isn't "nothing happens": members start
  acting as coordinators badly (laying workers). Detect that.
- Splitting is healthy when the group outgrows its container. Smaller
  units are easier to keep healthy.

**Spec ideas.**

- **[Ligus] Supersedure for coordinators.** When a lease holder (§9) is
  unhealthy but alive (slow device, failing serve box, degraded k8s
  controller), start a *planned* handover: elect a successor, sync state,
  transfer the lease, then retire. Use the emergency path only when it is
  dead.
- **[Ligus] Laying-worker detection.** Two devices both believing they own a
  workflow run, or two agents both acting as primary in a chat. That's
  split brain; fence it with the lease epoch.
- **[Ligus] Swarm = split workspace.** A guided split: a sub-team takes a
  subset of chats, agents and repos into a new workspace with fresh keys.
  The parent keeps its identity, and history before the split stays
  readable to both. That pairs with the channels/config-hoist design.
- **[k8s] Swarm = new cell.** In the Kubernetes design, scale by budding
  off new cells (namespace + coordinator + worker pool) rather than growing
  one cell without limit.
- **[sw] Swarm-cell signals.** Pre-swarm indicators: coordinator dilution
  (§9), queue congestion (§3), member and agent count over a soft limit, and
  hand-off graphs forming two clusters with few edges between them (a
  natural split line). Show "this workspace is behaving like two teams" with
  the proposed partition.

**Grade.** Supersedure and split-brain detection **next**; workspace split
**later**; sw congestion and clustering signals **later**. Analogy
**strong**: the replace-vs-split distinction and laying-worker split brain
both sharpen real designs.

---

## 15. Colony energy budget and foraging economics

**Biology.** A temperate colony needs on the order of 20 kg of pollen and
60 kg or more of honey a year, most of it spent on brood rearing and winter
heating (Seeley, *Honeybee Ecology*, 1985; *The Lives of Bees*, 2019
*[approx; varies with climate]*). Colonies forage over a wide area: in a
deciduous forest, the median foraging distance was about 1.7 km and the
mean about 2.3 km, with some trips beyond 10 km (Visscher & Seeley 1982,
*Ecology* 63:1790 *[approx]*). A forager's lifespan is limited more by
flight work done than by age, with a total flight budget sometimes put at
around 800 km *[contested]* (Neukirch 1982, *J Comp Physiol B* 146:35).
Charnov's **marginal value theorem** predicts that a forager should leave a
patch when the instantaneous gain rate falls to the average rate across the
environment (Charnov 1976, *Theor Pop Biol* 9:129). Honeybees, though, appear
to maximise **efficiency** (net energy gain per energy spent) rather than
rate: they return with partial loads when the flight cost of carrying more
rises (Schmid-Hempel, Kacelnik & Houston 1985, *Behav Ecol Sociobiol*
17:61). That makes sense when lifetime flight capacity is the binding
constraint.

**Principles.**

- Cost per unit of useful work is the colony's governing metric, and the
  right denominator depends on which resource binds.
- When a fixed lifetime budget binds (a subscription window), optimise
  efficiency per unit of that budget. When money per unit time binds
  (metered API), optimise rate.
- Leave a patch when its marginal return drops below the colony average.

**Spec ideas.**

- **[sw] Efficiency by binding constraint.** The cost engine already
  separates metered $, subscription window use and compute kWh, and keeps
  "effective cost" and "API-equivalent value" apart (DESIGN.md §8.2). Add a
  **useful-work denominator**: accepted proposals, successful workflow
  stages, merged lines. Report per billing model:
  - metered: $ per accepted proposal;
  - subscription: window-% per accepted proposal (the bee's flight budget);
  - compute: kWh and $ per accepted proposal, idle share shown separately.
- **[sw] Marginal value per run.** For long agent runs, plot cumulative
  useful output against cost. Flag runs where the marginal rate has fallen
  below the colony average for that task class ("this agent should have
  left the patch 40 minutes ago"), the most common runaway-cost pattern.
- **[Ligus] Patch-leaving rule.** Agents in long autonomous loops get a
  budget and a check-in when their marginal progress (tests newly passing,
  diff converging) drops below a threshold. Swarmwatch provides the
  colony-average reference rate.
- **[sw] Winter stores.** A forecast tile: at the current burn, when does
  each plan window or monthly budget run out, and does that land before
  the reset? DESIGN.md has projected exhaustion as an alert; make it the
  stores tile in the inspection view.

**Grade.** **now** for the useful-work denominator and stores forecast;
**next** for marginal value per run. Analogy **strong**: the
efficiency-vs-rate result is the sharpest bee insight for the cost engine,
because it says the optimal agent behaviour differs between subscription
and metered billing. Most cost tools miss that.

---

## 16. Ligus inspection: what a beekeeper checks → the health view

**Practice.** A routine inspection, every 7–10 days in swarm season because
a capped queen cell can mean a swarm within days *[lore, grounded in the
16-day queen cycle]*, checks:

- **Queenright.** Eggs seen means a queen was present within about the last
  three days. A standing egg is about a day old, a lying one about three.
- **Brood pattern.** Solid capped brood is healthy. Spotty brood suggests a
  failing queen, inbreeding (diploid drone larvae are removed), disease, or
  heavy hygienic removal.
- **Stores.** Frames of honey and pollen; hefting the box; hive scales for
  continuous weight.
- **Space.** Congestion, backfilled brood nest, queen cells (swarm cells
  along bottom edges, supersedure cells mid-comb *[lore]*).
- **Pests and disease.** Varroa counts by alcohol wash or sugar roll of
  about 300 bees, with action thresholds often around 2–3 mites per 100 bees
  in late summer, though these are season-dependent (Honey Bee Health
  Coalition, *Tools for Varroa Management*, current edition *[approx]*);
  signs of AFB, EFB, chalkbrood, small hive beetle, wax moth.
- **Temperament** and **entrance traffic**: pollen coming in, orientation
  flights, robbing, dead bees at the entrance.

Inspections have a cost: they chill brood, disrupt foraging and risk
harming the queen *[lore]*. Experienced beekeepers read the entrance and
the scale between inspections and open the hive only with a question.

**Principle.** A health view should be a fixed checklist of a few vital
signs, in a fixed order, each answerable at a glance, with a cheap
always-on summary (the entrance) and a deeper look on demand.

**Spec: the swarmwatch inspection view.** One screen per colony (a Ligus
workspace, a k8s namespace, or a home lab), in this order:

| Beekeeper checks | swarmwatch tile | Source |
|---|---|---|
| Queenright (eggs) | Coordinator lease fresh; at least one turn completed in the last N minutes | §9 lease, turn outcomes |
| Brood pattern | Outcome mix of recent turns as a grid of cells: success / empty / error / refused / abandoned. "Spotty" = scattered failures across agents (a platform problem) vs a solid column of failures for one agent (an agent problem) | §5.3 outcomes |
| Stores | Plan windows %, daily spend vs budget, forecast to exhaustion | §8 cost engine |
| Space / congestion | Hand-off wait (tremble indicator), queued gates, KV-cache and slot occupancy | §3, inference health |
| Swarm cells | Pre-split signals: dilution, clustering, member growth | §14 |
| Pests and disease | Guard rejects, hygiene events, error-rate anomalies, MCP failures | §11, §12 |
| Temperament | Revise loops and rejection rate on proposals, i.e. how much friction the colony is producing | proposals |
| Entrance traffic | Turns per hour by agent and host, as a sparkline; hosts online | hosts, turns |

Each tile is green / amber / red with a one-line reason, and each links to
the existing deep view (swarm view, leaderboard, cost, inference health).
Also:

- **Inspection log.** A "record inspection" button snapshots the tiles with
  a note, like a beekeeper's hive record. A weekly digest via ntfy compares
  this inspection with the last one.
- **Inspection cadence.** Default digest every 7 days, raised to daily when
  any "swarm cell" tile is amber.

**Grade.** **now**: it's the phase 1 home page. Analogy **strong**, not
because bees are like agents but because a beekeeper's checklist is a
proven pattern for monitoring a living system you can't see inside
continuously, and many operators already think in it.

---

## 17. Bee space: right-sized gaps

**Biology/practice.** Langstroth's movable-frame hive (patented 1852;
*The Ligus and the Honey-Bee*, 1853) depends on **bee space**: gaps of
roughly 6–9 mm (¼–⅜ in) that bees leave open as passageways. Smaller gaps
get sealed with propolis; larger gaps get filled with burr comb. Earlier
beekeepers, Dzierżon among them, had partly recognised the effect *[history
somewhat contested]*.

**Principle.** Slack must be sized right. Too little and the system seizes
up; too much and it fills with unplanned work.

**Spec ideas.**

- **[Ligus] Scheduling slack.** Leave headroom on each host and plan window
  (for example 10–20 % of a GPU's slots, or of the 5h window) for
  interactive turns, so they never queue behind batch work (that gap is
  "propolised"). Don't leave so much idle capacity that background agents
  invent work to fill it (the burr comb of agent busywork).
- **[sw] Slack gauge.** Headroom per host, endpoint and plan window, with
  amber for both too little and too much (idle GPU energy cost from §8.3
  is the visible cost of oversized gaps).

**Grade.** **next**. Analogy **medium**: "right-size headroom" is standard
capacity planning, but bee space is a crisp way to explain why too *much*
slack is also a failure.

---

## 18. Nucs and supers: start small, add capacity

**Practice.** A nucleus colony ("nuc") of 3–5 frames is easier for a small
population to heat and defend than a full box, and empty, unpatrolled comb
invites wax moth and small hive beetle *[lore, widely taught]*. Beekeepers
add boxes when the colony is ready, commonly when about 7 of 10 frames are
drawn and occupied *[lore]*, and add honey supers ahead of a nectar flow.
Adding space at the right time is also the main swarm-prevention tool.

**Principle.** Give a new deployment the smallest container it can keep
healthy, and add capacity on an occupancy signal, slightly ahead of demand.

**Spec ideas.**

- **[sw] Nuc mode.** The single local binary is the nuc. The upgrade
  prompt to hub mode, then Helm, appears from occupancy signals (hosts
  observed, sustained ingest, more than one human) rather than by default.
- **[Ligus] Nuc workspaces.** A new workspace starts with one agent and
  one device; the UI suggests adding an agent, a host or a worker when
  occupancy says so (queues, window burn), not when the user first opens
  settings.
- **[k8s] Supers.** Worker pools scale up ahead of known flows (scheduled
  workflows, working hours), and down to a nuc overnight.

**Grade.** **now** as a product principle for onboarding; **next** for
occupancy-driven suggestions. Analogy **medium**, though the "empty comb
attracts pests" point is a nice argument against provisioning idle agents
with broad permissions.

---

## 19. Other bee ideas worth keeping

- **The superorganism** (Seeley 1989, *Behav Ecol Sociobiol*; Moritz &
  Southwick 1992). Selection acts at the colony level, so colony-level
  measures are the right ones. That's swarmwatch's thesis ("the swarm is the
  unit, not the trace"). **Branding plus positioning, medium.**
- **Seeley's five lessons** from *Honeybee Democracy* (ch. 10): compose the
  group of individuals with shared interests and mutual respect; minimise
  the leader's influence on the group's thinking; seek diverse solutions;
  aggregate knowledge through debate; use quorum responses for cohesion,
  accuracy and speed. As Ligus design rules: the primary agent should *not*
  pre-announce its preferred option before scouts report (§1); diverse
  models are a feature (§6); debate = refinements; quorum = §1. **Strong**,
  and good copy for the docs.
- **Reserve labour.** A large share of workers is inactive at any moment
  (Lindauer 1952 for honeybees *[approx share]*; Charbonneau & Dornhaus 2015
  on "lazy" Temnothorax ants as a reserve, which is ants, not bees).
  Idle agents aren't waste if they're cheap to keep idle; the cost engine
  should show idle cost separately rather than as inefficiency. **Medium.**
- **Absconding** (the whole colony abandons the nest, common in African
  and Asian bees, rarer in European ones *[approx]*). It's the product
  failure where a team quietly abandons a workspace. sw could flag a
  workspace whose activity drops to zero after a burst of errors. **Later,
  medium.**

---

## 20. Where the analogy misleads

- **Kinship makes bee signals honest.** Workers share genes and fitness;
  agents share neither, and an agent can be prompt-injected into lying.
  Every signal that drives control (dance score, endorsement, quorum vote)
  must be *measured by the system*, not *self-reported by the agent*. This
  is the most important caveat in the note. *(Amended 2026-11-13: a
  self-report may be used once it is calibrated against measured outcomes;
  see the amendment in §2 and PLAN.md WS7.)*
- **Numbers.** Bee mechanisms rely on hundreds or thousands of individuals.
  With 3–6 agents, averaging doesn't wash out noise, and same-model agents
  are correlated. Diversity of models and runtimes has to stand in for
  numbers.
- **Time scales.** Swarm decisions take hours to days. Users expect
  minutes. Decay rates and quorum thresholds must be retuned, not copied.
- **Expendability.** Colonies lose individuals constantly. A user's
  interactive agent isn't expendable, and a lost proposal can be lost work.
- **Humans aren't bees.** Human votes shouldn't decay or receive stop
  signals. Bee mechanisms apply among agents; humans stay the beekeeper or
  the quorum of record.
- **Naming crowding.** "Swarm", "queen" and "drone" are heavily used in
  software: Docker Swarm, OpenAI's Swarm framework, and more. Bee vocabulary as UI copy is fine; as product names it adds
  little and costs search visibility. "Queen" and "drone" also carry
  connotations (hierarchy; idle males) that don't fit agents. Avoid both.

---

## 21. Summary table

| # | Concept | Product | Priority | Strength |
|---|---|---|---|---|
| 1 | Scouts, quorum, stop signals, piping | Ligus proposal sets; sw decision telemetry | now / next | strong |
| 2 | Waggle dance | Ligus hand-off cards and routing; sw dance score | now (sw) / next | strong |
| 3 | Tremble dance, search delay | sw hand-off wait + bottleneck alert; Ligus recruit/stop-upstream | now | strong |
| 4 | Peril stop signal | Ligus route cool-down; sw `route_peril` | next | strong |
| 5 | Scouts vs recruits | Adaptive exploration share | next | medium |
| 6 | Polyethism, thresholds, diversity | Ligus threshold task board, diverse rosters; sw role mix | now (sw) / next | strong |
| 7 | Trophallaxis | Context parcels on hand-off | next | medium |
| 8 | Stigmergy, comb | Workspace marks, path zones; sw inferred stigmergic edges | now (sw) / next | strong |
| 9 | QMP | Leases; sw queenright and dilution | now | medium |
| 10 | Nasonov, alarm, smoke | sw smoker mode, alert grouping | now / next | medium |
| 11 | Guards, acceptance threshold | Ligus dearth mode; sw guard view | now (sw) / next | strong |
| 12 | Propolis, social immunity | Sandbox envelope, self-medication | next | strong |
| 13 | Thermoregulation | sw homeostasis bands; Ligus staggered throttles | now / next | strong |
| 14 | Supersedure vs swarming | Coordinator handover, split brain, workspace split | next / later | strong |
| 15 | Energy budget, MVT vs efficiency | sw useful-work denominator, marginal value per run, stores | now / next | strong |
| 16 | Ligus inspection | sw inspection view (home page) | now | strong |
| 17 | Bee space | Headroom gauge | next | medium |
| 18 | Nuc, supers | Occupancy-driven growth | now / next | medium |

---

## 22. Five experiments to try first

**E1. Quorum-with-scouts proposals (Ligus).**
Hypothesis: for design choices, independent agent assessments with decay
and cross-inhibition pick better options than single-proposal review, at
similar cost.
Setup: on 10 real decisions, spawn 3 alternatives, each assessed blind by
2 agents on different models (one local, one Claude Code, one Copilot).
Agent quorum k=2 to reach "piping"; human makes the final call. Control:
the usual single proposal.
Measure (via sw): time to decision, cost, human agreement with the agent
front-runner, how often the first-proposed option wins (herding), and
reverts within 30 days.
Pass: human agrees with the front-runner at least 70 % of the time, and the
first-proposed option wins less often than in the control.

**E2. Waggle-weighted routing between local and cloud agents (Ligus + sw).**
Hypothesis: routing tasks by measured outcome score per task class, with
adaptive exploration, lowers cost per accepted proposal without lowering
the acceptance rate.
Setup: two weeks of shadow mode first. sw computes dance scores; Ligus logs
what it *would* have routed. Then two weeks live for three task classes,
routing between a local llama.cpp agent and a subscription CLI agent.
Measure: $ and window-% per accepted proposal, acceptance rate, share of
traffic to the local model.
Pass: cost per accepted proposal falls 20 % or more, with acceptance within
5 points of baseline.

**E3. The inspection view as swarmwatch's home page (sw).**
Hypothesis: the eight-tile checklist answers an operator's daily "is the
colony OK?" faster than the swarm view and dashboards.
Setup: build it on the phase 1 store over a home lab and Ligus; an operator
uses it daily for two weeks with a weekly ntfy digest.
Measure: time to answer five standard questions (Who's down? Am I near my
Claude window? What's the bottleneck? Any agent failing? Anything
abnormal?), and how often a deep view is still needed.
Pass: each answered in under 30 s from the home page; the digest flags at
least one real issue before the operator notices it.

**E4. Tremble indicator and two-sided bottleneck alert (sw + Ligus).**
Hypothesis: hand-off wait time locates bottlenecks more reliably than
per-stage utilisation, and telling upstream agents to pause cuts queue
build-up.
Setup: instrument edge wait for `handoff`, `stage` and `gate`. Run
workflows with a deliberately slow review gate. Turn on the Ligus
"stop upstream" note for half the runs.
Measure: alert precision (did it name the right stage?), peak gate queue,
proposals abandoned because they went stale.
Pass: correct stage named at least 90 % of the time; peak queue halves with
the stop-upstream note on.

**E5. Efficiency vs rate by billing model (sw cost engine).**
Hypothesis: the best way to use an agent depends on what binds. On a
subscription, fewer, larger, efficient turns win per window-%; on metered
API, rate wins per $. The bee efficiency result predicts this.
Setup: run the same task set on Claude Code (subscription) and on the API
with two strategies, many small turns vs fewer batched turns. Compute
accepted work per window-% and per $.
Measure: useful-work per unit of the binding constraint for each pairing.
Pass: if the strategies rank differently by billing model, ship
per-billing-model recommendations in the cost view ("on your Max plan,
batch these"). If they don't, drop the idea; that's a useful negative.

---

## 23. Vocabulary

Use in docs and UI copy; avoid as product or API names (see §20).

| Term | Product meaning |
|---|---|
| Colony | A workspace (Ligus) or an observed swarm of agents and hosts (sw) |
| Comb | The shared workspace: repos, worktrees, proposals, the chat log |
| Brood | Protected work: the human's interactive turns and core paths |
| Stores | Remaining budget: plan windows, money, GPU headroom |
| Forager | An agent doing task work |
| Scout | An agent assigned to independently evaluate one alternative |
| Dance / dance score | A hand-off card and the measured-outcome score routing reads |
| Quorum | Enough independent assessments, or approvals, to commit |
| Stop signal | A targeted request to stand down from a rival option or a bad route |
| Piping | Pre-flight checks between quorum and apply |
| Tremble | A downstream capacity shortage signal (hand-off wait too long) |
| Receiver | The downstream stage, gate or approver taking a hand-off |
| Guard | The authz and ingest checks at a boundary |
| Dearth mode | A tightened security posture for hostile periods |
| Envelope (propolis) | The workspace-wide sandbox around every agent |
| Queenright | The coordinator lease is fresh and work is completing |
| Supersedure | A planned handover of a failing coordinator |
| Swarm (verb) | Splitting a workspace or cell into two |
| Laying worker | Split brain: two parties both acting as coordinator |
| Smoker | A maintenance window that mutes alerts temporarily |
| Inspection | The health checklist view and its recorded snapshots |
| Bee space | The right-sized headroom kept free for interactive work |
| Nuc / super | The smallest deployment, and a capacity step added on demand |

---

## Sources

Books:

- von Frisch, K. 1967. *The Dance Language and Orientation of Bees.*
  Harvard University Press.
- Winston, M. L. 1987. *The Biology of the Honey Bee.* Harvard University
  Press.
- Seeley, T. D. 1985. *Honeybee Ecology.* Princeton University Press.
- Seeley, T. D. 1995. *The Wisdom of the Ligus.* Harvard University Press.
- Seeley, T. D. 2010. *Honeybee Democracy.* Princeton University Press.
- Seeley, T. D. 2019. *The Lives of Bees.* Princeton University Press.
- Camazine, S. et al. 2001. *Self-Organization in Biological Systems.*
  Princeton University Press.
- Heinrich, B. 1993. *The Hot-Blooded Insects.* Harvard University Press.
- Tautz, J. 2008. *The Buzz about Bees.* Springer.
- Langstroth, L. L. 1853. *The Ligus and the Honey-Bee.*

Papers (as cited in the text; volume and page numbers marked
*[uncertain]* in places should be checked before external use):

- Beekman, Fathke & Seeley 2006, *Anim Behav* (streaker bees).
- Beshers & Fewell 2001, *Annu Rev Entomol* (division-of-labour models).
- Boch, Shearer & Stone 1962, *Nature* (isopentyl acetate).
- Bonabeau, Theraulaz & Deneubourg 1996, *Proc R Soc B* (fixed thresholds).
- Borba et al. 2015, *J Exp Biol* (propolis envelope).
- Breed et al. 1998, *Anim Behav* (comb wax and nestmate recognition).
- Butler & Free 1952, *Behaviour* (guards).
- Camazine 1991, *Behav Ecol Sociobiol* (comb pattern).
- Charnov 1976, *Theor Pop Biol* (marginal value theorem).
- Cremer, Armitage & Schmid-Hempel 2007, *Curr Biol* (social immunity).
- Dornhaus & Chittka 2004, *Behav Ecol Sociobiol* (value of the dance).
- Downs & Ratnieks 2000, *Behav Ecol* (adaptive guarding).
- Farina, Grüter & Díaz 2005, *Proc R Soc B* (odour learning via
  trophallaxis).
- Gardner, Seeley & Calderone 2008, *J Exp Biol* (round vs waggle dance).
- Grüter & Farina 2009, *Trends Ecol Evol* (dance vs private information).
- Huang & Robinson 1992, *PNAS* (worker interactions and plasticity).
- Jones et al. 2004, *Science* (diversity and thermoregulation).
- Keeling et al. 2003, *PNAS* (queen retinue pheromone).
- Kleinhenz et al. 2003, *J Exp Biol* (heater bees).
- Leoncini et al. 2004, *PNAS* (ethyl oleate).
- Loftus, Smith & Seeley 2016, *PLoS ONE* (small nests, swarming, Varroa).
- Mattila & Seeley 2007, *Science* (genetic diversity and fitness).
- Moore, Breed & Moor 1987, *Anim Behav* (guard ontogeny).
- Neukirch 1982, *J Comp Physiol* (flight and lifespan).
- Nieh 1993, *Behav Ecol Sociobiol* (stop signal); Nieh 2010, *Curr Biol*
  (peril stop signal).
- Nixon & Ribbands 1952, *Proc R Soc B* (food transmission).
- Pais et al. 2013, *PLoS ONE* (value-sensitive decisions).
- Papachristoforou et al. 2012, *PLoS ONE* (2-heptanone).
- Passino & Seeley 2006, *Behav Ecol Sociobiol* (speed vs accuracy).
- Pickett et al. 1980, *Nature* (Nasonov components).
- Reeve 1989, *Am Nat* (acceptance threshold).
- Riley et al. 2005, *Nature* (radar tracking of recruits).
- Rittschof & Seeley 2008, *Anim Behav* (buzz-run).
- Robinson 1992, *Annu Rev Entomol* (division of labour).
- Schmid-Hempel, Kacelnik & Houston 1985, *Behav Ecol Sociobiol*
  (efficiency maximisation).
- Schneider & Lewis 2004, *Apidologie* (vibration signal).
- Seeley 1979, 1982, 1983, 1992, 2003; Seeley & Buhrman 2001; Seeley,
  Camazine & Sneyd 1991; Seeley & Heinrich 1981; Seeley, Kühnholz &
  Weidenmüller 1996; Seeley, Mikheyev & Pagano 2000; Seeley & Tautz 2001;
  Seeley & Tovey 1994; Seeley & Visscher 2003, 2004; Seeley et al. 2012
  (*Science*, stop signals and cross-inhibition).
- Simone, Evans & Spivak 2009, *Evolution*; Simone-Finstrom & Spivak 2010,
  *Apidologie*; 2012, *PLoS ONE* (propolis and self-medication).
- Slessor et al. 1988, *Nature* (QMP).
- Stabentheiner et al. 2003, *J Exp Biol* (winter cluster).
- Tautz et al. 2003, *PNAS* (pupal temperature and adult behaviour).
- Visscher & Seeley 1982, *Ecology* (foraging range).
- Visscher, Vetter & Robinson 1995, *J Insect Behav* (smoke and alarm
  pheromone).
- Honey Bee Health Coalition, *Tools for Varroa Management* (current
  edition).
