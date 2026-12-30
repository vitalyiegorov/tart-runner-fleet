# Local admin API (`fleet.v1`)

The admin API is local and served over a Unix socket created with
mode `0600`. It is read-only apart from exactly one guarded mutation
(`POST /v1/operations/discharge`), which is registered only on that private
socket and never on the loopback health listener. Its parent directory is created with mode `0700`; a regular file,
foreign-owned socket, relative path, non-canonical path, or oversized Unix path
fails closed. A stale socket owned by the current user is safely replaced.

`fleet run` keeps the existing loopback health/Prometheus listener for
monitoring, while the operator commands default to the Unix socket.

## Endpoints

- `GET /v1/status`: coherent immutable status envelope.
- `GET /healthz`: liveness probe.
- `GET /readyz`: readiness with bounded reason codes.
- `GET /metrics`: Prometheus text exposition.
- `POST /v1/operations/discharge`: the one guarded mutation; private socket only.
- `GET /v1/traffic?sinceSeconds=N`: per-job guest network accounting (ADR 0080);
  private socket only. Read-only. `N` is 1 to 2592000 (30 days); anything else
  is 400. An unreadable store is 503, never an empty answer. The `Traffic`
  envelope carries `data.since`, `data.truncated` (more than 1500 samples in the
  window; only the newest are returned), `data.totals[]` (`repo`, `workflow`
  without its `@ref`, `profile`, `jobs`, `measuredJobs`, `unmeasuredJobs`,
  `receiveBytes`, `transmitBytes`, largest receive first) and `data.jobs[]`
  (`instance`, `repo`, `platform`, `profile`, `scaleSetId`, `runId`,
  `workflowRef`, `job`, `startedAt`, `sampledAt`, `measured`, and either
  `receiveBytes`/`transmitBytes` or an `unmeasured` reason: `exec_failed`,
  `exec_timeout`, `unreadable`, `no_command`, `no_reading`). A daemon older than this route
  answers 404.
- `GET /v1/failed-jobs?sinceSeconds=N`: the jobs that are not known to have
  passed on this node, which `fleet lost-jobs` checks with GitHub (ADR 0113). The window, the
  limit and the errors are those of `/v1/traffic`. The `FailedJobs` envelope
  carries `data.since`, `data.truncated` and `data.jobs[]`, newest first:
  `endedAt`, `repo`, `runId`, `job`, `result` (`unknown` if it never
  arrived), `instance` (absent for a job that
  waited 24 hours without a runner) and `drain` and
  `drainedAt`, the drain phase that ended the runner and when it began.

All other methods return 405 and all unknown paths return 404. Responses are
`Cache-Control: no-store`. Status includes an `ETag` backed by a monotonic
in-memory revision so future watch clients can use conditional polling.

## Status envelope

```json
{
  "apiVersion": "fleet.v1",
  "kind": "Status",
  "generatedAt": "2026-07-12T20:00:00Z",
  "revision": 42,
  "data": {
    "controllerVersion": "v0.1.0",
    "controllerMode": "shadow",
    "hostMode": "linux",
    "lastLoopTick": "2026-07-12T20:00:00Z",
    "lastSuccessfulTick": "2026-07-12T20:00:00Z",
    "live": {"ok": true, "reasons": []},
    "ready": {"ok": true, "reasons": []},
    "healthy": {"ok": true, "reasons": []},
    "hostPressure": {
      "availableMemoryMiB": 10240,
      "freeDiskGiB": 203,
      "freeInodes": 56931520,
      "totalInodes": 61054976,
      "swapUsedMiB": 0,
      "swapOuts": 0,
      "swapOutRatePerSecond": 0,
      "swapOutRateObserved": true,
      "cpuIdlePercent": 54,
      "loadAverage": 3,
      "admissionAllowed": true,
      "admissionReason": "capacity available",
      "admissionSince": "2026-07-12T19:42:10Z"
    },
    "policy": {
      "policyDigest": "0f3c1d9a4b77e1c2d8a5b6f30e91a2c47d5e8b09c1f2a3b4c5d6e7f809a1b2c3",
      "hostBudget": {"cpu": 10, "memoryMb": 20480},
      "macosBurst": {
        "enabled": true,
        "admissionPolicy": "shared",
        "mixedPlatformAdmission": true,
        "mixedProfileCohorts": false,
        "nestedVirtualization": false,
        "builder": {"cpu": 8, "memoryMb": 12288, "maxActive": 1},
        "maestro": {"cpu": 4, "memoryMb": 7168, "maxActive": 2}
      },
      "pollSeconds": 20,
      "canonicalJobInventory": false,
      "serialLogEnabled": false
    },
    "queues": [],
    "instances": [],
    "observations": [],
    "operations": {
      "retrying": 0,
      "dead": 1,
      "failures": [
        {"kind": "deregister", "code": "deregister:runner_busy", "count": 1, "attempts": 835}
      ],
      "deadLetters": [
        {
          "operationId": "op-ea9b705d234ad29f14e79b6d",
          "kind": "deregister",
          "code": "deregister:runner_busy",
          "resourceId": "trf-maestro-096ffcb3a52d8624",
          "attempts": 835,
          "parked": true
        }
      ]
    }
  },
  "warnings": []
}
```

