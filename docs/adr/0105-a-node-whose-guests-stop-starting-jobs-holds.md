# ADR 0105: A node whose guests stop starting its jobs holds, by name

## Status

Accepted, 2026-12-17. Issue [#558](https://github.com/vitalyiegorov/tart-runner-fleet/issues/558).
Amends [ADR 0094](0094-a-refused-runner-is-named-and-only-its-own-job-backs-off.md):
its "nothing stops a refused node attracting work" no longer holds when the
evidence below is present. Amends [ADR 0084](0084-a-gated-node-keeps-no-standing-offer.md):
a node in this hold is gated and keeps no standing offer. Reuses the admission
gate ([ADR 0048](0048-a-node-arranges-the-quiescence-its-update-needs.md)'s pattern for an
update drain) and session yield ([ADR 0047](0047-a-node-that-cannot-admit-yields-its-sessions.md))
unchanged.

## Context

On 2026-12-17 the MacBook's owner brought up a full-tunnel VPN (OpenVPN Connect,
`0/1` and `128.0/1` via `utun17`). The host kept its own route to GitHub. Its Tart
guests lost internet egress: they still reached the host, the router and the LAN
cache, but `ping 1.1.1.1` and every HTTPS request timed out. Each runner registered
(registration is the host's REST call), then logged `RunnerServer`
`EstablishVssConnection` timeouts until the fifteen-minute assignment deadline
reclaimed it as `assignment never started` (`cause=stalled_assignment`).

No MacBook guest ran a job from 12:40Z. From 13:14Z, fifteen guests for budgie run
50060342356 ran nothing. The node stayed ready and admitting, advertised room, and
kept capturing `linux-portable-4x8` jobs while Ubuntu sat idle. GitHub's scale-set
audit showed the MacBook sets `assigned=busy`; the jobs showed `queued`,
`runner_id 0`. `fleet doctor` failed only the queue SLO. A force-cancel and rerun
sent the same two jobs back to the MacBook, because nothing had changed there.

Not established: what the earlier `cause=event` stops (about five minutes after
launch) were. Their jobs stayed queued, so they were not completions of work run
here. This rule does not count them, so it fires at the first stall deadline rather
than earlier.

ADR 0094 refused to hold anything on empty exits, because an exit cannot tell a
refused image from dispatch elsewhere. That objection is about the evidence, so
the question is whether a stalled assignment is different evidence.

## Decision

**A node that sees two different jobs stall at the assignment deadline within 30
minutes, with no job running on it, refuses admission as `stalled assignments` for
15 minutes. Repeated holds with no job run in between double, up to an hour. Any
job running on the node ends the hold at once.**

### Why a stall distinguishes what an exit cannot

An instance is `assigned` from the moment its runner registers, because every
provision acquires one job from this node's own scale set first
(`lifecycle.ProvisionExecutor`). A stalled assignment is a registered runner that
held an acquired job for fifteen minutes and never started it. Dispatch elsewhere
cannot produce one: an acquired job is bound to this node's set, and no sibling can
take it (ADR 0047's 2026-08-27 measurement). A cancelled job ends its runner
through `JobCompleted` (`cause=event`), not a stall. The rule relies on that
abort: a cancelled job whose abort was missed would reach the deadline and count. A job handed to another of this
node's runners rebinds the runner it left (ADR 0016), so that runner is not charged
for it.

A stall can still happen on a healthy node: a duplicate runner, a guest that
crashed once. The production logs from 2026-11-01 to 2026-12-17 show one to four a
day on the Mac mini and the MacBook. So the rule asks for more than one:

- **Two different jobs.** A single job's repeated stalls are that job's affair and
  stay under ADR 0094's per-demand backoff. "Different" means different runner
  requests, as that backoff counts them: GitHub can re-issue one queued job under a
  new request (Budgie PR #597), and then one job stalling twice counts as two. Both
  were still runners this node took that never started, so the evidence still points
  at the node, and the logical job identity lives only in the demand store.
- **Within 30 minutes.** The background rate is far sparser.
- **Nothing running on this node.** A `running` instance whose demand shows an
  active job is a job this node started, which proves its guests can reach GitHub.
  `running` alone is not: an aborted recovery drain restores `running` to a guest
  whose job never started (`JobInactive`), and that guest proves nothing. The job is
  read only for a guest whose power reads `running`, so an unread guest proves
  nothing either, and neither does a read that fails: only a job read as started
  (`JobStarted`) counts. A running job also clears the evidence and ends a hold, but only a
  job running at that moment: it is sampled each tick. A Mac mini whose Linux image
  is refused is not held while a macOS job runs. When macOS is idle, two Linux stalls
  hold the whole node, macOS included, until the hold ends or a macOS job starts.
  See Consequences for that cost.

The MacBook's 2026-11-12 cluster of ten stalls in a day would probably have held.
Its cause is not established.

### What the hold does

It is an admission refusal on a host whose guardrails passed, exactly as an update
drain is (`app.ProductionInventory.StallHold`, beside `UpdateDrain`). Real pressure
keeps its own name, and the hold names itself before an update drain. Both refuse
only arrivals, but a drained node keeps its standing offer and a held one must not,
so a drain that overlaps a hold must not hand the node its offer back. So it reuses
everything a refusal already does:

1. **No new instance starts.** Running work finishes untouched.
2. **No standing offer** (ADR 0084): the hold counts as gated for advertisement, so
   the node's sets advertise only what they hold and GitHub sends new jobs to a
   sibling with room. Unlike a drain, which keeps the slot, because a slot here
   would capture another job this node cannot start.
3. **Session yield** (ADR 0047): once the stalled guests have drained and the node
   has been idle and refused for `sessionYieldBlockedForSeconds`, it releases its
   sessions, and rejoins after `sessionYieldHealthyForSeconds` of admission.
4. **It is loud.** `hostPressure.admissionReason` is `stalled assignments`, the
   `admission` doctor row fails with `node is admitting no work: stalled
   assignments`, and stderr logs the gate edge (`admission gate closed
   reason="stalled assignments"`).

### Self-healing and bounds

- **It ends by time alone.** After 15 minutes admission reopens, and the next guest
  is the probe. If it starts a job, the evidence and the hold count are gone. If it
  stalls again with another job, the next hold is 30 minutes, then 60, the cap. A
  hold more than 30 minutes before new stalls starts over at 15. Escalation therefore
  needs the probe to stall within the window after the hold: it relies on the
  assignment timeout (15 minutes by default) being shorter than the 30-minute window.
  With a timeout of 30 minutes or more, or when the first job after a hold arrives
  late, every hold stays at 15 minutes.
- **Only the probe escalates.** After a hold, a stall counts only if its guest was
  taken (its durable row created) once the hold ended. A guest taken before the
  hold repeats the evidence that started it, whenever its deadline falls: during
  the hold, on the tick it ends, or later because the guest registered late or the
  assignment timeout is longer than the hold. A guest of unknown age counts for
  nothing. A stall is dated by its guest's own assignment deadline, so a reclaim the
  scheduler plans again tick after tick (its commit failed), or again after a tick an
  unavailable observation blocked, is one stall with one date however long it lasts.
  A job running here refutes every stall dated before it, so reclaims still planned
  when that job ends are not new evidence either. A tick whose plan an observation
  blocked feeds the hold nothing.
- **A false first hold costs 15 minutes**, the same cap ADR 0094 accepts for one
  job. A false hold that follows an earlier one, with no job run between them, can
  last 30 minutes and then 60, because it escalates. Any job running here lifts it.
- **An instant before the hold began ends it**, so a clock correction cannot extend
  a refusal.
- **The state is in memory.** A daemon restart forgets a hold, and the node takes
  work again until the next pair of stalls. That fails toward serving, as the
  pre-#558 fleet did.
- **It is not configurable**, like `EmptyExitBackoff`. A zero policy holds nothing.

### Measured

- Issue #558 replay (`TestIssue558AStalledNodeStopsTakingWorkAndSaysSo`): two stalls
  hold the node at the first deadline, and both jobs arriving during the hold go to
  the idle sibling instead of being captured.
- The outage ends (`TestIssue558AStallHoldLiftsByItselfOnceGuestsWorkAgain`): the hold
  ends after 15 minutes with no operator, the bound jobs run here, and a later job
  is taken here.
- Guests taken a few ticks apart, so a second pair stalls inside the first hold
  (`TestIssue558StallsDuringAHoldDoNotRenewIt`): the first hold ends at 15 minutes
  and the node probes before it holds again.
- ADR 0094's refused-image replay (12 jobs, two simulated hours) launches **12**
  guests instead of 28: the first wave and one probe wave after each of the first
  two holds.
- A busy healthy node never holds (`TestIssue558AHealthyNodeNeverHolds`), and the
  full simulation suite and fuzz corpus pass unchanged.
- With a 25-minute assignment deadline, guests taken just before the first hold
  stall after it ends (`TestIssue558AGuestTakenBeforeTheHoldIsNotItsProbe`): the
  node takes a new guest and holds again only once that guest reaches its deadline.

## Consequences

- **A job already bound here still waits.** Withdrawal cannot move it (ADR 0047). In
  the incident the two captured jobs would still have needed a cancel and rerun. The
  hold stops the next ones being captured, and names the fault.
- **A node-wide fault pauses every platform on the node.** A Mac mini whose egress
  is gone cannot run macOS jobs either.
- **A one-platform fault also pauses the other platform while it is idle.** The
  owner accepted this cost on 2026-12-17 rather than add a per-platform axis. A
  refused Linux image on a mixed node holds the node whenever no macOS job is
  running at the second stall, and macOS arrivals wait out that hold (15 minutes,
  escalating to 60 if no macOS job runs between holds) unless a sibling serves them.
  A macOS job that does run ends the hold at once. In the simulation
  (`TestIssue558AOnePlatformFaultPausesTheOtherWhileItIsIdle`: a refused Linux image,
  12 Linux jobs, five macOS jobs spread over two hours) every macOS job runs, and
  the longest waits 32.5 minutes. Before this rule, macOS was unaffected.
- **A fault upstream of every node holds every node.** A GitHub-side dispatch
  incident that stalls guests everywhere at once holds each node, and they escalate
  together with no sibling to serve. Once GitHub recovers, the fleet can stay closed
  for the rest of the current hold (up to 60 minutes); before this rule, ADR 0094's
  15-minute per-demand backoff bounded that wait. A job starting on any node in a
  probe window ends that node's hold at once.
- **Observe and shadow modes compute the hold** as they compute an update drain, and
  publish the refusal. They perform no effects, so it changes nothing there.
- **`fleet.v1`**: `stalled assignments` is a new, additive `admissionReason` value.
  No field changes.

## What was deliberately not built

- **No probe of guest egress.** A `tart exec` into a live guest per tick is what
  #478 forbids. A host-side check of the route table names one cause (a VPN), is
  per-platform, and cannot prove the guest's path.
- **No read of GitHub's per-runner `online` status.** It would tell "never connected"
  from "connected and idle" directly, at the cost of a REST call per runner per tick
  against the installation budget (ADR 0065). The stall needs no new observation.
- **No per-platform hold.** It would need a new scheduler axis: stalls, running jobs
  and the refusal itself would all be counted per platform. The cost of not having
  it is bounded and measured (above): an idle platform waits out at most one hold
  per cycle, and any of its jobs that runs ends the hold. The owner chose that cost
  over the axis on 2026-12-17.
- **No configuration knob.**
