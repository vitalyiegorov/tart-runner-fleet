# ADR 0099: Opt-in recovery of runs GitHub never assigned

## Status

Accepted for implementation, #520; no operational promotion. Amends ADR 0098's
operator-only remedy. ADR 0034's independent node boundary remains intact.
Amended by ADR 0115: an `assigned=0` counts once it has stood for more than five minutes.

## Decision and evidence

Four observed cancel/rerun recoveries delivered jobs in about 60 seconds, whereas
GitHub's own requeue took 74 minutes to 2.5 hours. Reuse ADR 0098's exact candidate
predicate, audit freshness, routing and durable demand correlation. Do not add a
standing offer: #297 showed busy-node assignment can strand work for 11 hours.

`github.orphanRequeue.mode` is `off` by default. `observe` performs fresh REST
safety checks and reports the intended action without mutation. `act` runs only
in daemon authority mode, additionally requiring the installation token's granted
`actions: write` permission. Shadow, canary and daemon observe gain no authority. Only configured observe/act
recovery that cannot execute in this daemon publishes an inactive finding; unset
and off remain silent.

Candidates must be queued for max(queue SLO, configured threshold), default
15 minutes. Every matching local and sibling scale set must have fresh audited
assigned=0 evidence and the local bindings must have no correlated demand.
Rank matching scale-set IDs across the run. Rank k may act at threshold + k ×
cooldown; the lowest goes first, but an offline/off owner cannot block forever.
Recovery audit evidence must be within twice the REST interval or after the job
crossed the threshold. Configured thresholds must cover the audit interval.

Before cancel, read the run and all latest-attempt jobs without ETags, then
repeat both reads. Any observed transition vetoes cancellation. Every queued or
waiting job must be older than the threshold, including GitHub-hosted siblings.
Unknown states and live jobs fail closed. Exclusions match workflow display
names and job names with case-insensitive whole-string * / ? globs, where slash
is ordinary (no character classes or escapes). Budgie's verified workflow names
are Pull Request, Media smoke and Store screenshots; concurrency group names
cannot match these names.

Observe and act use one claim/finish path. All outcomes retain per-run cooldown;
held, excluded and not_rerunnable do not consume the three-per-hour node
mutation budget. Two successful or uncertain mutations exhaust a run's local
lifetime budget; reserved and cancelled_not_rerun count conservatively. An
observed attempt advance retains the rerun charge. GitHub run_attempt >= 3 independently vetoes
new mutations on every node, including resumes. Doctor reports gave_up for
recovered runs at the cap. A permission-only 403 pauses the scope for an hour, while
Retry-After defers REST via the existing pacing rule.

SQLite migration 16 adds the original run attempt to migration 15's durable
reservation ledger. After accepted cancel, polling/rerun and outcome persistence
ignore caller cancellation and have one-minute bounds. Every unresolved
post-cancel failure or uncertain cancel response becomes cancelled_not_rerun.
Only cancelled_not_rerun records resume automatically, independently of queued
inventory after cooldown and across restart. Each resume must first commit a
fresh hourly admission; the previous row becomes noop while the new row carries
the unfinished lifetime reservation. A permission-denied resume records
permission_denied at its admission time and atomically restores the original
cancelled_not_rerun reservation. The scope pauses for one hour; after that pause
the cancelled run remains resumable without queued inventory, even if exclusions
have since changed. A denied attempt never counts as a rerun. All hourly charges
remain durable. Stale
reserved rows require the doctor remedy: the daemon cannot prove it sent cancel.
Only the original completed/cancelled attempt can be rerun; a newer attempt counts
as recovered without mutation. A still-active original attempt or a deleted run
(NotFound) terminates as noop. Pre-migration records without attempt evidence
require the doctor command, not a guessed rerun. Doctor prints
gh run rerun <id> --failed -R <repo> for these outcomes and stale reservations.

**Residual race:** GitHub offers no atomic cancel-if-idle API. The final run
read, all final job pages and cancel POST share one 15-second context deadline,
regardless of page count. This bounds the client request window, including local
processing; it supplies no server-side atomicity or finite acceptance-time
guarantee. All observed live jobs veto; an unobserved start in that window can
still be interrupted. These changes cannot satisfy a literal guarantee of never
interrupting a live job.

## Simplicity and proof

1. Remove overengineering: reuse the existing orphan predicate and doctor ingest
   row, transport and token source. No coordinator service or new demand exists.
2. Reduce complexity: one reservation is both durable dedupe and the rate-limit
   accounting entry. Off defaults and existing daemon authority gate bound rollout.