`observations[].detail` of a session that failed without an HTTP status can end with the
cause: `session_create_failed cause=dns`. Match the start of the field, not all of it.

`healthy` is the weaker of the two liveness predicates (ADR 0052): the daemon is
ticking, its store is writable, and every critical observation is either fresh or
stale for exactly one reason — this node withdrew the sessions behind it under
ADR 0047 because it could not admit (`observations[].detail: "session_yielded"`).
`ready` is unchanged and strictly stronger: healthy **and** admitting. A node
under its disk reserve reports `ready.ok: false` with `healthy.ok: true`, which
is the state its own release transaction gates on. The field is additive and is
absent on daemons older than ADR 0052; a client reading it from such a daemon
must fall back to `ready`, never to a pass. `fleet status --require-healthy`
exits 5 unless `healthy.ok` is true, exactly as `--require-ready` does for
`ready.ok`. `/readyz` keeps its readiness meaning.

`hostPressure.admissionSince` is when the current `admissionAllowed` /
`admissionReason` state began: the tick on which the gate last opened, closed,
or changed its refusal reason (issue #436). It dates the admission decision
and its reason, not the session-yield clock: a refusal whose reason changes
while admission stays closed advances this field without restarting yield.
Read flapping from the `admission gate opened` / `closed` log lines. The field
is additive and absent on daemons that predate it and
before the daemon has observed its host.

`hostPressure.swapOutRatePerSecond` and `hostPressure.swapOutRateObserved` are
the swap guardrail's deciding signal. Admission is refused only when
`swapUsedMiB` exceeds the configured ceiling **and** the host is measurably
paging out, so `swapUsedMiB` alone cannot reproduce the decision, and `swapOuts`
is cumulative and undifferenceable from a single document. `swapOutRateObserved:
false` means the rate could not be measured — no prior sample, a non-advancing
clock, or a counter reset by a reboot — and the guardrail fell back to the level
alone; it never means a quiet host. Both fields are additive and are absent on
daemons that published only the level. The same two facts are exported as
`fleet_host_swapout_rate_pages_per_second` and
`fleet_host_swapout_rate_observed`.

`hostPressure.memoryStallPercent` and `hostPressure.memoryStallObserved` are the
memory stall that corroborates swap pressure (issue #480, ADR 0102): Linux PSI
`some avg10` from `/proc/pressure/memory`, the share of the last ten seconds in
which a task waited on memory. With the stall observed, swap over the ceiling at
a swap-out rate below `swapOutHardPagesPerSecond` (or unmeasured) refuses only
when the stall is also at or above `memoryStallPercent`; at or above the hard
rate the stall is not consulted.
`memoryStallObserved: false` is a host that does not report one (macOS, a
kernel without PSI), on which the level and the rate decide alone; it never
means a quiet host. Both fields are additive. The same two facts are exported
as `fleet_host_memory_stall_percent` and `fleet_host_memory_stall_observed`.

`hostPressure.swapTotalMiB` is the host's configured swap (issue #546,
[ADR 0103](adr/0103-admission-keeps-a-swap-reserve.md)), so
`swapTotalMiB - swapUsedMiB` is the free swap the `swap reserve` decides on.
`0` is a host with no fixed swap total (no swap configured, or macOS, which
grows swap on demand), to which the reserve does not apply. The field is
additive, and a daemon older than it also reports 0. The same fact is exported
as `fleet_host_swap_total_mib`.

`scopeQueues[].tiers` is the priority-tier breakdown of one scope's queue: the
tier each waiting demand was classified into, its depth, and its oldest enqueue
time, ordered highest tier first. `default` is the tier every unmatched demand
lands in. The array is additive and is absent both on daemons older than the
feature and on a fleet that declares no tier, so an absent key means "no policy
declared", never "no demand" (ADR 0037).

`policy` is this node's declaration of the load-bearing configuration it is
running with: a bounded, credential-free projection of its effective settings
plus `policyDigest`, the hex sha256 of the canonical encoding of the rest of the
object (ADR 0053). It exists so "what is this node configured with" is answerable
from the same document that answers "what is this node doing" — until issue #304
the only way to read another node's settings was to open its file over SSH, and
one node running for weeks without `macosBurst.mixedPlatformAdmission` while its
peer had it was invisible to every check either node ran.

`policy.macosBurst.maestro` is the 4 vCPU `compact` profile. Its key keeps the
old name because the contract preserves field names and the policy digest covers
them; the configuration file spells it `compact`
([ADR 0091](adr/0091-the-macos-4x7-profile-is-compact.md)).

Three rules hold for everything inside it, and a consumer may rely on all three:

- **It is bounded and load-bearing.** Only settings a scheduling, admission, or
  placement decision reads appear. It is not the configuration file.
- **No credential and no per-host path is ever part of it.** Client and
  installation identifiers, keychain names, private-key files, the state
  directory, socket paths, base VM names, and the serial-log directory are all
  excluded; the serial-log *posture* is published as the boolean
  `serialLogEnabled`.
- **Nothing is omitted.** Every projected key is present whatever its value, so
  an unstated `mixedPlatformAdmission` is published as `false` — the value the
  scheduler actually reads — rather than as a gap. A key that is **absent from
  the object entirely** means the publishing daemon does not project it at all;
  it never means the node has the setting off.

The encoding is deterministic, so two nodes running the same policy produce the
same digest and can be compared by its twelve-character prefix alone. The whole
field is additive and absent on daemons older than ADR 0053; absence is silence,
never agreement. `fleet config policy` accepts these documents directly and names
the keys two nodes disagree on.

`operations.failures` explains the counts. Each entry pairs an operation kind
with one closed-vocabulary failure code — `<stage>` or `<stage>:<reason>`, for
example `deregister:runner_busy`, `deregister:runner_forbidden`,
`deregister:runner_scope_unresolved`, or `unclassified` — plus how many
operations share it and the worst attempt count among them. Persisted upstream
text is never rendered. The field is omitted while nothing is failing and is
absent on daemons that published only the counts.

`occupancy` reports how long each live instance has held its profile's resource
vector, and `occupancyCheck` is the derived judgement `fleet doctor` renders:

```json
"occupancy": [
  {
    "instance": "trf-xl-05bbe1c83f21fcd6",
    "profile": "xl",
    "repo": "rnw-community/rnw-community",
    "cpu": 6,
    "memoryMiB": 12288,
    "ageSeconds": 4500,
    "budgetSeconds": 2700,
    "warned": true,
    "overBudget": true,
    "starvesQueuedDemand": true
  }
],
"occupancyCheck": {"ok": false, "reasons": ["instance trf-xl-05bbe1c83f21fcd6 ..."]}
```

`budgetSeconds` is `0` for a profile with no configured ceiling; `warned` and
`overBudget` are then always `false`, because an unbounded hold cannot be past a
bound. `starvesQueuedDemand` reports that queued work would fit inside the
vector this instance is holding. `helpsSet` appears only on an instance that was
started for a job that waits at another node, and names that node's scale set (ADR
0115): no queue of this node lists the job. `occupancyCheck` fails only on the
conjunction of `overBudget` and `starvesQueuedDemand`: a long job is allowed to
be long, and a deep queue is allowed to be deep, but an over-budget hold with
work waiting that fits it is the 2026-08-09 incident (ADR 0036). The same three
facts are exported as `fleet_instance_occupancy_seconds`,
`fleet_instance_occupancy_budget_seconds`, and
`fleet_instance_occupancy_starving`, each labelled by profile and instance. Both
fields are additive and absent on daemons that measured no occupancy at all.

`guestSilences` reports every instance whose guest has stopped answering the
node's liveness probe (container nodes only, ADR 0111), and `guestLivenessCheck` is the derived judgement `fleet
doctor` renders:

```json
"guestSilences": [
  {
    "instance": "trf-xl-0aacdbcc6653bd8a",
    "profile": "xl",
    "repo": "rnw-community/rnw-community",
    "cpu": 6,
    "memoryMiB": 12288,
    "refusals": 5,
    "silenceSeconds": 120,
    "requiredRefusals": 5,
    "windowSeconds": 90,
    "unresponsive": true,
    "runId": 31939037119,
    "jobId": 93540000001
  }
],
"guestLivenessCheck": {"ok": false, "reasons": ["instance trf-xl-0aacdbcc6653bd8a ..."]}
```

`refusals` and `silenceSeconds` are the measurement; `requiredRefusals` and
`windowSeconds` are the bound this node judges it against, and both are `0` on a
node that probes nothing. Only a refused **transport** is counted: a guest that
answers slowly, and a probe that ran out of its own deadline, both clear the run,
which is what stops a saturated-but-alive guest being probed into a drain.
`unresponsive` is the verdict — both bounds met — and `guestLivenessCheck` fails
on that alone, never on a partial run. `runId` and `jobId` name the job that dies
with the guest; they travel here rather than as metric labels, which are a closed
vocabulary. The measurement is exported as
`fleet_instance_guest_silence_seconds`, `fleet_instance_guest_probe_refusals`,
`fleet_instance_guest_probe_refusals_required`, and
`fleet_instance_guest_unresponsive`, each labelled by profile and instance. Both
fields are additive (ADR 0040). A node that probes nothing, such as a Tart node,
has no rows and no such metrics, and its check passes because nothing was judged.

`emptyExitBackoffs` names queued jobs the fleet stopped launching for back to back, and `emptyExitCheck` is
the judgement `fleet doctor` renders as `empty exits`. Each row has `demand`, `scope`, `profile`, `exits`,
`lastExitAt` and `retryAt`, and each reason starts `demand_empty_exit_backoff`. It affects that job alone.

`imageSignals` is display-only findings about an image generation, each with `name`, `image` and `detail`.
`name` is `image_generation_not_receiving_jobs`, where dispatch elsewhere can also be the cause, or
`runner_version_refused`, which is advisory because a job can write the log it is read from. `fleet doctor`
renders them as `image signals`, which never fails. All of these are additive and absent on an older daemon.
None affects `ready`, `healthy` or a launch decision beyond the one held job (ADR 0094).

`reservation` names the aged global-FIFO head the scheduler is standing capacity
by for, and `reservationCheck` is the derived judgement `fleet doctor` renders:

```json
"reservation": {
  "demand": "c/repo/1009/1/500009", "repo": "c/repo", "profile": "xl",
  "cpu": 6, "memoryMiB": 12288, "slots": 1,
  "heldSeconds": 780, "axis": "repository_cap"
},
"reservationCheck": {"ok": true, "reasons": []}
```

`axis` is the operator's whole diagnosis and is a closed vocabulary: `vector`
(the head's resource vector does not fit the starvation envelope, so it waits on
live instances to release), `repository_cap` (the vector fits and the head's own
repository is at its cap, so it waits on one of that repository's instances to
exit and freeing CPU cannot hasten it), `both`, `none` (no axis refuses the head
— the fleet is holding a turn for work it could have started), or empty when the
plan judged nothing because its observation was unusable.

`reservationCheck` fails on `none` held longer than the queue SLO, and on
nothing else. A reservation costs the fleet a turn and one repository slot, never
a vector: ADR 0017 released the vector on the resource axis,
[ADR 0038](adr/0038-a-cap-held-reserved-head-lends-its-vector.md) on the
repository-cap axis, and
[ADR 0045](adr/0045-a-reservation-withholds-order-not-a-vector.md) deleted what
was left of the withholding. `lendsVector` was published here until ADR 0045 and
is gone rather than pinned to `true`.

The same facts are exported as `fleet_reservation_held_seconds` and
`fleet_reservation_vector_cpu` (labelled by profile) and `fleet_reservation_axis`
(labelled by the closed axis vocabulary, every value emitted on every scrape).
`fleet_reservation_lends_vector` is removed for the same reason. The head's
demand key and repository are
deliberately NOT metric labels; they travel in this document only. Both fields
are additive and absent on daemons that published no reservation at all — which
is the condition issue #226 ran in unobserved.

`ingestCheck` reports a scale set GitHub has queued work for that this node's own
broker session has not delivered:

```json
"ingestCheck": {"ok": false, "reasons": [
  "ops/fleet small: GitHub has 1 queued for 4h0m0s that this node's session has not delivered (delivered 0 of 1)"]}