3. Testability: deterministic coordinator, HTTP and SQLite replays cover the
   gates, stagger, ordering, restart and limits. The existing all-gated broker
   simulation characterizes the triggering state; recovery replay models a new
   offer after rerun. This is not evidence of GitHub's upstream contract.

No existing fleet.v1 field or enum changes. Doctor detail is additive text;
no scheduler/capacity policy, deployment or authority promotion changes.

## Issue #526: recovery class safety and audit latency

GitHub-managed runs with event `dynamic` cannot be retried. Decode the run event
on the uncached safety read and return `not_rerunnable` before cancellation in
observe and act mode, including legacy resumes. Immediately before a potential
cancel (or observe verdict), read the workflow without cached evidence and require
state `active`; disabled or unknown states also return `not_rerunnable`. Doctor
names the run and this outcome. It consumes no mutation budget and retains per-run cooldown; the durable
reservation still precedes any possible mutation. No schema migration is needed.

A threshold-aged job with no local vouched demand can request one out-of-cycle
audit when its matching rows fail recovery's stricter age check, including
otherwise fresh rows showing an assignment. The
daemon signals the periodic auditor through a coalescing one-slot wake channel,
and admits extra attempts at most once per max(1 minute, audit interval / 3),
including failed attempts. The ingester owns audits and their health errors;
recovery never waits for network I/O. The periodic cadence remains intact.
Recovery waits for the next reconcile to consume the new evidence; failed audits preserve the
last completed observation and never authorize action. No new configuration,
capacity offer, or authority is introduced.

Ownership returns its blocking reason: `awaiting fresh audit`, `assigned to set N`,
or `sibling owner (rank N)`. Missing readings stay unknown. All existing run/job
checks, stagger, exclusions, cooldown, caps and permission pause remain enforced.

The three review questions: reuse the auditor rather than add another polling
mechanism; one callback and shared rate limit express the latency fix without a
new knob; deterministic HTTP, ledger, coordinator and daemon tests plus the
all-gated broker simulation exercise the safety and recovery paths. These are
fleet defects, not simulation oracle or world-model defects. Observe/shadow
authority limits and fleet.v1 fields remain unchanged.

## Issue #520 follow-up: open-gate recovery guard and missing-audit wake

When an all-gated outage outlasts the orphan threshold (15m), cancelling and
rerunning a run while the local node's bindings are still gated (including
during ADR 0096's reopen window), macOS-stranded, or withdrawn re-orphans the
new attempt into zero capacity, consuming the two-attempt lifetime cap and
permanently stranding the run once `run_attempt >= 3`. Cancelling a queued
orphan therefore requires at least one matching local binding to be actively
offering, reporting `awaiting open gate` otherwise. Offering means the node is
not yielded; the binding holds a live broker session (not suspended, not a
startup open still pending or abandoned, not released by a replacement that
failed to open, not closed); its latest started poll advertised more than the
set already holds; and the latest scheduler tick measured it
`!Gated && !Stranded`. After the gate reopens, recovery waits for a poll
advertising a free slot. A tick that cannot plan keeps the last view for the
advertisement (issue #397) but does not vouch for an offer here. Recovery checks
the local offer again after the uncached GitHub reads, immediately before
cancelling. If the offer closed, it records a non-mutating `held` outcome and
reports `awaiting open gate`.

A `cancelled_not_rerun` resume is not gated. The run is already cancelled, so it
is no longer queued and no node's recovery sees it as an orphan, and the ledger
that remembers it belongs to this node alone (ADR 0034). Holding it behind this
node's gate could strand it for as long as the node stays gated while a sibling
has room for the new attempt, and nothing else would ever rerun it.

When a threshold-aged queued job has no local vouched demand and the node is
offering, but audited assignment coverage is absent or stale (for example after
a failed periodic audit), recovery still signals the existing rate-limited
out-of-cycle audit wake instead of waiting for the next periodic cadence.
Recovery applies its per-job freshness window before evaluating either zero or
positive assignment counts. Doctor continues to use its own audit freshness.
Default `mode: off`, `actions: write` permission requirements, and ADR 0034's
node boundary remain unchanged.

## Amendment, 2026-12-30: the log says what recovery does

The findings were logged at a level the daemon never prints (issue #624), so a run the
fleet cancelled and started again left no line. Now a finding is printed as a warning
(`orphan recovery`) when the reading before did not have it. Printing every reading would
repeat the last ten recoveries for as long as they are in the history. Readings start at
least 30 seconds apart, and one that comes and goes is printed at every second reading at most.
There is no limit per scope on top: it would drop a finding that only one reading has. After a
restart, and after an hour's pause for a missing permission, the daemon prints the history once.