```

Each `scopeQueues` row carries the two terms the finding is computed from:
`delivered` is what that set's own broker session handed the node, `observed` is
what GitHub's REST view says is queued for it, and `jobs` is the larger of the
two. **The larger is the right number to schedule against and the wrong number to
diagnose with** — taking the maximum is exactly what made this invisible, because
the divergence is absorbed into a correct-looking count.

A row also carries `sharedLabels`. Under
[ADR 0034](adr/0034-a-node-serves-the-scale-sets-it-owns.md) GitHub may bind a
job matching shared labels to either node, so undelivered work on such a set is
not evidence of a fault *here* — the finding names the sibling rather than
blaming this node. It is still reported, because work no node has taken for
longer than the queue SLO is a fleet-level fact.

The check waits for the queue SLO before saying anything: a set mid-delivery
diverges for seconds on every ordinary tick.

It exists because on 2026-08-26 `trf-fleet-small` received no job for four hours
while a matching job sat `queued` on GitHub the whole time, and every signal read
healthy from the node's own chair (issue #292). The session's observations were
`fresh` — it polled fine, it simply got nothing. The node's queue for the profile
was `0`, so the queue SLO had nothing to breach. `fleet doctor` returned PASS.
The only observer who could notice was on GitHub's side: a human, hours later.

`parkedScaleSets`, `parkedScaleSetsAuditedAt` and `parkedScaleSetCheck` report
the runner scale sets that exist on GitHub for a configured scope and that this
node does not serve:

```json
"parkedScaleSets": [
  {"scope": "suuudokuuu", "id": 7, "name": "trf-sudoku-builder-studio",
   "assigned": 2, "busy": 2, "observedAt": "2026-08-04T18:30:00Z"}],
"parkedScaleSetsAuditedAt": "2026-08-04T18:30:00Z",
"parkedScaleSetCheck": {"ok": true, "reasons": [
  "suuudokuuu scale set 7 (trf-sudoku-builder-studio) is parked here and holds 2 assigned job(s) and 2 busy runner(s) with no runner registered: it may be stranded, or a sibling may be serving it; audit every node before cancelling a run or binding the set"]}
```

**`parkedScaleSetCheck.ok` is `true` whenever an audit has run, and its reasons
carry the evidence** (ADR 0054 amendment, 2026-09-21). A node reads GitHub's
per-set statistics from its own chair and cannot tell a stranding from a
sibling's ordinary backlog: on 2026-09-21 three sets bound on the mac mini read
`assigned>0 busy>0 registered=0` from the Linux node while their jobs were merely
queued behind the mini's capacity. A consumer must treat a reason line as
evidence to correlate with every other node's, never as a verdict.

All three are additive and absent on a daemon that predates them, which is what
`EffectiveParkedScaleSetCheck()` exists for. **`parkedScaleSetsAuditedAt` is
load-bearing by its absence**: it is nil until an audit completes, and an
observe-mode daemon never audits at all, so a consumer must render its absence as
*not audited* rather than as health. A check that cannot tell "nothing is parked"
from "nobody looked" is the PASS that stood over issue #164 for 4.5 hours while
two jobs sat assigned to a scale set no daemon polled.

`parkedScaleSets` carries only the PARKED sets, not an inventory: a set this node
serves is already described by `scopeQueues`, the observations and every other
check. A parked set holding nothing is still listed and is never a reason — under
[ADR 0034](adr/0034-a-node-serves-the-scale-sets-it-owns.md) it is very often a
sibling node's, and this node cannot read a sibling's configuration
([ADR 0054](adr/0054-a-parked-scale-set-is-audited-not-trusted.md)). The same
counts are exported as `fleet_parked_scale_set_assigned_jobs` and
`fleet_parked_scale_set_busy_runners`, labelled by scope and scale set; a node
that has not audited exports neither series at all.

`strandedScaleSets` is the other half of the same audit, and unlike the parked
rows it is a **verdict**: a set this node SERVES that GitHub reports as holding
work with no registered runner, for which this node holds no instance, and whose
reading has stood longer than `timeouts.boot` (issue #336,
[ADR 0056](adr/0056-a-stranded-bound-scale-set-is-recreated.md)). Every row also
appears as a reason on `ingestCheck`, which is `ok: false` while one stands.

```json
"strandedScaleSets": [
  {"scope": "budgie", "id": 17, "name": "trf-budgie-linux-amd64-4x8", "profile": "linux-4x8",
   "assigned": 3, "busy": 3, "holdingSince": "2026-09-21T08:00:00Z",
   "observedAt": "2026-09-21T12:00:00Z",
   "reason": "budgie scale set 17 (trf-budgie-linux-amd64-4x8) is bound here and has held 3 assigned job(s) and 3 busy runner(s) for 4h0m0s with no runner registered and no instance on this node, and the node's queue for it is empty: GitHub is delivering nothing for this set -- recreate the set (`fleet scale-sets recreate trf-budgie-linux-amd64-4x8 --config <path> --confirm recreate-scale-set --reason <text>`) and restart the daemon"}]
```

The field is additive, absent on a daemon that predates it, and absent on a
healthy node. Its absence therefore means *no finding or no detector*, never
*audited and clean* — that is what `parkedScaleSetsAuditedAt` beside it is for.
The remedy is `fleet scale-sets recreate`; see `docs/OPERATIONS.md`.

`membership` and `membershipCheck` are additive fields
([ADR 0063](adr/0063-an-absent-nodes-work-is-adopted-a-failing-node-excludes-itself.md)). Both are present only on an authority node whose
configuration declares `membership`; `membershipCheck` is published as passing
everywhere else. `mode` is `stationary` or `roaming`. `state` is the worst
stage of any bound set: `serving`, `probation`, `healing` or `excluded`.
`bindings[]` lists only the sets that are not serving. The check fails only for
an excluded set, and its reasons carry one sentence per non-serving set.

```json
"membership": {"mode": "roaming", "state": "excluded", "bindings": [
  {"scope": "knee", "scaleSetId": 19, "stage": "excluded", "since": "2026-10-16T08:30:00Z",
   "exclusions": 1}]},
"membershipCheck": {"ok": false, "reasons": ["knee scale set 19 is excluded since 2026-10-16T08:30:00Z (exclusion 1): ..."]}
```

`attempts` and `exclusions` are omitted when zero. An absent `membership` means
no membership is declared or the daemon predates it, never "every set
serving". The metric `fleet_membership_scale_sets{stage}` carries the count of
sets in each non-serving stage, and is exported only where `membership` is.

`admissionCheck` says whether this node is taking work at all, and when it is not,
which guardrail refused it and by how much:

```json
"admissionCheck": {"ok": false,
  "reasons": ["node is admitting no work: disk reserve (disk 58 GiB free, floor 60)"]}
```

It **passes with a margin** rather than silently: an admitting node reports the
guardrail with the least fractional headroom (`nearest floor: disk 72 GiB free,
floor 60`), so a slide toward a floor is readable before it arrives. Headroom is
always a fraction of the limit rather than a raw distance, so guards measured in
gibibytes, mebibytes and load average are comparable at all.

A blocked node reports the guard its **own** `admissionReason` names, because
that is the one that refused it — not whichever guard happens to be tightest.
A floor the operator never configured is not rendered: a node with no disk floor
is not zero GiB away from one.

`freeInodes` and `totalInodes` are additive `fleet.v1` fields (issue #423,
[ADR 0083](adr/0083-admission-keeps-an-inode-reserve.md)). They describe the same
storage that `freeDiskGiB` measures. On a Linux container node that is `/` and the disk
podman stores on: each value comes from the tighter one, and the reason names its mount
(`disk 4 GiB free on /srv, floor 20`). A refusal for lack of inodes reads
`node is admitting no work: inode reserve (inodes 0 free of 60850176 (0.0%)
on /, floor 5%)`. A `totalInodes` of 0 means the filesystem has no fixed inode limit
(btrfs). The inode floor does not apply to it, and no inode margin is rendered.
It is not an unread value. A daemon older than this field also reports 0.

A `swap reserve` refusal reads `node is admitting no work: swap reserve (swap 0
MiB free, floor 1024)`.

`stalled assignments` is an additive `admissionReason` value (issue #558,
[ADR 0105](adr/0105-a-node-whose-guests-stop-starting-jobs-holds.md)). It is not a
host guardrail: the node refuses new work because its guests registered but never
started two different jobs it took. The row reads `node is admitting no work:
stalled assignments`, followed by the nearest guardrail margin. No swap margin is rendered for a host whose
`swapTotalMiB` is 0 or below the `minFreeSwapMb` floor.

The field is additive and absent on daemons that predate it, and absence is
reported as passing — a daemon that cannot say whether it is admitting has not
said that it is refusing, and inventing a failure from silence would fail every
node during a rolling update. `fleet doctor` distinguishes the two in words
(`not reported by this daemon`).

It exists because on 2026-08-25 the mac studio starved the whole fleet for about
two and a half hours with `admissionAllowed: false` and
`admissionReason: "disk reserve"` sitting in this document, while `fleet doctor`
reported 10 of 11 checks OK and named only the downstream queue-SLO symptom
(issue #286). A refusal is a finding, not a status field: a breached queue SLO
has a dozen causes and this has exactly one, so reporting the symptom sends an
operator to the scheduler for a host-pressure condition.

`envelope` is the admission capacity that same tick computed, and it is the other
half of the reservation's diagnosis: the axis says WHY a head was refused, and
this says what it was refused AGAINST.

```json
"envelope": {"cpu": 2, "memoryMiB": 9216, "slots": 3,
             "agedCpu": 6, "agedMemoryMiB": 9216, "agedSlots": 4}
```

`cpu`/`memoryMiB`/`slots` is what young work is offered. `agedCpu`/`agedMemoryMiB`/
`agedSlots` is what a demand past the fairness age is judged against, and it is
larger by exactly the advisory CPU-idle clamp that aged work does not pay. **A
`vector` hold is read against the aged vector, never the young one.**

The field is additive and absent both on daemons that predate it and on a tick
whose observation was unusable — a tick that judged nothing publishes no
envelope, because a zero row would read as "no capacity" when the truth is "not
judged". It is diagnostic only: nothing reads it back, and it is excluded from
the plan identity, so publishing it moves no ADR 0031 corpus digest.

It exists because issue #263 was six configuration knobs of archaeology. The mac
studio held a `vector` reservation for 75 minutes for a 2 CPU / 4096 MiB head
that, by every published number, fitted. Reconstructing the real envelope by hand
over SSH needed `hostBudget`, `maxLinuxWhenMacosIdle`, the static-or-elastic
capacity model, the guard clamps and the live cohort — and still reached the
wrong conclusion. The true cause was one level up (a missing
`mixedPlatformAdmission` on that node sent every tick down a lane that planned
nothing), which the envelope alone would not have named — but it would have ended
the arithmetic argument in one line instead of hours.

`operations.deadLetters` names the individual operations that have stopped
retrying, because a count is not actionable: discharging one requires its
identity. `parked` reports that nothing will advance the resource without an
operator — no operation for it is pending or claimed, and its owned VM is observed
stopped. `fleet update` discounts a parked resource from its quiescence gate and
nothing else; a running VM always defers a release. The field is omitted while
nothing is parked and is absent on older daemons.

### The LAN cache gate

```json
"cacheGate": {
  "url": "http://192.168.1.64:3017/",
  "verified": true,
  "probedAt": "2026-11-05T12:00:00Z",
  "npmRegistry": "http://192.168.1.64:3017/npm/",
  "npmReady": true,
  "npmProbedAt": "2026-11-05T12:00:01Z"
},
"cacheGateCheck": {"ok": true, "reasons": []}
```

`cacheGate` is the latest answer to whether the gate this node's guests use proved it is
ours (ADR 0078), and `probedAt` is when that proof was asked. An empty `url` means the node
configures none.

`npmRegistry`, `npmReady` and `npmProbedAt` are additive (ADR 0093):

- `npmRegistry` is the **configured candidate** a guest may be given. It is published even
  when the host's probe fails.
- `npmReady` is the **last host-side probe** of the gate's npm route, and `npmProbedAt` is
  when it ran. That is a separate moment from `probedAt`, and each failure reason names the
  time of its own probe.

None of them says what a guest was given. A guest also asks the route from its own network
and can stay direct while `npmReady` is true, and a guest whose image has its own
`~/.npmrc` is left alone. All three are absent on a node that configures no npm cache, so
an absent `npmReady` means *no npm cache here*, never *not ready*.

`cacheGateCheck` fails with `cache gate unreachable` or `npm cache not ready`, and no
health or readiness check does, because guests going direct is working as designed.
Both objects are absent on a daemon that has not published, which
`EffectiveCacheGateCheck()` exists for.

### OOM protection

```json
"oomProtection": {"runsContainerGuests": true, "guestOomScoreAdj": -239, "requiredOomScoreAdj": -239},
"oomProtectionCheck": {"ok": true, "reasons": []}
```

`oomProtection` is additive (issue #548,
[ADR 0104](adr/0104-linux-guests-rank-below-root-services-for-the-oom-killer.md)).
`guestOomScoreAdj` is the `oom_score_adj` the daemon runs at, which its containers
and job steps inherit. `requiredOomScoreAdj` is the highest value at which a guest process the size of the
largest Linux profile scores below every process at 0 or above, from the node's
configuration and the `/proc/meminfo` read when the document is generated. It sizes a
strong preference, not a guarantee: the kernel counts a process's whole resident set,
including file pages charged to another cgroup, so a guest can score above its
container's limit (ADR 0104). The status ETag covers it, so a 304 never serves a stale
target. Each is absent when it
could not be read, never 0.
`runsContainerGuests` is false on macOS and on a Linux node with no backend, where the
check passes as not applicable. `oomProtectionCheck` fails while a container node's
value is above the target, is -1000 (both name the setup command), or either is unknown;
no health or readiness check does. Both are absent on a daemon that has not published,
which `EffectiveOOMProtectionCheck()` exists for.

## Guarded mutation

```
POST /v1/operations/discharge
Content-Type: application/json

{
  "operationId": "op-ea9b705d234ad29f14e79b6d",
  "instanceId": "trf-maestro-096ffcb3a52d8624",
  "reapInstance": true,
  "confirm": "discharge-dead-letter",
  "reason": "GitHub 422 runner_busy: permanent registration leak"
}
```

```json
{
  "apiVersion": "fleet.v1",
  "kind": "DischargeResult",
  "operationId": "op-ea9b705d234ad29f14e79b6d",
  "instanceId": "trf-maestro-096ffcb3a52d8624",
  "operationDischarged": true,
  "instanceReaped": true,
  "vmDeleted": true
}
```

The confirmation token and reason are part of the wire contract, not client
decoration: the daemon refuses an unconfirmed or unexplained mutation whatever
sent it, refuses it entirely outside authority mode, and audits every attempt with
both identities and the reason. Request bodies are bounded to 8 KiB.

A refusal is a bounded document with one closed-vocabulary code and never any
upstream text:

```json
{"apiVersion": "fleet.v1", "kind": "Refusal", "code": "vm_running"}
```

`unknown_operation` answers 404, `not_authority` 403, `invalid_request`,
`unconfirmed`, and `reason_required` 400, `store_unavailable`,
`vm_state_unknown`, and `vm_delete_failed` 503, and every other code 409. The
complete list, and the ordering guarantee between the durable row and the VM, are
in [`docs/OPERATIONS.md`](OPERATIONS.md).

DTOs are intentionally separate from domain and persistence structs. New
optional fields may be added within `fleet.v1`; removals, renames, changed enum
semantics, or changed units require a new API version. Clients reject unknown
API versions rather than guessing.

`hostMode` is one of `idle`, `linux`, `macos`, or `mixed`. `mixed` means live
Linux and macOS instances share the configured host resource envelope; it does
not weaken ownership, freshness, or host-pressure admission checks.

## Snapshot semantics

The response is copied from one mutex-protected telemetry snapshot. It cannot
mix queue data from one reconciliation tick with instance data being updated by
another goroutine. Profiles and observation names are bounded configuration
values, never repository/job metric labels.

The host-pressure snapshot is the exact credential-free evidence used for the
latest admission decision. Prometheus exports the same bounded values as
`fleet_host_*` metrics without repository, VM, runner, or job labels. A stale
or unavailable probe still fails scheduling closed through the scheduler
observation; it never fabricates a healthy pressure sample.

The first interface exposes aggregate state needed for safe operation. Exact
demand, instance, operation, reservation, and plan read models will be added as
bounded, paginated `fleet.v1` resources after their coherent SQLite read
transaction is implemented. `fleet` will not bypass that work with direct DB
queries.
