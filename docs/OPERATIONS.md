# Operations

## Promotion contract

`fleet` supports `observe`, `shadow`, `canary`, and `authority`. Canary and
authority take the kernel lock on `fleet.db.authority.lock` and a renewable
singleton lease ([ADR 0106](adr/0106-the-kernel-decides-who-is-the-controller.md)),
recover expired outbox leases, and stop on lease loss. Canary additionally requires exact scope/profile flags
and runs at most one lifecycle operation concurrently. Promotion is never
implicit: keep the incumbent installed until a real queued job has completed,
deregistered, stopped, and deleted through the Go controller. A machine without an
incumbent has nothing to compare or fall back to: there, typing `start` in
`fleet setup` is the promotion ([ADR 0110](adr/0110-setup-makes-one-mac-a-node.md),
[ADR 0114](adr/0114-setup-makes-one-linux-machine-a-node.md)).

## Self-hosting and bootstrap

For a clean-machine procedure, verified release extraction, first LaunchAgent
installation, updater adoption, and the post-reboot proof, start with
[`INSTALL.md`](../INSTALL.md). For the daily operator cockpit and incident
workflow, use [`USAGE.md`](../USAGE.md).

`vitalyiegorov/tart-runner-fleet` is a first-class target with three concurrent
Linux slots. Its preflight, quality, coverage, race, reproducible-build, release,
and nightly jobs therefore run on ephemeral VMs scheduled by this fleet. There
are no GitHub-hosted fallback runners.

Self-hosting uses a two-generation rule to avoid circular upgrades:

1. Generation N remains installed under launchd and owns scheduling while
   generation N+1 is proposed.
2. Generation N provisions the ephemeral Linux runners that execute N+1's
   complete Required CI and reproducible release build.
3. N+1 is installed as a versioned, immutable candidate outside its source
   checkout. Canonical observe may run beside N because it uses only the
   read-only Actions REST API and opens no scale-set message session.
4. After N stops consuming the affected scale-set sessions, run N+1 shadow
   exclusively. A disposable scale-set canary and rollback drill must pass before an atomic
   launchd authority handoff. Never stop N merely because N+1 was downloaded.
5. Keep the previous binary, launchd plist, configuration, and SQLite files until
   the new generation has survived its soak window. Rollback atomically restores
   that pinned generation; it does not depend on GitHub Actions being available.

If all dynamic runners are unavailable, recovery is deliberately local: restore
the pinned incumbent launchd unit, run `fleet doctor`, and verify one disposable
Linux canary before releasing queued work. A workflow cannot repair a stopped
runner controller because that would recreate the same dependency cycle.

## Observe

Observe validates configuration, migrates/quick-checks the private SQLite WAL,
reconciles durable instance metadata with Tart and host pressure, computes
fail-closed plans, and exposes local health. With
`github.canonicalJobInventory: true`, it also polls the read-only Actions REST
API, persists canonical queued-job evidence, and makes every configured scope's
REST freshness readiness-critical. It opens no official scale-set message
session, acquires no authority lease, and performs no GitHub/Tart mutation, so a
canonical observe candidate may safely run beside the incumbent.

Host admission uses two layers. Exact profile vectors enforce CPU, memory, and
slot envelopes first. A fresh host probe then preserves `minFreeDiskGb`,
`minFreeInodePercent` and `minAvailableMemoryMb`, keeps `minFreeSwapMb` of swap free while tasks
are stalled on memory (the `swap reserve`), treats swap as pressured only when swap used exceeds
`maxSwapUsedMb` **and** the host is paging out at or above `swapOutPagesPerSecond` **and**, on a host
that reports one and below `swapOutHardPagesPerSecond`, memory stall is at or above `memoryStallPercent`,
and treats CPU as
pressured only when both `maxLoadAverage` is exceeded and idle CPU falls below
`minCpuIdlePercent`. Missing values decode to the safe defaults in
`config/fleet.example.json`. Inspect the evidence through `fleet status` or
the bounded `fleet_host_*` metrics; do not infer pressure from queue age alone.

| Guard | Default | Refusal reason | Refuses when |
| --- | --- | --- | --- |
| `minFreeDiskGb` | 60 | `disk reserve` | free bytes on the guest-storage filesystem fall below the floor; a Linux container node measures `/` and the disk podman stores on, and the tighter one decides |
| `minFreeInodePercent` | 5 | `inode reserve` | free inodes fall below that percentage of the filesystem's total, measured on the same disks; not applicable when the filesystem has no fixed inode limit |
| `minAvailableMemoryMb` | 1024 | `memory reserve` | available memory minus the request falls below the floor |
| `maxSwapUsedMb` / `swapOutPagesPerSecond` / `swapOutHardPagesPerSecond` / `memoryStallPercent` | 2048 / 10 / 1000 / 10 | `swap pressure` | swap used exceeds the ceiling **and** either the swap-out rate is at or above the hard rate, or it is at or above the threshold (or unmeasured) **and** the memory stall (Linux PSI `some avg10`) is at or above its threshold or is not reported |
| `minFreeSwapMb` | 1024 | `swap reserve` | free swap (total minus used) falls below the floor **and** the memory stall is at or above `memoryStallPercent` or is not reported; not applicable when the host reports no fixed swap total or has less swap than the floor; `0` turns it off (see the rollback note below) |
| `maxLoadAverage` / `minCpuIdlePercent` | 9 / 5 | `cpu pressure` | load exceeds the ceiling **and** idle CPU is below the floor |

A host whose swap is full cannot page out, so the swap-out rate reads zero
exactly when its last cushion is gone and `swap pressure` stays open. On
2026-11-30 ubuntu-vitalii admitted guests that way and the global OOM killer
took processes in seven CI containers (issue #546,
[ADR 0103](adr/0103-admission-keeps-a-swap-reserve.md)). `swap reserve` closes
that case; the stall keeps issue #480's cold residue open. Linux never drains
swap on its own, so a host whose swap stays full re-closes with `swap reserve`
whenever the stall crosses `memoryStallPercent`. To give it its cushion back,
run `swapoff -a && swapon -a` as root (only with enough available memory to hold
what swap holds), or reboot it.

Every Linux guest is also created with `PIPELINE_JOB_OOMSCOREADJ` set to the
daemon's own `oom_score_adj` (200 for the user unit; 200 if it cannot be read),
so the runner no longer puts job steps 300 above the services beside them. That
is parity, not protection: +200 still counts as a fifth of RAM plus swap, so a
small step outranks a large process at 0 such as `mysqld`. The root-level step
below is what protects running guests.

#### Protecting Linux guests from the host OOM killer

On a Linux node with a podman backend, a one-time root step makes the host OOM
killer strongly prefer every process at `oom_score_adj` 0 or above over a
guest process up to its container's limit (issue #548,
[ADR 0104](adr/0104-linux-guests-rank-below-root-services-for-the-oom-killer.md)).
It lowers the user manager's `oom_score_adj` floor and the fleet unit to a
value sized from the node's largest Linux profile and its RAM plus swap, and
keeps the owner's other user services at 200. Under a global OOM the kernel
then strongly prefers the non-fleet process with the highest score (memory use
plus `oom_score_adj` × RAM-plus-swap pages / 1000) over a CI job step. That
is not always the largest process: a 1 GiB user service at 200 outranks a
7.8 GiB root service at 0. It is a preference sized from the container limit,
not a guarantee: the score counts a guest's whole resident set, including
shared file pages another cgroup was charged for.

`fleet doctor` reports it in the `oom protection` row: `guests run at
oom_score_adj -239 (needs -239 or lower)` when applied. The target is read
from the host's current RAM and swap each time status is published. The row
fails while the value is weaker than the target or is -1000, and then names
the exact command for the node; it also fails when the value or the target
cannot be read. On macOS or a node with no backend it
reads `not applicable`. A node with `"yieldMemory": true` under `executor` accepts the
kernel's own order, in which a job may be ended before another program, and asks for no
protection: the row then reads `needs 1000 or lower`. `fleet setup` writes that, because the
protection takes root and changes the whole machine. Remove the key to be asked for it.

The unit is the one the daemon runs under: `tart-runner-fleet-authority.service`,
`-canary.service` or `-shadow.service`, or `tart-runner-fleet.service` in
observe mode. The size is the largest `memoryMb` in `linuxProfiles` (16384 on
ubuntu-vitalii, 8192 on omarchy). Apply it on each Linux node as the fleet
user, from a checkout of tart-runner-fleet:

```sh
UNIT=tart-runner-fleet-authority.service
LIMIT=16384                                       # largest linuxProfiles memoryMb
SCRIPT="$REPO/deploy/oom-protection/oom-protection.sh"
"$SCRIPT" --dry-run --unit "$UNIT" "$(id -u)" "$LIMIT"   # shows every change
sudo "$SCRIPT" --unit "$UNIT" "$(id -u)" "$LIMIT"
```

The script is idempotent and restarts nothing. It refuses a unit the user's
manager has not loaded, and a user manager that runs with a
`DefaultOOMScoreAdjust` other than 200. Only one run may hold the host-wide lock at a time; a second
fails at once. Every check passes before anything changes. It records the
manager's current value, writes three
root-owned drop-ins, reloads systemd and gives the running user manager the
new value. The daemon takes it at its next restart, which is the next release
update; containers started before then keep their value until they finish.
Rerun the script when a larger profile is added or the host's RAM or swap
changes.

To undo it, pass the same unit:

```sh
sudo "$SCRIPT" --unit "$UNIT" --undo "$(id -u)"
```

Undo with nothing recorded changes nothing. Otherwise it removes the drop-ins
and gives the user manager back its recorded value. `$UNIT` returns to 200 at
its next restart (the next release update); until then it, and anything else
the manager started meanwhile, keeps the lower floor.

To disable only the reserve, set `minFreeSwapMb` to `0`. Releases older than
issue #546 decode `fleet.json` strictly and reject the key even at `0`, so to
roll back to one, remove the `minFreeSwapMb` key first, then deploy the older
binary; that also reverts the `PIPELINE_JOB_OOMSCOREADJ` code.

Free bytes do not show whether a file can be created. On 2026-10-25,
ubuntu-vitalii had 29 GiB free and no inode left. It kept admitting guests, and
every one failed with `No space left on device` (issue #423,
[ADR 0083](adr/0083-admission-keeps-an-inode-reserve.md)). The inode reserve is
checked after the disk reserve, so a node out of both is reported as
`disk reserve`. `fleet status` prints `inodes N% free` beside the free bytes.
`fleet doctor` names `inode reserve` and the count against its floor, and on Linux
the mount that is short (`inodes 1000 free of 100000 (1.0%) on /srv, floor 5%`). Both
values are also exported as `fleet_host_free_inodes` and
`fleet_host_total_inodes`.

A filesystem that allocates inodes on demand, such as btrfs, reports a total of
zero (`df -i` prints `0 0 0 -`). That total means there is no limit to run out
of, so the guard does not apply, and status prints `inodes n/a`. An inode count
the probe cannot read is different: it degrades the host observation exactly as
an unreadable byte count does. To recover, find what is consuming the inodes on
that filesystem (`df -i <path>`, then count files per directory) and remove it.
Raising or lowering the floor does not create inodes.

Both of those guards are conjunctions, and the swap one surprises operators
because the level is the visible half. macOS does not eagerly reclaim swap, so
swap used is closer to a high-water mark than to current pressure: a host can
sit far above its ceiling for days after the burst that filled it, while paging
nothing. ADR 0018 therefore demoted the level to a necessary but insufficient
condition and made the page-out rate — the swapout delta between consecutive
observations — the deciding signal. **Swap used above `maxSwapUsedMb` with
admission allowed is the designed behaviour of a host carrying residue, not an
ignored guardrail.** `fleet status` prints the rate beside the level as
`swap 13593 MiB (paging 0/s)`, and `fleet_host_swapout_rate_pages_per_second`
carries the same figure.

A rate needs two samples. When it cannot be established honestly — no prior
observation, a non-advancing clock, or a counter reset by a reboot — it is
reported as unmeasured (`paging unmeasured`,
`fleet_host_swapout_rate_observed 0`). Swap over the ceiling blocks on its own
when no memory stall reading is available. If the host reports a stall
reading, the swap guard blocks at or above `memoryStallPercent` and admits
below it. An unmeasured rate by itself does not establish that paging is quiet.

"Paging out" means a rate at or above `swapOutPagesPerSecond` (default 10
pages/s), averaged over the interval between two observations. It does not mean
any page at all. A host that holds old swap keeps writing the odd page out in
the background. On 2026-10-28, ubuntu-vitalii held 3907 MiB against a 1024 MiB
ceiling with 23189 MiB available and trickled out 0.046 pages/s, and the old
any-page rule flapped its gate shut for most of the day (issue #451,
[ADR 0089](adr/0089-paging-out-means-a-sustained-rate-not-a-page.md)). A host
paging out in earnest runs at thousands of pages a second. The key is optional
and must be positive. To restore the any-page behaviour on one node, set it to a
tiny value such as `0.001`; on a host that reports a memory stall, also set
`swapOutHardPagesPerSecond` to the same value, or a low stall still admits any
rate below the hard threshold. `fleet config policy` shows the effective value as
`hostPressureFloors.swapOutPagesPerSecond`.

On Linux, swap full of cold pages defeats both of those signals: the level
never drains, and the kernel keeps rotating cold pages out at tens a second
while no task waits on memory. At 2026-11-19 08:56Z ubuntu-vitalii held
8191/8191 MiB against a 1024 MiB ceiling, paged out about 50 pages/s with
38402 MiB available, and ran no guest, while `/proc/pressure/memory` read
`some avg10=0.54` (issue #480,
[ADR 0102](adr/0102-swap-pressure-is-corroborated-by-memory-stall.md)). The
swap guard therefore also needs the memory stall, the share of the last ten
seconds in which a task waited on memory, to be at or above
`memoryStallPercent` (default 10, in (0, 100]) — but only for a swap-out rate
below `swapOutHardPagesPerSecond` (default 1000, at least
`swapOutPagesPerSecond`). A low stall does not rule out real paging: at
10:26Z the same day Omarchy paged out 9563 pages/s while a model trained, at a
stall of 1.67%, and the hard rate keeps such a host closed whatever the stall
reads. Status prints the stall after the rate,
`swap 8191 MiB (paging 50/s, stall 0.54%)`; the metrics are
`fleet_host_memory_stall_percent` and `fleet_host_memory_stall_observed`, and
`fleet config policy` shows `hostPressureFloors.swapOutHardPagesPerSecond` and
`hostPressureFloors.memoryStallPercent`. A stall
measured below the threshold also admits when the rate is still unmeasured,
which is the first tick after a restart.

A host that reports no stall — macOS, or a Linux kernel without PSI (no
`/proc/pressure/memory`, or booted with `psi=0`) — keeps the level-and-rate
rule above unchanged; its status line shows no stall and the closure log reads
`memoryStall=unobserved`. The stall never closes the `swap pressure` guard on
its own: under the ceiling, or below the paging threshold, that guard allows
admission whatever the stall reads. The separate `swap reserve` can still refuse
in those cases, when free swap is below `minFreeSwapMb` and the stall
corroborates it.
To switch the stall off for measured rates on one node, set
`swapOutHardPagesPerSecond` equal to `swapOutPagesPerSecond`. A low
`memoryStallPercent` only narrows the unmeasured-rate exemption: a host reading
0% stall is still admitted on its first tick after a restart, so only reverting
the release restores ADR 0089's fail-closed rule for an unmeasured rate exactly.
Note that the 2026-11-19 stopgap (`swapOutPagesPerSecond: 1000` on
ubuntu-vitalii and Omarchy) does the first of these by accident, so those nodes
should return to the defaults once this rule is deployed.

The daemon logs each edge of the admission gate once on stderr, never once per
tick (issue #436). The lines look like this:
`admission gate closed reason="swap pressure" guests=3 guestMemoryMiB=16384 hostMemoryMiB=24576 availableMemoryMiB=1210 swapUsedMiB=3072 memoryStall=42.5% openFor=1h10m0s`,
`admission gate closed reason="disk reserve" guests=3 ... after="swap pressure" closedFor=1m0s`
(the refusal reason changed while the gate stayed closed), and
`admission gate opened after="swap pressure" closedFor=10m0s`. A closure names
the live guests and the memory they reserve beside the host's physical and
available memory and its swap, so a refusal can be read against overcommit
(`hostMemoryMiB=0` is a total the probe did not read). The reason can be
any refusal in the table above, `update drain`, or `stalled assignments`. A daemon that starts with
the gate closed logs the closure, and one that starts with it open logs
nothing. A tick on which the host could not be observed is not an edge.
`hostPressure.admissionSince` in `fleet status --output json` is when the
current state began. Compare it, and these lines, against a job's delivery time
before you conclude that a gated node took work.

Pressure stops new admission, never an active job. Owned ephemeral runners
still follow durable drain, deregistration, stop, and delete operations with
indefinite bounded cleanup retries. Bases and unknown VMs are never pressure-
deleted. Recover disk by resolving visible owned cleanup failures, not by
blindly pruning Tart state.

```sh
fleet run \
  --mode observe \
  --config "$HOME/Library/Application Support/tart-runner-fleet/fleet.json" \
  --database "$HOME/Library/Application Support/tart-runner-fleet/fleet.db" \
  --health-address 127.0.0.1:9876
```

### Scheduling-class configuration migration

Releases that predate `schedulingClass` use strict JSON decoding and reject the
new field. Upgrade without weakening rollback:

1. keep the running generation and its configuration unchanged;
2. install and independently verify the new immutable release candidate;
3. copy the current configuration to a versioned candidate file and set only
   the controller target to `"schedulingClass": "control-plane"`;
4. validate that file with the new candidate's `fleet config validate`;
5. start or restart only the observe candidate with the versioned file;
6. retain the previous binary and previous configuration as one rollback unit.

Do not add the field to a configuration that an older launchd generation may
need to parse, and do not treat this migration as authority promotion.

## Shadow

Shadow additionally opens one official GitHub Actions Scale Set message session
per configured scope/profile. It commits sanitized job events and the scoped
message cursor atomically
before acknowledgement, computes plans, and writes effects to neither GitHub nor
Tart. Do not point another controller at the same scale-set sessions.

GitHub App metadata belongs in JSON. Prefer a Keychain generic-password item
when its access control permits unattended launchd reads. Create that item
through Keychain Access so the PEM never appears in shell history or a process
argument. Use service `tart-runner-fleet-github-app` and account `controller`
(or configure different names), paste the PEM as the item password, then delete
the source file safely.

If macOS Keychain access requires an interactive prompt in the launchd session,
configure `github.app.privateKeyFile` instead. The file must be a regular,
non-symlink file owned by the launchd user with exact mode `0600`; the loader
opens it with `O_NOFOLLOW`, bounds its size, and never logs or serializes its
contents. Keep it below the fleet state directory's mode-`0700` parent. Example:

```json
{
  "github": {
    "app": {
      "clientId": "Iv23...",
      "privateKeyFile": "/Users/runner/Library/Application Support/tart-runner-fleet/secrets/github-app.pem"
    }
  }
}
```

When `privateKeyFile` and Keychain metadata are both present, the file is the
authoritative source. This deterministic precedence prevents stale Keychain
metadata from reopening an interactive prompt. Removing `privateKeyFile`
restores the existing Keychain loader unchanged.

The multi-scope `github` configuration contains one non-secret App client ID,
one private-key credential reference, named installation IDs, and registration
scopes. Use a repository scope for each personal repository and an organization
scope for organization repositories. Every target belongs to exactly one scope;
every scope lists one scale set for each profile variant *it chooses to expose*,
and at least one. A variant a scope omits simply has no runner there, so list
the shapes that scope's workflows actually request
([ADR 0032](adr/0032-resource-explicit-runner-labels.md)). Numeric scale-set
IDs may collide across installations because durable state uses a scoped key.

Grant every configured installation at least read-only **Actions** repository
permission. The canonical queue observer lists active workflow runs and jobs;
it does not require repository Administration permission and does not fetch the
runner inventory used by lifecycle authority. A missing permission returns 403,
keeps the last durable queue snapshot, and prevents candidate readiness.

The observer is activated only by `github.canonicalJobInventory: true`. With
the field omitted or false, the release remains backward compatible with the
existing official scale-set stream and delivery lookahead. With the field
true, REST freshness becomes readiness-critical and configuration validation
requires truthful capacity.

The observer spends from the installation's primary rate budget (5,000 requests
an hour for an App installed on a user account), and every node bound to the
same installation spends from the same window. It revalidates every page with
`If-None-Match`, so an unchanged page costs nothing, and it reads the
`X-RateLimit-*` headers on every answer: when the remaining budget falls into
the reserved tenth, or GitHub has already refused, the next refresh waits for
the window reset instead of the poll interval (never longer than an hour). The
inventory stays stale, never empty, while it waits, and the observation
`detail` says `rate_limited`
([ADR 0065](adr/0065-rest-inventory-paces-to-the-installation-budget.md)).

Set every scale set's `maxCapacity` to its truthful executable maximum for the
scope: the smaller of the profile/host capacity and the sum of the scope's
repository `maxActive` limits. Under the default 8-CPU/16-GiB envelope and one
repository capped at four, that is `4` for `trf-linux-arm64-1x2`, `4` for
`trf-linux-arm64-2x4`, `2` for `trf-linux-arm64-4x8`, `1` for
`trf-linux-arm64-8x16`, `1` for `trf-macos-arm64-6x12`, and `2` for
`trf-macos-arm64-4x7`. Do not add a delivery-only slot.

The configured `maxCapacity` is a ceiling, not the number sent on every poll.
With `canonicalJobInventory: true`, each poll advertises
`min(maxCapacity + elsewhere, max(held + fit, placed + 1))`. `elsewhere` is how many of
the set's jobs other nodes run (ADR 0115). `held` is what the set already
owns: those, its live guests and queued demand, or GitHub's own fresh assigned count if
that is larger. `placed` is the part of `held` that already has a guest, so
`placed + 1` is the standing free slot of ADR 0082. `fit` is the set's share of
what the node's current residual envelope can start once all the demand waiting
on the node is charged. The node divides that residual once across all of its
sets, so the `fit` shares together fit the node's residual envelope
([ADR 0076](adr/0076-a-nodes-residual-is-offered-once.md), issue #397). The
standing slot described below can add one more per set, so the sets' total
offer may exceed that residual. That
envelope is the slots, CPU, memory, host budget and physical bound the scheduler
admits against. On a small node with many scopes, this keeps GitHub from
placing work the node cannot start while siblings are idle (issue #388). A set
never advertises less than it holds, and never less than one unless its
`maxCapacity` is 0. On a full node, a set with no job waiting for a guest still
keeps one free slot,
so a job queued while every node is full is assigned somewhere and waits there
rather than in no set at all
([ADR 0082](adr/0082-a-bound-scale-set-keeps-a-standing-offer-of-one.md), issue
#422). A node whose own guardrails refuse admission (`memory reserve`,
`swap pressure`, `swap reserve`, `cpu pressure`, `disk reserve` or `inode reserve` in the status
`admissionReason`) keeps no free slot and advertises only what it holds, so the
job goes to a sibling whose matching set advertises room
([ADR 0084](adr/0084-a-gated-node-keeps-no-standing-offer.md), issue #428). It
stays gated for this purpose until admission has been allowed continuously for
`sessionYieldHealthyForSeconds` (default 120), so a gate that reopens for a few
seconds between refusals offers no slot and no residual
([ADR 0096](adr/0096-a-gate-reopens-only-once-it-has-held-open.md), issue
#483). If every matching node is behind such a gate, no matching set offers a slot and the
job is assigned to no set. A gate that opens later does not reliably place it:
ADR 0082 records jobs that stayed queued for over 90 minutes after capacity
returned. If the job is still queued once a matching node has been admitting for
a few minutes, re-run it. A node holding for `stalled assignments` (its guests registered but never started
two different jobs it took, [ADR 0105](adr/0105-a-node-whose-guests-stop-starting-jobs-holds.md),
issue #558) is gated the same way for up to an hour, so the jobs go to a sibling. An
`update drain` keeps the slot, unless the node is also holding: the hold then names
itself and the node stays gated. On a node that also runs macOS guests, a Linux
set keeps the slot only if its vector could start here once every Linux guest
and queued Linux job on the node has finished. macOS guests and queued macOS
work stay charged. On the Mac mini (10 CPU budget), two maestro guests hold 8
CPUs, so its `linux-4x8` sets advertise only what they hold and a 4x8 job goes
to a sibling, while its `linux-2x4` sets keep the slot
([ADR 0085](adr/0085-a-standing-offer-waits-only-for-linux-work.md), issue
#439). A Linux-only node is unchanged. Before the node's first error-free ready tick
that reports headroom, the set advertises the configured value. After that, any
tick without such a view (one that failed, is not ready, or reports no
headroom) keeps the last view, however old it is
([ADR 0073](adr/0073-scale-sets-advertise-the-residual-envelope.md), amended by
[ADR 0076](adr/0076-a-nodes-residual-is-offered-once.md)). A node
whose scale sets receive no new work while a guest is running is therefore
expected behaviour, not a session fault. Check the status `envelope` first.

A scope carries a scale set only for the variants it lists, so this arithmetic
is done per variant per scope that exposes it, not for the whole matrix in every
scope ([ADR 0032](adr/0032-resource-explicit-runner-labels.md)).

When another node owns a scale set advertising the **same labels in the same
scope**, set `sharedLabels: true` on this node's scale set. GitHub places the
work between the two sets by the capacity each last advertised, but it does not
tell either node about the other, and the REST observer polls the whole scope:
without the declaration both nodes attribute every queued job in that scope to
themselves and each spawns a guest for it
([ADR 0015](adr/0015-canonical-inventory-and-truthful-capacity.md)'s shared-label
amendment). With it, this node claims only the share GitHub gave it, and
`fleet status` reports that share rather than the scope's whole backlog — the
peer reports the rest. The field requires `canonicalJobInventory: true` and
truthful capacity, and configuration validation rejects it without them.

For an existing authority that still uses inflated lookahead, first grant the
read-only App permission and validate a versioned candidate with
`canonicalJobInventory: true` and truthful capacity using the candidate
`fleet`. Prove complete queue visibility in canonical observe while the
incumbent remains authority. Run shadow only after the incumbent no longer
consumes the same scale-set sessions, then run the exact-scope canary. Change
live scale-set capacity only while it owns no active job. Keep the running
authority configuration unchanged until those gates pass.

**Parking a profile leaves the scale set on GitHub, and GitHub keeps routing to
it.** Remove a binding from a node's configuration and the object stays, absorbing
every job matching the labels it advertises. Audit after any parking, and on a
cadence:

```sh
fleet scale-sets audit --config fleet.json
```

The authority repeats it every `github.parkedScaleSetAuditMinutes` (default 15;
`0` disables it) and reports the result on the `parked scale sets` doctor row,
which is informational and never fails: one node's audit is evidence, and the
verdict needs every node's.
See *A scale set GitHub is holding jobs for that nobody polls* below and
[ADR 0054](adr/0054-a-parked-scale-set-is-audited-not-trusted.md).

Provisioning is explicit, drift-failing, and plan-first:

```sh
fleet config validate fleet.json
fleet scale-sets provision --config fleet.json
fleet scale-sets provision --config fleet.json --apply --write \
  --confirm provision-scale-sets \
  --reason "initial GitHub Actions scale-set bootstrap"
```

The command inspects every scope before creating anything, reuses only an exact
name/labels/group match, rejects drift, and atomically writes returned IDs with
mode `0600`. It never prints the App key or JIT material.

## Immutable guest bases

Each Linux and macOS base must contain an unpacked GitHub Actions runner at
`$HOME/actions-runner/run.sh` and the matching released helper installed as
`/usr/local/libexec/tart-runner-fleet-bootstrap`. The host sends the bounded JIT
configuration over `tart exec -i` standard input; it never appears in argv,
logs, SQLite, or the parent environment. Build new `*-go` bases and retain the
incumbent bases unchanged for rollback.

Treat the helper as part of the immutable base contract. Before promoting a
controller release, update each stopped base from that release's platform
artifact, require root ownership and mode `0755`, boot it only for a helper
version/smoke check, then stop it and retain the preceding base. Never patch an
active job VM. The helper keeps a detached supervisor around the ephemeral
listener and requests `sudo -n shutdown -h now` after it exits; verify the base
grants that exact non-interactive operation. A real canary must prove the full
chain: runner exits, guest powers off, fresh inventory observes stopped, and
the durable drain/deregister/delete operation completes before the base is
selected for production.

### The guest capability manifest, and the two ways it fails

A base image also carries its own account of what it provides, sealed at
`/usr/local/share/tart-runner-fleet/image-capabilities.json`:

```json
{"schemaVersion": 1, "image": "macos-tartelet-base", "sealedAt": "2026-08-05T04:00:00Z",
 "capabilities": ["android-build-sdk", "ios-simulator-prewarmed", "jvm", "node-runtime"]}
```

The daemon passes the capabilities the assigned scale sets require to the
bootstrap helper, which compares them against that file before it reads the JIT
configuration. A scale set that requires nothing produces exactly the invocation
it always did and reads no manifest. This is detection, not prevention: by the
time it fires, GitHub has already assigned the job. The prevention is the
configuration gate — see `fleet config validate` in
[`CLI.md`](CLI.md) — and this catches the one thing that gate cannot, which is a
declaration that was true until someone rebuilt the image.

| `code` | Meaning | Action |
| --- | --- | --- |
| `bootstrap:guest_capability_missing` | The image answered, and it does not provide something a scale set requires. | Rebuild the base with `fleet image build`, whose image has no Android SDK ([`BASE_IMAGE.md`](BASE_IMAGE.md)), or the seal step of [`LINUX_BASE_IMAGE.md`](LINUX_BASE_IMAGE.md), or stop advertising the label. The guest names the missing capability on the helper's standard error inside the guest; the scale set's own `requiresCapabilities` names the candidate set. |
| `bootstrap:guest_capability_unverifiable` | The image could not answer: the manifest is absent, unparsable, empty, or a schema this release does not read. | Re-seal the image with a manifest. An image that cannot answer is failed closed on purpose — treating silence as consent would catch nothing. |

### macOS VM quota exhaustion (`host_quota`)

Apple's kernel caps concurrent macOS guests at 2 per host and, on macOS 26,
sometimes fails to release a slot after a clean `tart stop`
(cirruslabs/tart#1217, #967). The tart adapter reports this as error kind
`host_quota` ("exceeds the system limit") and fails closed instead of
retrying. Operator response: verify no macOS VM is actually running
(`tart list`, and `pgrep -fl "tart run (building|checking)-"` for the VM of a
`fleet image build`, which `tart list` does not show: wait for that build, or run it
again if it was killed), then reboot the host — a reboot is the only known way to
clear a leaked quota slot. Do not raise `maxActive` or retry admission
until the reboot completes.

## Real canary and authority handoff

Every release carries four immutable launchd templates plus
`render-launchd.sh`. Render them into a generation-specific directory; never
edit a plist in place. The observe template remains the default and uses the
existing `com.vitalyiegorov.tart-runner-fleet` label. Shadow and canary use
separate databases, sockets, health ports, logs, and launchd labels:

### Persistent automatic production updates

After the first authority handoff is healthy and its rendered authority plist
has been atomically installed at
`$HOME/Library/LaunchAgents/com.vitalyiegorov.tart-runner-fleet.plist`, adopt it
once:

```sh
fleet update adopt \
  --release-dir "$RELEASE_DIR" \
  --mode authority \
  --confirm adopt-current-generation
```

Adoption refuses a mismatched plist, mode, version, config, checksum, or
unready daemon. It installs
`com.vitalyiegorov.tart-runner-fleet.updater.plist`, which checks the latest
normal production release every five minutes. Each update verifies the external
archive checksum and every executed artifact, validates the existing config
with the candidate, and waits until queues, VMs, and operations are all empty.
It then atomically replaces the persistent daemon and updater plists, requires
the exact new version and the same controller mode to become ready, and restores
the previous generation on any failure. Updates are strictly forward-only.
Both generated plists use `RunAtLoad`; the daemon additionally uses
restart-on-failure `KeepAlive`, while the updater uses a five-minute
`StartInterval`. Every committed update rewrites the updater to the new immutable
`fleet`. If the updater is already loaded, a distinct retrying handoff job
waits for the durable commit, unloads the old updater, bootstraps the rewritten
plist, and verifies launchd loaded the exact committed executable. The updater
never boots out itself. The plist on disk and launchd's cached
`ProgramArguments` therefore advance together, and a later timer invocation,
login, or reboot cannot regress to an older updater.

**Every `apply-latest` also collects superseded generations**, and it does so
whether or not that run adopted anything. The ordering is the point. The updater
downloads and verifies a release *before* the quiescence gate decides whether to
adopt it, so a node that never reaches quiescence downloads forever and adopts
nothing: on 2026-08-25 the mac studio held **26 generations** (v0.1.461 through
v0.1.487, several GiB) while refusing every job for a 2 GiB disk-reserve
shortfall (issue #287). A collector that only ran after a successful adoption
would have freed nothing there.

Four things are kept, and nothing else:

| Kept | Why |
| --- | --- |
| The running generation | Deleting it unlinks the live process's own binary. |
| Every loaded or on-disk fleet service reference | A cached supervisor definition may outlive its file or the committed generation; keep its immutable executable path (ADR 0071). |
| The `current` symlink target | Between the commit's symlink swap and the service restart these differ, and that window is when a prune would strand the boot path. |
| The newest version present | It is the pending candidate the next adoption takes (`fleet doctor` reports it as a pending update). |
| The **2** newest generations *older* than running | Rollback headroom. Counted among older versions only — rolling back to a version the node has never run is not a rollback. |

Everything else goes, oldest first, including generations *newer* than running
that are not the newest: the updater resolves `releases/latest` on every run, so
an intermediate download is superseded before anything can adopt it. Names that
are not versions — the updater's own `.generation-*` staging directories — are
never touched.

A failed or incomplete service-reference observation defers collection with
`release pruning deferred: service references unavailable`. It never authorizes
deletion or blocks the update transaction. References are read from both loaded
services and boot definitions; an old loaded path is protected even when its file
is gone. This prevents pruning from stranding relaunch, but does not repair an
already-missing release or certify service/manifest parity (ADR 0071, #352).

The line to look for is `pruned N superseded release(s): …`. Collection is
best-effort and never fails the update: reclaiming disk is an errand performed
on the way to updating, and failing an update because a stale directory is busy
would turn a disk-space problem into an availability one.

Activation and rollback use bounded launchd bootstrap recovery for the brief
unload-to-load transition. Production allows a five-minute readiness budget so
all configured Scale Set sessions can start sequentially on a busy control
plane without accepting an unready generation. A successful commit also
atomically points `$ROOT/current` at the immutable release; LaunchAgents never
execute through that convenience link.

The updater itself is a periodic one-shot process. It is expected to be `not running`
between invocations. Treat that state as healthy only when launchd
reports exit status 0, the program path is the committed immutable `fleet`,
and bounded updater logs contain no newer error. Process absence alone is not a
failure and process presence alone is not readiness.

After every commit, compare all three generation identities: the installed
manifest, the updater plist on disk, and `launchctl print`'s loaded `program`.
Exit status 0 does not make a stale loaded program healthy. A one-time migration
from a release that predates updater-job reload may require a controlled
`bootout`/`bootstrap` after verifying the new plist; subsequent updates must
maintain parity automatically.

If a legacy updater terminated itself after writing a newer plist, leave the
transaction journal and rollback files intact. First require a quiescent fleet,
download `fleet` and `SHA256SUMS` from the latest normal production release,
and verify the binary against that release. Run the verified binary as an
independent operator process with `update apply-latest`; because the updater is
not loaded, the guarded commit can bootstrap the corrected updater without
terminating its caller. Never delete the journal or edit the installed manifest
to force convergence. The update must either publish one complete generation
and remove the journal itself, or roll back to the recorded generation.

During an update, a short-lived
`com.vitalyiegorov.tart-runner-fleet.updater-handoff` job is expected. It fails
closed while the update journal exists, retries replacement failures, and is
healthy only when the normal updater's loaded program matches the installed
generation. Do not delete it to hide a parity failure.

To run the same idempotent check manually:

```sh
fleet update apply-latest \
  --mode authority \
  --confirm automatic-release-update
```

To atomically roll out a configuration-only experiment on the installed
release, write and validate a separate absolute config path, then pass it to the
same guarded command. The updater refuses until every queue, VM, retry, and dead
operation is empty, and rollback restores the prior config/plist tuple if the
daemon does not return ready:

```sh
fleet update apply-latest \
  --mode authority \
  --config /absolute/path/to/fleet-experiment.json \
  --confirm automatic-release-update
```

Never overwrite the active config in place for an experiment. Config-only
activation requires the exact installed version, release directory, mode, and
endpoint; it cannot substitute a same-version binary.

After every install or reboot, require both LaunchAgents and exact daemon
readiness rather than treating process presence as health:

```sh
launchctl print gui/"$(id -u)"/com.vitalyiegorov.tart-runner-fleet.authority
launchctl print gui/"$(id -u)"/com.vitalyiegorov.tart-runner-fleet.updater
fleet status --require-ready --output json
fleet doctor --output json
```

### The Linux node updates itself

Everything above is a `launchd` transaction: it lints a plist with `plutil` and
swaps generations with `launchctl bootout` / `bootstrap` / `kickstart`. A Linux
node (geekom, ADR 0034's node B) has none of those, and for three releases it
was brought forward by hand. It no longer is: `fleet update apply-latest` drives
the `systemd --user` transaction there
([ADR 0051](adr/0051-a-linux-node-updates-itself.md)), which renders the node's
units from the release being installed, restarts the controller, proves the new
version ready, and restores the previous unit if it is not. The manual bridge is
retired.

Automatic updates arrive through `tart-runner-fleet-updater.timer`, and the
one-time enable is the same command macOS uses:

```sh
RELEASE_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/tart-runner-fleet/releases/$VERSION"
"$RELEASE_DIR/fleet" update adopt \
  --release-dir "$RELEASE_DIR" \
  --mode authority \
  --confirm adopt-current-generation
```

Adoption refuses unless the unit that is already running names exactly that
release directory and mode, and unless the daemon reports itself ready as that
version. It then installs and enables the updater service and timer, and records
the generation. From that point the node polls every five minutes on its own.

Require the timer and exact daemon readiness after every install or reboot,
rather than treating process presence as health:

```sh
ROOT="${XDG_DATA_HOME:-$HOME/.local/share}/tart-runner-fleet"
systemctl --user status tart-runner-fleet-authority.service
systemctl --user list-timers tart-runner-fleet-updater.timer
"$RELEASE_DIR/fleet" status --require-ready --output json \
  --endpoint "unix://$ROOT/state/fleetd.sock"
```

Note that the updater **service** is never restarted by an update: it is the
one-shot that may be running the update. Only the timer is re-armed. Do not
`systemctl --user restart tart-runner-fleet-updater.service` while an update is
in flight.

#### The manual bridge, if the timer is not installed

A node that has never been adopted — or one whose timer an operator has
disabled — still moves forward by hand, and the ordering rule is the same one
the macOS bridge has: the unit and the recorded generation move together, and
the result is *verified* rather than assumed. `render-systemd.sh` requires its
output directory to exist and will not create it.

```sh
ROOT="${XDG_DATA_HOME:-$HOME/.local/share}/tart-runner-fleet"
UNITS_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
mkdir -p "$ROOT/systemd/$VERSION"
"$RELEASE_DIR/render-systemd.sh" observe "$RELEASE_DIR" "$ROOT/state" "$ROOT/systemd/$VERSION"
install -m 0600 "$ROOT/systemd/$VERSION/tart-runner-fleet.service" \
  "$UNITS_DIR/tart-runner-fleet.service"
ln -sfn "$RELEASE_DIR" "$ROOT/current.new" && mv -Tf "$ROOT/current.new" "$ROOT/current"
systemctl --user daemon-reload
systemctl --user restart tart-runner-fleet.service
systemctl --user status tart-runner-fleet.service
"$RELEASE_DIR/fleet" status --require-ready --output json \
  --endpoint "unix://$ROOT/state/fleetd.sock"
```

`systemctl --user restart` reports success as soon as the process starts, which
is the same trap `launchctl bootstrap` sets: only `status --require-ready`
proves the exact new version became ready. If it does not, re-render from the
previous release directory and restart again. The full sequence, with the
download and verification steps, is in
[`INSTALL-linux.md`](../INSTALL-linux.md).

```sh
set -eu
RELEASE_DIR="$HOME/Library/Application Support/tart-runner-fleet/releases/$VERSION"
STATE_DIR="$HOME/Library/Application Support/tart-runner-fleet/state"
PLIST_DIR="$HOME/Library/Application Support/tart-runner-fleet/launchd/$VERSION"
mkdir -p "$PLIST_DIR"
cd "$RELEASE_DIR"
./render-launchd.sh observe "$RELEASE_DIR" "$STATE_DIR" "$PLIST_DIR/observe.plist"
./render-launchd.sh shadow "$RELEASE_DIR" "$STATE_DIR" "$PLIST_DIR/shadow.plist"
./render-launchd.sh canary "$RELEASE_DIR" "$STATE_DIR" "$PLIST_DIR/canary.plist" fleet-repo linux-1x2
./render-launchd.sh authority "$RELEASE_DIR" "$STATE_DIR" "$PLIST_DIR/authority.plist"
plutil -lint "$PLIST_DIR"/*.plist
```

Bootstrap shadow first. After its evidence is coherent, boot it out before
bootstrapping canary; only one official scale-set message consumer may own a
scope/profile at a time:

```sh
launchctl bootstrap gui/"$(id -u)" "$PLIST_DIR/shadow.plist"
launchctl print gui/"$(id -u)"/com.vitalyiegorov.tart-runner-fleet.shadow
launchctl bootout gui/"$(id -u)"/com.vitalyiegorov.tart-runner-fleet.shadow
launchctl bootstrap gui/"$(id -u)" "$PLIST_DIR/canary.plist"
launchctl print gui/"$(id -u)"/com.vitalyiegorov.tart-runner-fleet.canary
```

Dispatch `.github/workflows/fleet-canary.yml`. Canary ingestion requires the
dedicated `tart-fleet-canary` job label in addition to the exact scope/profile,
so an ordinary `trf-linux-arm64-1x2` job in the same repository cannot be mutated.
Require the complete sequence:
queued demand, owned Tart clone, readiness, JIT registration, job success,
fresh completed-job guard, deregistration, stop, deletion, and zero owned VMs.
Then remove canary and perform the fail-safe authority handoff below. The
authority plist is already fully rendered and linted; the block restores the
incumbent immediately if launchd cannot bootstrap Go authority:

```sh
set -eu
AUTHORITY_PLIST="$PLIST_DIR/authority.plist"
INCUMBENT_PLIST="$HOME/Library/LaunchAgents/com.github.linux-burst-manager.plist"
launchctl bootout gui/"$(id -u)"/com.vitalyiegorov.tart-runner-fleet.canary
launchctl bootout gui/"$(id -u)"/com.vitalyiegorov.tart-runner-fleet 2>/dev/null || true
launchctl bootout gui/"$(id -u)"/com.github.linux-burst-manager
if ! launchctl bootstrap gui/"$(id -u)" "$AUTHORITY_PLIST"; then
  launchctl bootstrap gui/"$(id -u)" "$INCUMBENT_PLIST"
  launchctl kickstart -k gui/"$(id -u)"/com.github.linux-burst-manager
  exit 1
fi
launchctl kickstart -k gui/"$(id -u)"/com.vitalyiegorov.tart-runner-fleet.authority
```

Watch one Linux plus one macOS job before releasing normal load. The exact
rollback is local and does not depend on GitHub Actions:

```sh
set -eu
AUTHORITY_PLIST="$PLIST_DIR/authority.plist"
INCUMBENT_PLIST="$HOME/Library/LaunchAgents/com.github.linux-burst-manager.plist"
launchctl bootout gui/"$(id -u)"/com.vitalyiegorov.tart-runner-fleet.authority
launchctl bootstrap gui/"$(id -u)" "$INCUMBENT_PLIST"
launchctl kickstart -k gui/"$(id -u)"/com.github.linux-burst-manager
```

After rollback, drain only Go-owned VMs and retain the failed authority plist,
database, and logs as one immutable incident bundle. Do not delete or rewrite
incumbent state.

## Dead letters

### Discharging a dead-lettered cleanup

A dead letter is an operation that has stopped retrying and is parked awaiting an
operator. It is not in flight: it holds no lease, `Claim` cannot select it, and no
tick will advance it. `fleet operations` names each one.

```sh
ROOT="$HOME/Library/Application Support/tart-runner-fleet"
FLEET="$ROOT/current/fleet"
ENDPOINT="unix://$ROOT/state/fleetd.sock"
"$FLEET" operations --endpoint "$ENDPOINT" --output json |
  jq '{retrying, dead, deadLetters}'
```

```json
{
  "retrying": 0,
  "dead": 1,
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
```

`parked` is the fleet's own judgement that nothing will advance this resource
without you: no operation for it is pending or claimed, and its owned VM is
observed **stopped**. `fleet_operations_parked` publishes the same count for
alerting. A dead letter with `parked: false` needs no action yet — either work is
still progressing, or the fleet cannot currently see the VM's power state, and in
both cases a release update keeps deferring as it should.

**Before discharging, establish that the cleanup genuinely cannot complete.**
Discharging records that a human accepted an effect the fleet will never perform;
it is not a way to skip a slow retry. Check the `code` against the case studies
below, confirm no workflow run owns the runner, and confirm the VM is not running.

Discharge the operation only:

```sh
"$FLEET" operations discharge --endpoint "$ENDPOINT" \
  --operation op-ea9b705d234ad29f14e79b6d \
  --instance trf-maestro-096ffcb3a52d8624 \
  --confirm discharge-dead-letter \
  --reason "GitHub 422 runner_busy: permanent registration leak"
```

Discharge it and retire the phantom instance row and its stopped VM:

```sh
"$FLEET" operations discharge --endpoint "$ENDPOINT" \
  --operation op-ea9b705d234ad29f14e79b6d \
  --instance trf-maestro-096ffcb3a52d8624 --reap-instance \
  --confirm discharge-dead-letter \
  --reason "GitHub 422 runner_busy: permanent registration leak"
```

Both forms require the exact `--confirm discharge-dead-letter` token and a
non-empty `--reason`, which is written to the daemon's audit log with both
identities and the applied effects. The daemon re-checks every guard itself, so a
direct socket caller is held to the same bar, and the mutation is refused outright
unless the controller runs in authority mode.

#### Ordering: the row goes first, the VM second

`--reap-instance` retires the durable row **before** deleting the VM, and that
order is load-bearing. A *stopped* VM belonging to a live instance row is
load-bearing state:

- **VM deleted first, row still live** → for a row outside the cleanup states
  (`draining`, `deregistering`, `stopping`), `internal/app/inventory.go` turns the
  ENTIRE instance observation `Unavailable` with `owned VM <id> missing from
  Tart`, which blocks planning for the whole host. It is unrepairable by
  observation, because the VM that would have proved anything is gone. A cleanup
  row degrades to `absent` power per instance instead of blocking the host (ADR
  0022), but there is still no reason to create that state by hand.
- **Row retired first, VM still present** → the observation is also blocked, with
  `untracked controller VM requires reconciliation`, but that state is trivially
  repairable: the VM still exists, and re-running the same discharge command
  removes it.

So never delete a controller VM by hand while its row is live. If the command
reports `discharge refused: vm_delete_failed`, the durable half already applied —
re-run the identical command until `vm deleted true`. The mutation is idempotent:
a repeat reports `false` for the steps that were already done.

#### Refusal codes

| Code | Exit | Meaning |
| --- | --- | --- |
| `unknown_operation` | 3 | No operation with that ID. Re-read `fleet operations`. |
| `resource_mismatch` | 6 | The operation does not belong to the named instance. |
| `operation_not_dead` | 6 | The operation is still pending, claimed, or already completed. Nothing to discharge. |
| `resource_not_parked` | 6 | Another operation for the same resource is pending or claimed; let it finish. |
| `instance_not_reapable` | 6 | The row is not in a cleanup or terminal state. Retiring it would abandon a live runner. |
| `vm_running` | 6 | Fresh Tart evidence shows the guest is running. `Reap` never stops a VM. A dead `stop` cleanup is resumed by the controller once the host heals (ADR 0081). |
| `vm_state_unknown` | 6 | Tart could not be read. Fail closed and retry. |
| `not_authority` | 6 | The controller is not in authority mode. |
| `unconfirmed` / `reason_required` | 6 | The confirmation token or reason is missing. |
| `vm_delete_failed` | 6 | The durable half applied; the VM survives. Re-run the command. |
| `store_unavailable` | 6 | The database could not be read or written. |

#### Why a dead letter no longer defers a release update

Until v0.1.282, `fleet update` treated `dead != 0` and any live instance row as
"busy". A cleanup that can never complete therefore made the fleet permanently
non-quiescent, and the automatic updater logged

```
apply production release: prepare update: autoupdate: fleet is not quiescent
```

every 300s for hours while refusing to install the release that bounded the very
wedge blocking it. Now only *retrying* operations, queued jobs, and instances the
daemon cannot prove parked defer activation. A running VM still defers, always.

### Case study: `deregister:runner_busy` — a permanent GitHub registration leak

On 2026-07-25 a scale-set runner registration in the `budgie-at` organization
reached a contradictory state: `status=offline`, `busy=True`, `labels=[]`. GitHub
refused to remove it:

```
DELETE /orgs/budgie-at/actions/runners/3175
-> HTTP 422 {"message":"Bad request - Runner trf-maestro-096ffcb3a52d8624 is
    currently running a job and cannot be deleted."}
```

Established facts, so nobody re-litigates them during the next incident:

- A privileged token **with `admin:org` fails identically**. This is GitHub-side
  state, not a permissions problem, and escalating the token does not help.
- GitHub's own six-hour maximum job duration elapsed — the runner was over nine
  hours old — without the registration being released.
- **No workflow run held it.** Sixty recent runs' jobs were swept for
  `runner_name` with zero hits, `--status in_progress` was empty, and cancelling
  the two candidate stuck runs did not release it. The documented remedy for a
  busy runner, cancelling the owning run, therefore did not exist for this case.
- Conclusion: this registration can never be deregistered. The fleet is right to
  refuse to invent absence, and right to stop retrying at ADR 0020's ceiling.

The remedy is the discharge above, with `--reap-instance`, recording the 422 in
`--reason`. Do not delete the runner registration expectation from configuration
and do not force the deregister to "succeed": a 401/403 must never be read as
absence, or a permissions regression would release the teardown of instances the
fleet cannot actually deregister.

### Case study: a ghost queued job — demand GitHub advertises but no longer has

On 2026-08-01 a `knee-repo`/`large` job was queued at 18:32:52Z, its PR branch
was force-pushed, and GitHub cancelled the superseded run server-side. No
terminal scale-set message ever arrived, so the session kept advertising one
acquirable job and the fleet kept one `JobAvailable` demand row alive for
**10h35m** while the repository's REST scope held zero non-completed workflow
runs.

Established facts, so nobody re-litigates them during the next incident:

- **The broker never retracts.** `runner_demands` ratchets forward by design, so
  a job that dies without a `JobCompleted` message cannot be removed by protocol
  evidence. `Statistics.TotalAvailableJobs` stayed at 1 all night.
- **A restart does not help.** Observations are rebuilt from the same durable
  row. The 2026-08-01 remedy — `launchctl kickstart -k` after proving no busy
  runner existed anywhere — worked only because the operator supplied the
  absence proof by hand.
- The fleet kept spawning `large` VMs that registered online and never went
  busy, and the release gate refused every 300s tick with
  `apply production release: prepare update: autoupdate: fleet is not quiescent`,
  blocking v0.1.304.

Since v0.1.305 the canonical REST job inventory retracts it (see
[ADR 0026](adr/0026-queued-demand-expires-on-proven-absence.md)). A demand row is
expired only when it was corroborated by REST at least once, has then been
missing from at least three complete scope snapshots, and has been missing for at
least fifteen minutes — and it is restored automatically, with its original queue
age, by any later REST snapshot or broker event that contradicts the expiry. Do
not delete demand rows by hand and do not disable the job inventory to "clear" a
queue: without a complete scope observation the fleet has no absence evidence at
all, and the ghost simply returns.

## Health

- `GET /healthz`: event-loop liveness.
- `GET /readyz`: successful recent tick plus fresh critical observations.
- `GET /metrics`: bounded-cardinality Prometheus text.

The health server rejects non-loopback TCP listeners. Never expose it directly.

The operator API uses a private Unix socket. With the launchd template it is
`__STATE_DIR__/fleetd.sock`:

```sh
fleet status --endpoint unix://__STATE_DIR__/fleetd.sock
fleet doctor --endpoint unix://__STATE_DIR__/fleetd.sock
```

The socket is `0600`, is unlinked on clean shutdown, and only a stale socket
owned by the current user may be replaced. `fleet` never opens `fleet.db`.

### An instance holding its vector too long

`fleet doctor` reports `FAIL  occupancy` when an instance has held its profile's
resource vector past that profile's configured ceiling **while queued work that
would fit that vector waits**. Either half alone is not a fault: a long job is
allowed to be long, and a deep queue is allowed to be deep. Together they are the
2026-08-09 incident, where one 6 vCPU / 12 GiB instance held sixty percent of the
host for seventy-five minutes on a job that had already failed, with five jobs
queued behind it and four cores idle (ADR 0036).

```sh
fleet status --endpoint "unix://$ROOT/state/fleetd.sock" --output json |
  jq '.data.occupancy | map(select(.overBudget))'
```

`STATE` in the `OCCUPANCY` table of `fleet status` is the whole judgement:

| `STATE` | Meaning | Action |
| --- | --- | --- |
| `ok` | Inside three quarters of the ceiling. | None. |
| `warn` | Past three quarters of the ceiling. | None yet. The daemon has logged one WARN naming the job. |
| `over` | Past the ceiling, but nothing queued fits the held vector. | None. The fleet reclaims it; no other work is waiting on it. |
| `STARVING` | Past the ceiling with queued work that fits behind it. | The fleet is reclaiming it. Check the job named in the WARN before raising the ceiling. |

A `-` in `BUDGET` is a profile with no ceiling configured, not a ceiling of zero.

The reclaim is not silent. The daemon logs one line naming the instance, the
vector, how long it was held, the ceiling, and the repository, run, attempt, and
job it cut; the durable drain operation's payload carries the same job identity.
A reaped job fails on GitHub with a lost-communication error, which is
indistinguishable from a flake without those two records — so if a job failed
that way and neither record names it, it was a flake and not a reap.

If a profile's legitimate work has grown past its ceiling, raise it rather than
removing it. The ceiling is per profile, `occupancyBudgetSeconds`, and must be
`0` (never reaped for age) or between 300 and 21600 seconds; unstated takes the
platform default of two hours on macOS and one hour on Linux.

### A guest that has stopped answering

This check runs on container nodes only. On a Tart node the probe itself crashed
the guest after a few hundred connections, so nothing is probed there and the
`guestLiveness*` keys have no effect (ADR 0111, issue #478).

`fleet doctor` reports `FAIL  guest liveness` when an instance's guest has
refused a whole run of liveness probes: the VM is still enumerated as `running`,
GitHub still reports its job `in_progress`, and nothing inside it is executing
any more.

This is the 2026-08-16 class (ADR 0040, issue #236). A job's `--privileged`
container wrote to the guest's `/proc/sysrq-trigger` and panicked the guest
kernel; with `kernel.panic=0` the panicked kernel hung forever. Eight runners
died that way, each holding 6 vCPU / 12 GiB until GitHub's own grace timer failed
the job **sixteen to eighteen minutes later**, and the fleet produced no artifact
of any kind — no log line, no metric, no doctor finding.

```sh
fleet doctor --endpoint "$ENDPOINT" --output json |
  jq '.checks[] | select(.name == "guest liveness")'
fleet status --endpoint "$ENDPOINT" --output json | jq '.data.guestSilences'
```

| Field | Meaning |
| --- | --- |
| `refusals` / `requiredRefusals` | Consecutive probes refused, against the bound this node requires. |
| `silenceSeconds` / `windowSeconds` | How long the run has lasted, against the bound. |
| `unresponsive` | `true` once BOTH bounds are met: the fleet has declared the guest dead and is reclaiming its vector. |
| `runId` / `jobId` | The job that died with the guest. |

Only a refused **transport** counts. A guest that answers slowly, and a probe
that runs out of its own deadline against a saturated guest, both clear the run —
so a job using every core cannot be probed into a drain. The check fails only on
the verdict; a partial run of refusals is the fleet watching, and is not
actionable.

The reclaim is not silent and not automatic-and-invisible. The daemon logs one
line when a guest goes quiet and another when it is declared dead, each naming
the instance, the vector, the probe timeline, and the job; a third names the
reclaim itself. The drain re-probes once more before acting, and a guest that
answers that probe is returned to `running` untouched.

**If this fires and the guest was healthy**, the bound is wrong for this node, not
the mechanism. Raise `guestLivenessRefusals` / `guestLivenessWindowSeconds`, or
set `guestLivenessRefusals: -1` to stop probing altogether. The floors are three
refusals and thirty seconds; the shipped default is five over ninety seconds.

**If this fires and the guest really is dead**, the job is already lost: the
machine executing it stopped minutes before the fleet said so. The remedy is on
the consumer side — a `--privileged` container can panic the kernel it shares,
and the fleet cannot take that away while granting privileged at all.

**On a Tart node, a dead guest is noticed later.** GitHub fails its job after about
sixteen minutes, and the profile's occupancy budget ends the hold if GitHub never
does, unless `occupancyBudgetSeconds` is `0`. A base image with
`kernel.panic = 10` reboots instead of hanging: see section 4b of
[`LINUX_BASE_IMAGE.md`](LINUX_BASE_IMAGE.md).

### A power reading nobody corroborated

The fleet does not reclaim an instance because one `tart list` said its VM was
powered off. A stopped reading must hold for **three readings over forty-five
seconds** before it becomes a fact the fleet acts on; until then it classifies as
unknown, and an unknown power neither authorizes a reclaim nor releases the
instance's vector back into the admission envelope.

This is the 2026-08-18 class (ADR 0042, issue #246). `tart` reports a VM whose
`config.json` it cannot open as `"Running": false` — its `running()` swallows the
error — so a transient failure that says nothing about the machine arrived at the
fleet as a confident claim that the machine was off. One instance was planned for
a destructive drain **eighty-six times in nine minutes**, and a hundred and
fifteen times the night before; every one was caught and aborted by the drain's
own re-read, and none of it was logged.

```sh
# the fleet destroying something, whatever the cause
grep 'instance recovery drain planned' fleet-authority.stderr.log
# the fleet catching itself about to destroy a live runner
grep 'power premise retracted by its own drain' fleet-authority.stderr.log
```

`instance recovery drain planned` is never rate limited: one line per decision,
so a storm looks like a storm. `instance power premise retracted by its own
drain` is logged once per instance, and means the drain re-read the power at the
moment of acting and got the opposite answer. That instance is not reclaimed for
a power reading again until one holds for **six minutes**.

There is no knob. The bound cannot end a job — it can only delay a reclaim the
fleet would otherwise perform immediately — so an off switch could only ever make
the fleet less safe. If retractions are frequent on a node, the backend's
enumeration is unreliable there and that is the thing to investigate; the fleet
is already declining to act on it.

### A recovery drain that aborted

A recovery drain re-checks its premise at the moment it acts. If fresh evidence
disproves the premise, the drain aborts and the instance goes back to `running`.
Every abort is logged once, with the phase that planned the drain and the
evidence that stopped it (ADR 0074, issue #398):

```sh
grep 'instance drain aborted by fresh evidence' fleet-authority.stderr.log
```

| `evidence=` | phase | meaning |
|---|---|---|
| `vm_running` | `stopped_recovery`, or `guest_unresponsive` on a node without a probe | the VM reads powered on |
| `runner_registered` | `inactive_recovery` | the runner is still registered on GitHub |
| `runner_busy` | `stalled_assignment`, `lingering_runner`, `event` | a job is executing on **this instance's runner** |
| `guest_answered` | `guest_unresponsive` | the guest answered a fresh liveness probe |
| `deregister_refused_runner_busy` | any phase that may abort | GitHub refused deregistration and fresh evidence shows the runner busy |

The stalled-assignment and lingering-runner drains check **what the runner is
doing**, not the demand the VM was spawned for. They abort only when a job is
executing on this instance's own runner, from whichever demand GitHub brokered
it. An idle duplicate is reclaimed at its own deadline even if its demand ran
on a sibling VM. Before ADR 0074, such a duplicate aborted on its sibling's job
every time and held its vector until the occupancy budget. If the runner
evidence cannot be read, the drain fails at `drain_guard` and retries. It
neither deregisters nor aborts. The same happens when the instance's own demand
shows a job started with **no runner name** recorded: nothing proves the job is
not on this runner. Such a drain retries at `drain_guard` until the demand
completes or names a runner.

The abort ends the drain operation in the same transaction as the rollback
(ADR 0087, issue #447). In `fleet operations` the aborted drain is not retrying.
Its row is `completed` with `last_error=aborted:<evidence>`, and no effect is
recorded. When the runner's job later completes, its event drain is a new
operation, `event-drain-<id>-g<n>`, where `<n>` counts the instance's earlier
terminal drains. A first event drain keeps `event-drain-<id>`. Exactly one drain
of an instance is live at a time. A drain that is retrying `state conflict`
while its instance reads `running` is a row an older release stranded. The
current release resolves it on its next attempt, so do not discharge it by
hand.

Each line is one withdrawn decision, so the log is never rate limited. If the
same instance repeats a plan and abort pair, the planning evidence and the
runner evidence disagree for that instance. Compare
`fleet instances --output json` with the instance's demand rows before you
change anything. Never deregister such a runner by hand.

### Every guest the fleet stopped

Every stop rung that powers a guest off is logged, whatever decided the drain
(knee-doctor#1352). `occupancy_budget` and `guest_unresponsive` drains repeat
the line on each deregistration retry, so read the first line for an instance.
A guest found powered off after every rung failed (a destructive rung that
stopped it but could not delete it) is logged with `rung=exhausted`.
`guests=` and `guestMemoryMiB=` on a gate closure count only guests that the
scheduler charges to the host, and read `0` when the inventory could not be
listed:

```sh
grep 'instance guest stopped' fleet-authority.stderr.log
```

```text
level=WARN msg="instance guest stopped" instance=trf-macos-2x4-0a1b2c3d4e5f6a7b profile=macos-2x4 repo=owner/pony cause=lingering_runner rung=graceful state=deregistering memoryMiB=4096 runId=17 jobId=41
```

`cause=` is the drain phase: `event` (the job the VM was spawned for
completed), `lingering_runner` and `stalled_assignment` (an idle runner
reclaimed), `inactive_recovery` (the runner was gone from GitHub),
`stopped_recovery` (the VM was already powered off by something other than the
fleet), `occupancy_budget` and `guest_unresponsive` (a running job ended on
purpose; these two stop before deregistering, so they log in `state=draining`
and again in `state=deregistering`), and `provision_stalled`. `rung=` is
`graceful`, `forced` or `destructive` (ADR 0039). `jobId` is the job of the
demand the VM was spawned for; GitHub may have brokered another job to it
(ADR 0074). A runner that reported `The runner has received a shutdown signal`
with no line naming it was not stopped by this fleet: look at the host and the
guest.

On a Linux node, `instance container replaced` names a container whose first
bootstrap did not succeed, so its job gets a new one (ADR 0010). `cause=` is the
last failure recorded before that, mostly `bootstrap`, or `unfinished` when none
was, because the controller stopped before the attempt ended. The stop that follows has `cause=provision_stalled`.

### A completed job drain re-derived on the tick

When GitHub reports a job completed, the message path drains the runner
through `event-drain-<instance>` within seconds. If that projection fails after
its message was committed, the message is never delivered again: the
replacement session opens at the durable cursor, which is already past it. The
authority tick re-derives the same drain from the durable rows (ADR 0086,
issue #442) and logs it:

```sh
grep 'completed job drain re-derived' fleet-authority.stderr.log
```

`instance=` names the runner and `reason=completion_projection_lost`. The drain
is the ordinary event drain, so the rest of its teardown looks like any other
completion in `fleet operations`.

The tick drains only an `online_idle`, `assigned` or `running` instance with a
durable `JobCompleted` that GitHub recorded **against that runner's name**. It
never drains a runner with a job started on it. A completion of the demand the
VM was spawned for, brokered to a different runner, does not count. The tick
does this only in `canary` and `authority` mode.

A few lines a day mean ordinary transient projection failures (the
`binding ingest failure ... phase=poll` line a second or two earlier). A steady
stream means the message path's projection is failing every time. Investigate
the store before anything else.

### A vector that has not come back yet

An instance in `draining` or `deregistering` **still charges the admission
envelope**, even when `fleet instances` shows its VM powered off. That is
deliberate, and it is what an operator sees when a teardown looks like it is
holding capacity it no longer needs.

The vector comes back on one of two facts and never on a reading (ADR 0043, issue
#247):

| the fleet observes | the vector |
|---|---|
| `draining` / `deregistering`, VM reads stopped | still held |
| `stopping` — the fleet's own stop landed and deregistration is confirmed | released |
| any cleanup state, VM absent from the enumeration | released |

The reason is that the first row can be taken back. A drain re-reads its premise
at the moment of acting and can abort the instance back to `running` (ADR 0033),
and an enumeration that called a VM stopped can tell the truth on the next poll —
while the replacement the fleet admitted into the freed capacity is already
cloning. The simulator produced both: five slots against a four-slot ceiling, and
eight vCPU against a four-vCPU budget.

The cost is one lifecycle edge on an ordinary teardown. It is longer for the two
reclaims that power the guest off before deregistering — the occupancy budget and
the guest-liveness reclaim — because GitHub refuses to remove a runner it still
considers busy until its own grace timer expires, measured at sixteen to eighteen
minutes on this fleet. **An occupancy or guest-death reclaim whose deregistration
GitHub is refusing holds its vector for that whole window.** If admission looks
stalled behind a teardown, that is the shape to check:

```sh
fleet instances --endpoint "$ENDPOINT" --output json |
  jq '.data[] | select(.state == "draining" or .state == "deregistering") |
      {id, state, power, drainPhase}'
fleet operations --endpoint "$ENDPOINT" --output json |
  jq '.data[] | select(.kind == "drain" and .lastError != "") | {id, attempts, lastError}'
```

A drain stuck at the deregister stage is bounded by ADR 0007's retries and ends as
a dischargeable dead letter; it is never released by hand.

### A scale set GitHub is holding jobs for that nobody polls

GitHub routes a queued job to exactly **one** matching scale set, marks it
assigned, and then offers it to nobody else — not even to an identically
labelled, healthy set in the same repository. A scale set that exists on GitHub
and that no daemon polls therefore swallows the labels it advertises. Parking a
profile does exactly that: the binding leaves the node's configuration and the
object stays on GitHub.

**Run the audit. Do not read GitHub's web UI for this, and do not reason from
`fleet queues`** — a stranded job is invisible to every signal a node publishes
about the sets it serves. On 2026-08-04 two jobs sat assigned to
`trf-sudoku-builder-studio` for 4.5 hours while `fleet queues` read 0, `fleet
doctor` read PASS and every observation read fresh (issue #164); on 2026-09-13
the v0.1.549 release job sat six hours on the studio's withdrawn `linux-1x2` set.

```sh
fleet scale-sets audit --config ./state/fleet.json
```

```
suuudokuuu	1	trf-sudoku-builder	bound	assigned=0	busy=0	registered=0	idle=0
suuudokuuu	7	trf-sudoku-builder-studio	parked	assigned=2	busy=2	registered=0	idle=0
suuudokuuu scale set 7 (trf-sudoku-builder-studio) is parked here and holds 2 assigned job(s) and 2 busy runner(s) with no runner registered: it may be stranded, or a sibling node may be serving it — confirm with `fleet scale-sets audit` on every node before acting
evidence: 1 parked set(s) hold work with no registered runner; a sibling node may be serving them -- run this audit on every node before acting
```

It exits `0` whenever the audit completed, printing its findings as evidence, and
`5` on a finding only with `--strict`. It exits `4`
when the audit was unavailable or could not produce a trustworthy result —
GitHub unreachable, the App credential missing, or an answer too uncertain to
classify. **Exit 4 is never a pass**; it means nobody looked, not that nothing is
parked. (A malformed invocation is exit `2`, as everywhere else.)

**Run it on EVERY node before acting.** Each node classifies against its OWN
configuration, and a set parked here is very often bound on the sibling
([ADR 0034](adr/0034-a-node-serves-the-scale-sets-it-owns.md)). Worse, GitHub's
per-set statistics are node-blind and often stale: on 2026-09-21 three sets bound
on the mac mini (`trf-fleet-large`, `trf-sudoku-builder`, `trf-budgie-builder-2`)
read `assigned>0 busy>0 registered=0` from the Linux node while their jobs were
merely queued behind the mini's capacity, and the Linux node's own bound set 16
read `assigned=4 busy=4 registered=0` with an empty local queue. A genuine
stranding looks identical. Only work that shows on the SAME set from every
node's audit is a stranding.

The authority publishes the same audit at the configured cadence
(`github.parkedScaleSetAuditMinutes`, default 15; `0` disables it) as a doctor
row:

```sh
fleet doctor --output json | jq '.checks[] | select(.name == "parked scale sets")'
```

```
PASS   parked scale sets   evidence: 1 parked set(s) hold work (suuudokuuu scale set 7 (trf-sudoku-builder-studio) is parked here and holds 2 assigned job(s) and 2 busy runner(s) with no runner registered: it may be stranded, or a sibling may be serving it; audit every node before cancelling a run or binding the set); a sibling may be serving them -- confirm with `fleet scale-sets audit` on every node before acting
```

**The row never FAILS.** It is informational by decision (ADR 0054 amendment,
2026-09-21): a doctor that fails on a sibling's ordinary backlog is a doctor an
operator learns to ignore, and one node cannot tell the two apart. It reads
`no parked scale set holds work` when the audit found none, `not audited` on a
node that has never completed one — an observe-mode daemon never audits, because
it holds no GitHub App authority — and `not reported by this daemon` on a build
older than the check. Neither of the last two is health.

**The remedy is manual, and there are exactly two.**

1. **Cancel the run and re-run it.** GitHub releases the assignment with the run,
   and the re-queued job is routed again — to a set something is polling, as long
   as the parked one is gone or bound by then. This is the fast path for a user
   waiting on CI.
2. **Bind the set on a node.** Add it back to that node's `github.scopes[].scaleSets`
   with its id and restart the daemon; the session picks the assignment up. Use
   this when the set is one the fleet means to keep serving.

Do not delete a PARKED scale set on GitHub to "clear" it: deletion takes every
job already assigned to it with it, and the set is very likely a sibling's. (A
set this node BINDS that GitHub has stopped delivering for is the opposite case
and is recreated deliberately — see *A bound set GitHub has stopped delivering
for* below, and [ADR 0056](adr/0056-a-stranded-bound-scale-set-is-recreated.md).) Nothing re-routes the work automatically —
cancelling a run needs repository `actions: write`, an authority no node in this
fleet holds, and moving a binding between nodes needs the hub
([ADR 0054](adr/0054-a-parked-scale-set-is-audited-not-trusted.md), ADR 0036).

Alert on

```promql
(fleet_parked_scale_set_assigned_jobs > 0 or fleet_parked_scale_set_busy_runners > 0)
  and on (scope, scale_set) fleet_parked_scale_set_registered_runners == 0
```

which is exactly the doctor row's rule: work on a set this node does not serve,
with no runner registered against it. A registered runner is a listener's — a
sibling serving the set under shared labels — so its presence is what turns the
reading into ordinary traffic. The series are labelled by scope and scale set,
and a node that has not audited exports no series at all — which is why the
alert is not a substitute for the doctor row.

**This alert is advisory. Do not page on it from a single node.** The expression
fires on the mac mini's ordinary backlog as readily as on a stranding. Page only
when the same `(scope, scale_set)` pair satisfies it from EVERY node's audit —
`count by (scope, scale_set) (...) == scalar(count(up{job="fleet"}))` on a fleet where
every node scrapes — or route it to a ticket and confirm by hand with
`fleet scale-sets audit` on each node. Until the hub lands (issues #175/#218)
nothing in this fleet can make that judgement automatically.

### A bound set GitHub has stopped delivering for

`fleet doctor` reports **`FAIL  ingest delivery`** when a set this node SERVES
reads `assigned>0 busy>0 registered=0` on GitHub while this node holds no
instance for it and that reading has stood longer than `timeouts.boot`. The row
names the set and the remedy. Issue #336,
[ADR 0056](adr/0056-a-stranded-bound-scale-set-is-recreated.md).

This is the one scale-set condition a single node may judge alone: the queue,
the instance and the age of the reading are all its own. It happened three times
on 2026-09-21 — node-b's set 17, the mini's set 2, the studio's set 6 — with
jobs queued for hours while every check, including this row, read PASS.

```sh
fleet status --output json | jq '.data.strandedScaleSets'
fleet scale-sets audit --config ./state/fleet.json          # exits 5 on a bound finding
```

The remedy is to recreate the set. GitHub routes a queued job to a scale-set
**id**, the stale counters belong to the object, and no update clears them:

```sh
"$FLEET" scale-sets recreate trf-budgie-linux-amd64-4x8 \
  --config "$STATE_DIR/fleet.json" \
  --confirm recreate-scale-set --reason "stranded bound set, #336"
# repo	linux-4x8	trf-budgie-linux-amd64-4x8	17 -> 19
# restart the daemon so it binds scale set 19; this command does not restart it
```

Then restart the daemon and confirm delivery resumes (it did within ~60 s on
all three occasions):

```sh
fleet queues --output json
fleet doctor --output json | jq '.checks[] | select(.name == "ingest delivery")'
```

The same remedy applies when `scale-sets provision --reconcile-drift --apply`
reports that GitHub kept the old labels (issue #135): in-place updates cannot
change labels, so run `fleet scale-sets recreate`, which tolerates the drift and
creates the replacement with every configured label. Ordinary provisioning
still rejects drift, and the daemon never recreates a set on its own.

The jobs already assigned to the deleted set are lost with it and must be
re-run. Do not use this command on a PARKED set: that set is very likely a
sibling's, and the parked row is evidence, not a verdict (ADR 0054).

### Retiring Linux execution from a Mac

Once ADR 0055's migration has moved every consumer off a Mac's Linux labels,
that Mac's `linuxProfiles`, its Linux scale sets, and its
`linux-runner-base-go` image are inventory rather than capability. Retiring
them is a guarded, mostly reversible procedure, and the step-by-step lives with
the decision rather than here:
[`ADR 0055`, amendment 2026-09-22](adr/0055-linux-work-runs-on-the-linux-node.md#amendment-2026-09-22-retiring-linux-from-the-macs-the-procedure).

Three things are worth repeating where an operator will meet them:

- **There is no `fleet scale-sets retire`.** The three subcommands are
  `provision`, `audit`, and `recreate`, and `recreate` is a delete-then-create
  that always leaves a new GitHub object behind — it is explicitly the wrong
  tool for a parked set. The GitHub objects are deleted by hand.
- **Do not delete `maxLinuxCpu`, `maxLinuxMemoryMb`, or
  `maxLinuxWhenMacosIdle`.** They are named for Linux and are the node's shared
  cross-platform admission envelope; a node that loses them admits nothing at
  all while `fleet doctor` still passes. `fleet config validate` refuses a zero
  envelope, which is the backstop rather than the plan.
- **Validate before restarting.** `fleet config validate --mode authority`
  names any Linux scale set still listed against a node that no longer declares
  Linux profiles. A daemon that polls such a set holds GitHub's jobs forever
  (#164).

After the restart, `fleet instances` and `fleet queues` carry no `linux-*` row,
`fleet doctor` reads `no Linux guests booted on this node`, and
`fleet config policy` publishes a new digest — all three are expected.

### A base image whose runner GitHub will refuse

`fleet doctor` reports `FAIL  runner version` when a base image carries an
`actions/runner` release below the configured floor, or when an image declares no
version at all. ADR 0041, issue #206.

This is the only check here whose failure is **not** something the fleet did
wrong and **not** something the fleet can fix. GitHub enforces a minimum runner
version: 2.329.0 to register at all, and every new release must be installed
within 30 days of its publication. Brownouts on github.com began 24 Aug 2026;
enforcement is permanent from 25 Sep 2026. Every guest here registers from a JIT
configuration with `DisableUpdate` set, so **no runner will ever upgrade itself** —
the version sealed into the image is the version that runs jobs until the image
is rebuilt.

A blocked registration is silent by construction: jobs queue, nodes idle, nothing
turns red. It looks exactly like a quiet day.

```sh
fleet doctor --endpoint "$ENDPOINT" --output json |
  jq '.checks[] | select(.name == "runner version")'
fleet status --endpoint "$ENDPOINT" --output json | jq '.data.runnerImages'
```

| Field | Meaning |
| --- | --- |
| `platform` | `linux` or `macOS`. A node has one image per platform. |
| `vm` | The base image that platform boots. |
| `version` | The `actions/runner` release the image carries, as declared. Empty means nobody has vouched for it. |
| `floor` | The version it is judged against: `runnerVersionFloor`, or 2.329.0. |
| `belowFloor` | The floor verdict alone. `reason` can also fail on a refusal or a closed install window while this stays false. |

The check passes loudly as well as failing loudly: a passing `runner version`
check still prints what each image carries, because the point is that the version
in service is readable without SSH-ing into a guest.

**To find out what an image really carries** — the declaration is the operator's
word and a rebuild can invalidate it:

```sh
# Linux, from any live clone (the manifest and the binary must agree):
tart exec "$INSTANCE" bash -lc 'cat ~/.ci-base-manifest; ~/actions-runner/bin/Runner.Listener --version'

# macOS, from a base image that is not running, without booting it:
hdiutil attach -readonly -nomount ~/.tart/vms/"$IMAGE"/disk.img   # note the APFS Data volume
diskutil mount -mountPoint /tmp/img readOnly diskNsM
python3 -c 'import json;print(json.load(open("/tmp/img/Users/admin/actions-runner/bin/Runner.Listener.deps.json"))["libraries"])' | tr , '\n' | grep Runner.Listener
diskutil unmount /tmp/img && hdiutil detach diskN
```

**When it fires, the remedy is a rebuild, and only a rebuild.** On macOS follow
[`docs/BASE_IMAGE.md`](BASE_IMAGE.md#update-the-runner-in-the-image): it builds an image
under a new name and changes three lines of the configuration, and says what to do on a
node that needs the Android SDK. On Linux refresh the
runner payload per [`docs/LINUX_BASE_IMAGE.md`](LINUX_BASE_IMAGE.md), update
`runner_version=` in the image's `$HOME/.ci-base-manifest`, then update
`baseImageRunnerVersion` in that node's configuration to what was actually sealed. There is no runtime fix and no
restart that helps.

**Raising the floor is an operator action, not an automatic one.** When a new
`actions/runner` release ships, a 30-day clock starts. The daemon reads GitHub's
public release list every six hours, so the check fails on its own once the oldest
release newer than an image is past that window, whatever the floor says. GitHub
publishes no cutoff date, so the finding means "may be refused at any time", and it
does not date the refusal. An unread list judges nothing. The check makes staleness
visible, it does not make it self-correcting.

**`demand_empty_exit_backoff` means one queued job keeps costing instances** that leave without taking
it (ADR 0094). The first two are ordinary. From the third the fleet waits 5, 10, then 15 minutes after
each exit before trying again, for that job alone: every other job launches as it always did. Exits count
per image generation, so a rebuilt image owes nothing for the old one's. The job, its queue age and the
queue SLO are untouched, and nothing is cancelled at GitHub. See `fleet doctor`'s `empty exits` row and
`.data.emptyExitBackoffs`.

**The `image signals` row is display-only.** It never fails, never changes `doctor`'s exit, and changes no
launch decisions, and neither finding reaches anything else.

- `image_generation_not_receiving_jobs`: at least four never-assigned exits on queued jobs, the last within
  30 minutes, and no job assigned on this generation for 30 minutes. A refused runner is one cause, and
  dispatch elsewhere can also cause it, so check before acting.
- `runner_version_refused`: a guest with no record of taking a job logged `Runner version vX is deprecated
  and cannot receive messages` in the last 30 minutes. It is advisory, because a job can write that log.
  Only a container node can read it, because `tart exec` is vsock traffic (#478).

**A refused image still launches.** Nothing holds it back as such: it goes on launching at each job's retry
rate, which is the accepted cost of never throttling a healthy node on evidence that cannot tell the two
apart. The remedy is a rebuild. Update the image reference and `baseImageRunnerVersion` together, because
that pair is the generation exits are counted against.

**A daemon older than this check publishes no `runnerVersionCheck` at all**, and
that renders as a pass with the detail `not reported by this daemon`. That is a
statement about the daemon, not about the images.

### A pinned tool the image does not carry

`fleet doctor` reports `FAIL  image tools` (exit 5) when a scale set's
`requiresTools` pins an exact `tool@version` that its base image's
`baseImageTools` does not declare. ADR 0079, issue #414.

Nothing fails. The job runs, but the setup action downloads the tool first, on
every run and every shard, over the node's uplink. On 2026-10-24 that was 315 MB
per Maestro shard (the macOS image carried 2.6.1 and the workflow pinned 2.10.0)
and a 57 MB Node archive per Linux job. `setup-node` reads `RUNNER_TOOL_CACHE`,
not `PATH`, so Node in the image did not help. Every other check read healthy.

```sh
fleet doctor --endpoint "$ENDPOINT" --output json |
  jq '.checks[] | select(.name == "image tools")'
fleet status --endpoint "$ENDPOINT" --output json | jq '.data.imageTools, .data.imageToolCheck'
```

| Field | Meaning |
| --- | --- |
| `platform`, `vm` | The booted base image, one row per platform. |
| `declared` | `baseImageTools` as declared, sorted. Empty means nobody has declared what it carries. |
| `missing` | Every pinned version the image does not declare. |
| `drift` | The verdict. `fleet_image_tools_missing{platform}` carries the count. |

Matching is exact. `maestro@2.11.0` does not cover a `maestro@2.10.0` pin, and
`node@24.22.1` does not cover `node@22.22.2`. That is how the setup actions
decide whether to download.

**Remedy, in order of preference:**

1. Bake the version into the image in the layout its setup action reads (the
   tool cache for `setup-node`; see `deploy/actions-cache/Containerfile.runner`
   and PR #417 for Node). Then add it to `baseImageTools`.
2. If the consumer's pin is wrong or stale, fix the consumer, and then remove
   the pin from `requiresTools`.

**The declaration is only as good as its upkeep.** A consumer that bumps a pin
in its own repository opens the gap again silently until someone mirrors the
new pin into `requiresTools`. Do that in the same change that bumps a pin on a
self-hosted label. An unmirrored pin bump still shows up as a heavy job in
`fleet traffic` (ADR 0080), which an operator has to read: this check does not
warn on bytes.

A daemon older than this check publishes no `imageToolCheck`. The row then
reads `not reported by this daemon`, which is a statement about the daemon and
not a pass.

### `cache gate unreachable`

`fleet doctor` reports `FAIL  cache gate` (exit 5) when the LAN gate a node's Tart
guests are baked to use did not sign this node's challenge. Nothing is unhealthy:
the guests launched since use GitHub's results service. Off the home network that
is correct. At home it is a fault, because every cache and artifact call is on the
WAN, saves count against GitHub's per-repository limit, and the row is the only
signal.

Check omarchy's gate, then the pinned key against the gate's log line:

```sh
systemctl --user status tart-runner-fleet-cache-gate.service
grep 'identity public key' ~/.local/share/tart-runner-fleet/state/cache-gate.log | tail -n 1
```

ADR 0078's 2026-11-04 amendment gives the rollout order. To turn the check off,
remove `cacheGate` from the node's config and restart its daemon.

The row fails only when every attempt of one proof failed: at each launch the
daemon asks up to three times, 250 ms and 750 ms apart, before it moves a guest
(issue #538). A retry is skipped when it would leave less than 20 s of
`tartControlTimeoutSeconds`, and the daemon's startup probe is a single attempt, so a row
read right after a restart can show one lost probe. Each
failed attempt logs `cache gate did not prove its identity` with the gate, the
attempt number and the cause, for example `dial tcp 192.168.1.64:3017: connect: no
route to host`. Read the cause before the gate: "no route to host" from a Mac whose
SSH session reaches the gate is macOS Local Network privacy, not the gate.

A node with `cacheGate.roamingUrl` says its guests use that roaming gate instead,
or GitHub when they cannot use it; see "Roaming Tart guests" under ADR 0097 below.

On a podman node that configures the gate for its npm cache, the reason says guests
reach npm directly instead. Its Actions cache is image `ENV`, so a failed proof does
not change it.

### `npm cache not ready`

`fleet doctor` reports `FAIL  cache gate` (exit 5) with this reason when the gate
proved itself but its `/npm/` route did not answer. Nothing is unhealthy: guests
launched since go straight to npmjs. At home it is a fault, because every npm byte is
back on the uplink and this row is the only signal. Check Omarchy:

```sh
curl -fsS http://127.0.0.1:3017/npm/-/ping
```

Answering 404 means the gate has no `--npm-cache`, so its drop-in is
not installed. See [The npm read-through cache](#the-npm-read-through-cache-adr-0093).

### A dead guest with no console to leave behind

`fleet doctor` reports `FAIL  guest console` when a node boots Linux guests and
`linuxSerialLogDirectory` is unset — meaning a guest kernel that dies mid-job
leaves no evidence of why. Issues #236, #258, and #259 each ended at *trigger
unidentified* for exactly this reason. ADR 0045.

```sh
fleet doctor --endpoint "$ENDPOINT" --output json |
  jq '.checks[] | select(.name == "guest console")'
```

The check passes loudly too: it prints `serial console captured`,
`serial console NOT captured`, or `no Linux guests booted on this node`. That
last line is the reading on a node that declares no `linuxProfiles` — a Linux
node whose backend is podman, or a Mac that has completed ADR 0055's
retirement. It is a proved absence, not an unread observation: the node has no
Linux guest to lose a console for, so there is nothing to remedy. The
remedy is operational, not a rebuild: verify `tart run --help` advertises
`--serial-path` on that node's tart build, set `linuxSerialLogDirectory` in
`fleet.json`, reload the daemon, and confirm the next instance start creates a
`.log` file there — see [`docs/LINUX_BASE_IMAGE.md`](LINUX_BASE_IMAGE.md) for
the image-side `console=hvc0` half, which the #236 rollout already shipped.

### A drain that is not progressing, and a guest that will not stop

`fleet doctor` reports `FAIL  drain progress` when a durable operation has failed
more than six times, or when an instance has sat in a cleanup state
(`draining`, `deregistering`, `stopping`) for more than ten minutes. The reason
names the instance, the step, the attempt count, and the elapsed time.

```sh
fleet doctor --endpoint "$ENDPOINT" --output json |
  jq '.checks[] | select(.name == "drain progress")'
fleet status --endpoint "$ENDPOINT" --output json | jq '.data.stalled'
```

The same rows render as the `STALLED` table of `fleet status`:

```
STALLED
INSTANCE                          OPERATION                              STEP  ATTEMPTS  RETRYING  DRAIN STATE    HELD
trf-macos-6x12-f458a747883b9a0d   event-drain-trf-macos-6x12-f458a...    stop  67        1h22m19s  deregistering  1h22m19s
```

`STEP` is the whole diagnosis. Read it first:

| `STEP` | Meaning | Action |
| --- | --- | --- |
| `drain_guard` | The fleet cannot read fresh GitHub runner or job state. | Check the `github` observation. Nothing is being killed; the guard is fail-closed. |
| `deregister:runner_busy` | GitHub refuses to remove a runner it considers to be executing a job. | Legitimate for up to GitHub's six-hour job maximum. See the case study below. |
| `confirm_inactive` | Deregistration succeeded but GitHub will not confirm the runner and its jobs inactive. | Check the `github` observation; the fleet retries. |
| `stop` | The guest will not power itself down. | **This section.** |
| `delete` | The guest is off but the backend will not remove it. | Check host disk and the backend's own logs. |

#### A guest that will not stop

A `stop` step that keeps failing means the guest is wedged: its runner is already
deregistered and its deletion already confirmed, so the job is over and all that
remains is to make the VM stop holding the host. The fleet escalates on its own
(ADR 0039) — three graceful stops, then three forced ones, then three that remove
the guest outright — which is roughly four minutes to stop being polite and eight
to remove it. **In most cases the right action is to wait those few minutes and
watch `ATTEMPTS` stop climbing.**

If it climbs past nine, every rung has failed and the operation dead-letters at
once. Confirm the guest really is wedged before doing anything by hand:

```sh
# The VM the fleet cannot stop. On a container node this is `podman ps`.
tart list --format json | jq '.[] | select(.Name == "<instance>")'
tart ip --wait 5 <instance>          # "no IP address found" on a wedged guest
pgrep -fl "tart run <instance>"      # the run process is alive from the host's view
```

A wedged guest may need a manual stop. It is safe here and only here — the
instance is in `deregistering` or `stopping`, so the runner is gone from GitHub
and the job is over:

```sh
tart stop <instance> --timeout 0     # forceful; no graceful wait
```

Never do this for an instance in any other state, and never delete a controller
VM by hand while its row is live (see the ordering note under
[Discharging a dead-lettered cleanup](#discharging-a-dead-lettered-cleanup)).
The fleet completes the drain on its next attempt and reaps the record itself.

#### When discharge is refused

`fleet operations discharge` refuses with `operation_not_dead` while the
operation is still retrying. That is correct — a retrying operation is still
making progress and discharging it would record that a human accepted an effect
the fleet had not finished trying.

On 2026-08-10 that refusal held for ninety minutes because the operation could
not dead-letter at all: the attempt ceiling was 720 and each attempt cost 45
seconds, so the "six hour" bound was in fact fifteen hours. Both bounds are now
real (ADR 0039). An operation dead-letters when **any** of these is true:

- it has failed 720 times;
- it has been retrying for six hours;
- the executor proved the failure permanent — for a drain, the stop ladder ran
  out of rungs, which takes about twelve minutes.

So if `discharge` is refused with `operation_not_dead`:

1. Read `ATTEMPTS` in the `STALLED` table. Under nine, the ladder has not
   finished; wait.
2. Over nine and still `retrying`, the ladder is being re-entered from an
   earlier step — read `STEP` again, because it is no longer `stop`.
3. If the guest is wedged and the queue behind it cannot wait for the ladder,
   perform the manual `tart stop --timeout 0` above. That is the remedy, not
   discharge: discharge closes an operation the fleet can never complete, and a
   guest an operator can stop is one the fleet can complete.

Discharge is for the case where the effect will never happen — a permanently
leaked GitHub registration, the case study below. It is not a way to skip a slow
retry, and it does not release the instance's vector on its own.

### Diagnosing an unavailable GitHub observation

`fleet status` and `fleet doctor` say in one line why a node takes no work. When it
is not ready, the line counts the observations that failed for the same reason:

```
blocked: 18 x GitHub session unavailable: session_create_failed cause=dns (critical_observation_unavailable)
```

A tick that is blocked without an error is also logged once a minute, as
`scheduler plan blocked` with the same reason.

Every ingest observation carries that bounded, credential-free reason in `detail`.
When GitHub gave no answer at all, `cause=` follows it, with the vocabulary of the
`binding ingest failure` log line:

```sh
fleet status --endpoint "unix://$ROOT/state/fleetd.sock" --output json |
  jq '.data.observations | to_entries | map(select(.value.freshness != "fresh"))'
```

| `detail` | Meaning | Action |
| --- | --- | --- |
| `session_expired` | GitHub invalidated the broker session; it is being recreated. | None. Expect `fresh` within one poll interval. |
| `recreated_after_failures` | The failure could not be classified, so the bounded escalation discarded the session. | None, unless it repeats — then treat it as a broker or credential fault. |
| `session_release_failed` | The dead session could not be released yet; recreation is withheld until the bound. | Wait out `githubSessionFailureWindowSeconds`. A refusal counts on its own clock: after as many refusals as `maxConsecutiveFailures` (default 5) the session is discarded WITHOUT the release and a replacement opened, however many healthy polls came between. Before issue #292 a healthy poll reset the count, so a session GitHub would not delete was kept forever — the mini logged this 20–35 times an hour for days. |
| `session_create_failed` | The replacement session could not be opened. | Check GitHub App installation permissions and rate limits. |
| `session_held` | GitHub refused the session with `409`: another session still holds the scale set. Usually this node's own previous process, whose session GitHub has not expired yet (after a crash, a restart, or a laptop waking). The binding waits and retries each poll; the node keeps running ([ADR 0063](adr/0063-an-absent-nodes-work-is-adopted-a-failing-node-excludes-itself.md)). | None if it clears within minutes. If it persists, another daemon is configured with this scale set: run `fleet config validate` over every node's configuration (ADR 0034 §2). |
| `message_poll_failed` | Ordinary long-poll failure that no closer classification fits. | None if transient. |
| `rate_limited` | GitHub answered with its primary or a secondary rate limit. On a `github-rest-*` observation the inventory is already waiting for the window reset, keeps the last snapshot stale, and re-records this detail at the poll interval while it waits, so a wait never reads as an expired observation ([ADR 0088](adr/0088-a-slow-rest-inventory-degrades-its-scope-not-the-node.md)). | None if occasional. A count that climbs across hours means the nodes sharing this installation poll too aggressively — widen the poll interval before GitHub widens it for you, or give a busy scope its own installation. |
| `server_error` | GitHub answered 5xx: the fault is GitHub's own, not this node's network or credentials. | Wait it out; escalate only if it persists across regions or outlives GitHub's status page. |
| `demand_commit_conflict` | A local inbox or lifecycle projection check refused a broker message; the inbox may already be committed. The message is nacked and the session retained for retry only below the existing `MaxConsecutiveFailures` and `FailureWindow` bounds (defaults: 5 failures or 5 minutes). Either bound triggers replacement at the durable inbox cursor so later messages can ingest; a successful ingest resets the accounting. Readiness remains degraded until a successful ingest; remote/session failures still replace the session. | Read the `binding ingest failure` warning for the scope, profile, scale set, and `conflict.check`, `conflict.messageType`, `conflict.runnerRequestId`, `conflict.jobId`, `conflict.runner`, `conflict.instance`, `conflict.other` (the second colliding reservation), and attempted `conflict.from`/`conflict.to` states. Multiple `conflict` groups identify independent refused projections. Check codes: `demand_job_identity`, `reservation_duplicate`, `binding_shape_mismatch`, `binding_metadata_invalid`, `binding_source_cas`, `binding_target_cas`, `binding_rebind_cas`, `instance_state_transition`, `transition_instance_cas`, `transition_idempotent_state`. These are diagnostics, not authorization to alter demand rows. Then see [ADR 0035](adr/0035-a-broker-message-id-is-unique-only-within-its-sequence.md). A restarted message-id sequence resolves itself on the next colliding delivery; anything else is a genuine durable contradiction and needs the demand rows read. |
| `queue_observation_failed` / `queue_observation_stale` | The REST queue inventory is unavailable or aged out for a reason that is neither a rate limit nor a GitHub 5xx (those carry `rate_limited` and `server_error` on the same `github-rest-*` observation). Each request has its own `githubTimeoutSeconds`; the refresh as a whole does not, so a burst of active runs makes it longer, not failed ([ADR 0088](adr/0088-a-slow-rest-inventory-degrades-its-scope-not-the-node.md)). | Check API reachability and the App's Actions permission. |
| `queue_reconcile_failed` | The REST queue snapshot could not be persisted. | Check the database and disk. |

The rate-limited `component loop failure` warning now carries the same
`reason=` attribute, so stderr and the admin API agree. It names the component
and nothing else, so a second, binding-scoped warning names the binding:

```
level=WARN msg="binding ingest failure" scope=knee-repo profile=large \
  scaleSet=2 observation=github-8077185082566234948 reason=demand_commit_conflict \
  phase=commit
```

It is rate limited to one line per binding and reason per minute, on the same
window as the component warning, and it carries no upstream text.

**The line also names what GitHub answered**, which is what turns it from a
category into a diagnosis. Between July and 2026-08 this fleet emitted 2,065
warnings reading `reason=message_poll_failed` and nothing else — equally
consistent with a network blip, a throttle, a misconfigured App and a broker
outage, so they identified nothing at all (issue #292):

```
level=WARN msg="binding ingest failure" scope=rnw-repo profile=small \
  scaleSet=7 observation=github-42 reason=session_release_failed phase=release \
  status=403 requestId=C4A2:1F3D retryAfter=1m0s pollReason=rate_limited
```

| attribute | Meaning | Present when |
| --- | --- | --- |
| `phase` | `poll`, `release`, `create`, `observe` or `commit` — where in a session's life it failed. | Always. |
| `status` | The HTTP status GitHub answered with. | The failure reached an HTTP response. |
| `requestId` | GitHub's `x-github-request-id`. **Quote this upstream.** | GitHub returned one. |
| `retryAfter` | How long GitHub asked the fleet to wait. | GitHub asked. |
| `pollReason` | The poll's own classification, when a later phase overrode `reason`. | The two differ. |

`cause=dns` means that the system could not resolve GitHub. If it said that the
name does not exist, the network's name server could not resolve it either
(ADR 0112). Check the Mac's own connection first. If only virtual machines fail
to resolve a name after an outage, macOS remembers the failure:

```sh
sudo dscacheutil -flushcache; sudo killall -HUP mDNSResponder
```

`pollReason` is the one worth knowing about. A rate-limited poll whose session
then cannot be released, and a dead session whose release fails, both report
`reason=session_release_failed` — and they call for opposite responses: back off,
or stop waiting for a session that is never coming back. `pollReason` is the only
thing that separates them.

An absent fact is **omitted, not zeroed**. There is no `status=0`: a line that
looks like information and is not is the whole complaint issue #292 was filed
over.

### A broker message-id sequence restarted

GitHub's message ids are unique only inside one broker sequence, and GitHub
restarts the sequence (it did so for scale set `8077185082566234948` on
2026-08-01, which stranded every `linux-large` job in that repository for three
days — [ADR 0035](adr/0035-a-broker-message-id-is-unique-only-within-its-sequence.md)).
The fleet detects a restart on the first delivered message that contradicts its
ledger, adopts a new inbox generation, and keeps ingesting. It reports itself:

```
level=WARN msg="broker message sequence restarted" scope=knee-repo profile=large \
  scaleSet=2 observation=github-8077185082566234948 generation=1 \
  retiredMessageId=100000086 adoptedMessageId=100000004
```

**No operator action is required, and there is no command to run.** The
recovery is durable and idempotent, and it applies equally to a database that
was already poisoned before the fix: the next colliding delivery heals the
binding. Do not delete inbox rows or rewind cursors by hand — the hand-written
SQL that ended this incident is exactly what the generation contract replaces.

Investigate only if the line repeats for the same binding on every delivery,
which would mean detection is oscillating rather than converging.

The scheduler component classifies its own failures the same way. Each token
names a distinct repair, so a reasonless `component=scheduler` warning is now a
bug rather than the norm:

| `reason` | Meaning | Action |
| --- | --- | --- |
| `engine_invalid` | The engine is wired without a store, inventory, controller identity, valid mode, or advancing clock. | A deployment fault. Check the generation and its arguments. |
| `scheduler_state_unreadable` | The durable `scheduler_state` row could not be read. | Check the database and disk. |
| `scheduler_state_reseed_failed` | The row was missing and the cold-start reseed was refused. | Check that the database is writable. |
| `scheduler_state_corrupt` | The stored optimization state did not decode. | Recoverable: the row is reseeded on the next tick. Investigate if it repeats. |
| `demand_unreadable` | Durable demand for a binding could not be read. | Check the database; distinct from a stale-statistics binding, which trickles instead of failing. |
| `queue_summary_unreadable` | The canonical queue summary could not be produced. | Check REST reachability and rate limits. |
| `plan_commit_failed` | The plan was computed but the durable store was unavailable. | Check the database, the authority lease, and operation leases. A constraint violation is no longer reported here — it is a refused plan, not an unavailable store. |
| `plan_commit_contended` | The plan lost an optimistic-concurrency race: the durable state moved between the observation it was built from and its compare-and-set. | None. It self-heals on the next tick, which re-observes. Expected under host saturation; investigate only if it never clears. |
| `plan_commit_rejected` | The durable layer refused the plan as malformed, e.g. an unknown profile, a drain of an instance whose durable state cannot be drained, or a write that violates a schema constraint. | Repeats every tick until the inputs change. Reconcile the inventory and configuration; this is not a database fault. Confirm with `scheduler_state.version` never advancing and `plans` gaining no row — see [ADR 0027](adr/0027-one-tick-admits-a-demand-once.md) and [ADR 0028](adr/0028-a-repeated-decision-is-a-new-attempt.md) for the two plans that reached production this way. |
| `plan_invalid` | The scheduler could not form a usable plan, e.g. a live instance with an unrecognized platform. The durable write was never attempted. | Reconcile the inventory; this is not a database fault. |

A blocked plan is not a loop failure. Fail-closed admission on a stale or
unavailable observation returns no error, so it is visible as a non-`ready` plan
status and in `observations` rather than as a warning.

On component `operations`, `operation_lease_renewal_failed` means that a running
operation was ended because its lease was lost or could not be renewed in time.
Its command was killed and the operation is retried; check disk stalls and host
load ([ADR 0108](adr/0108-an-operation-outlives-a-failed-lease-renewal.md)). A
killed container removal can hold podman's storage lock for minutes afterwards.

Component `helping-guest` means that a guest which ran another node's job could not
be ended: GitHub neither removed its runner nor called it busy, or the guest's
ownership record is incomplete. No job is touched. The guest keeps its room, and the
question repeats on every tick. For `runner_scope_unresolved` check that the scope
and profile are still configured, for `deregister_failed` the guest's ownership
record, and otherwise both the App's permissions and whether GitHub is reachable: a
denied removal reads `runner_removal_failed`. `peer_survey_failed` is the start
instead: this node could not read its own job rows, or its own set or an equal set of another
node at GitHub, and starts no guest there until it can
([ADR 0115](adr/0115-a-free-node-runs-a-job-that-waits-at-an-equal-node.md)).

The warning above is rate limited to one line per component and reason per
minute, so it records *that* a loop is failing and never *how often*. Use the
counter for that:

```sh
fleet metrics --endpoint unix://__STATE_DIR__/fleetd.sock | grep fleet_component_failures_total
fleet_component_failures_total{component="scheduler",reason="plan_commit_rejected"} 412
```

`fleet_component_failures_total` is monotonic for the life of the process and
both labels are closed vocabulary, so `rate()` over it separates a loop that
failed once from one that has not committed anything for half an hour — a
distinction the log cannot make. A rising `reason="unclassified"` means a failure
path is missing from the vocabulary and is worth reporting.

A daemon restart is no longer a recovery step for a wedged session: recovery is
per binding and bounded. `githubSessionMaxIngestFailures` (default 5) and
`githubSessionFailureWindowSeconds` (default 300) tune the bound in `fleet.json`;
both are omitted from a rewritten file while they hold the defaults.

Jobs already queued against a discarded session are not redelivered to its
replacement. GitHub binds a queued job to the session that existed when it was
queued, so after a `session_expired` or `recreated_after_failures` event, any
run that was already `queued` needs an operator-driven cancel and re-run. Those
jobs stay visible in `queues` and still breach the queue SLO, so they are not
silent — but the controller must never cancel a user workflow itself.

### `controller authority lost: renew lease` in the daemon log

The daemon exits and its supervisor restarts it. The restart is the expensive
part: the successor re-establishes every scale-set session, on a host that was
already struggling when the renewal failed.

What excludes a second controller is a kernel file lock on
`fleet.db.authority.lock`, which a slow disk cannot take away
([ADR 0106](adr/0106-the-kernel-decides-who-is-the-controller.md)). The lease row
only keeps out releases from before that ADR. It lasts five minutes and is renewed
every ten seconds, so this line now means one of two things:

- **No renewal reached the disk for about five minutes.** Look for storage stalls
  or a saturated host.
- **`lease lost`:** the row expired, was removed, or another controller took it.
  A host that slept longer than five minutes causes it too. Otherwise find out
  what touched the database.

`acquire controller authority: ... lease held` at startup means another controller
is alive, or left a row this one may not take over:

- With `authority lock:` in the line, another process holds the lock. Find it
  before anything else; do not delete the lock file. Deleting it frees nothing
  while that process lives, and then makes the next start wait for the row.
- Without it, the row belongs to an older release or to a deleted lock file. A dead
  owner's row expires by itself, within five minutes, and the supervisor's retries
  then succeed. The same wait applies when rolling back to a release from before
  ADR 0106 right after a hard kill, or after a stop that logged `authority lease
  row not released`; after a clean stop there is none.

### A node draining toward its own update

`fleet status` prints an `UPDATE DRAIN` block above the queues, `fleet doctor`
fails its `update drain` check, and `fleet_update_drain_active` is 1. This is
not a fault: a generation newer than the running one has been sitting under
`releases/` unapplied, and the node has stopped admitting *new* instances so the
live ones can finish and the updater's quiescence gate can pass
([ADR 0048](adr/0048-a-node-arranges-the-quiescence-its-update-needs.md)).

`releases/` here is the one beside the running executable, not beside the
configuration file. A node may run a configuration kept anywhere; a doctor row
reading `running the newest generation on disk` while the updater log repeats
`fleet is not quiescent` and a newer directory sits under `releases/` was the
signature of a release before that rule (ADR 0048, amendment 2026-10-21).

Nothing running is interrupted — that guarantee is ADR 0011's and is untouched.
The queue growing during a drain is the expected cost, not evidence against it.

It ends by itself in one of three ways: the update lands and the process is
replaced; the candidate disappears; or `updateDrainMaxWaitSeconds` (default
7200) elapses, after which the node serves normally for
`updateDrainCooldownSeconds` (default 3600) before trying again.

A daemon restart does not reset the drain. The wait is dated from when the
earliest newer release directory appeared under `releases/`. A restarted daemon
resumes the drain or cooldown it was in, and that phase keeps its original start
time (issue #481). The `pendingSince` field of `fleet status --output json` is
therefore the earliest newer release directory's arrival on disk, not the
daemon's start; when several newer releases are present it can predate the
`candidate` it names, which is the newest.

Nodes that take the same release no longer all drain together. Each node waits
`updateDrainPendingForSeconds` plus its own fixed stagger before it starts. The
stagger is a hash of the scale sets the node owns, in whole seconds, and is
always less than `updateDrainMaxWaitSeconds`. On the defaults, a busy node starts
draining between 30 minutes and 2.5 hours after a release reaches its disk, and
the same node always starts at the same point in that window. The stagger stays
the same across restarts and changes only when the node's scale sets change. A
node that owns no scale set has no stagger. Before this rule every node crossed
the same 30 minutes together, and on 2026-11-08 four nodes stopped admitting
work within twelve seconds of each other while 54 jobs were queued (issue #500,
ADR 0048 amendment 2026-11-08). The stagger makes simultaneous drains less
likely but does not prevent them: two nodes can still get nearby offsets. The
stagger is not published. For a draining node, compare `data.updateDrain.since`
with `data.updateDrain.pendingSince` in `fleet status --output json` to see when
the drain began relative to the pending release. To roll an urgent release out
faster, lower `updateDrainMaxWaitSeconds`: the stagger is always less than it,
so a smaller value narrows the spread (lowering `updateDrainPendingForSeconds`
alone does not).

An operator who needs the capacity back immediately can set
`updateDrainDisabled: true` and restart — a draining node resumes admission
rather than staying stranded. `updateDrainPendingForSeconds` (default 1800)
tunes the shortest wait before a drain starts; the stagger is added to it. All four are omitted
from a rewritten file while they hold the defaults.

If a node is drain-looping — draining, timing out, cooling down, draining again
— the candidate cannot be reached at all: something holds an instance longer
than `MaxWait`. Read `OCCUPANCY` for the hold and its budget rather than raising
`MaxWait`.

Once a drain has reached zero instances, the `update drain` row says which of
two states the node is in. `zero instances and healthy: the release may apply
now` means the transaction's own gate passes and the next updater run installs
the candidate — including on a node that has withdrawn its sessions under host
pressure, which since
[ADR 0052](adr/0052-a-withdrawn-node-still-takes-a-release.md) is updatable
rather than permanently stuck. `zero instances but not healthy (...)` names what
is actually blocking the candidate: the daemon has stopped ticking cleanly or
cannot take one of its critical observations, and no release will apply until it
does. Before ADR 0052 both states rendered as a drain that could run forever,
and one node stayed `prepare update: exit status 5` for a day (#320). A stale
`github-rest-*` inventory whose loop is still writing it does not block a
release ([ADR 0088](adr/0088-a-slow-rest-inventory-degrades-its-scope-not-the-node.md),
#449). It still makes the node NOT READY. An `unavailable` or expired one does
block a release.

To ask the question directly, without waiting for a doctor run:

```sh
fleet status --require-healthy --output json | jq '.data.healthy'
```

`--require-healthy` exits 5 when the daemon is not working. `--require-ready` is
unchanged and stricter: it also requires the node to be admitting, so a
withdrawn node fails it by design.

### A node that withdrew its sessions

`fleet status` prints `SESSIONS WITHDRAWN` above the queues, `fleet doctor`
fails its `session yield` check, and `fleet_session_yielded` is 1. This is not a
fault: the node concluded it cannot admit — the check names the admission
reason — and released the sessions behind its scale sets so GitHub binds new
jobs to a sibling advertising the same labels instead of to a node that will
not run them ([ADR 0047](adr/0047-a-node-that-cannot-admit-yields-its-sessions.md)).

It withdraws once admission has been refused for
`sessionYieldBlockedForSeconds` (default 600) while it ran nothing. Openings
shorter than `sessionYieldHealthyForSeconds` do not restart that clock, so a
gate that flaps still withdraws an idle node; a node with live guests keeps its
sessions and instead advertises only what it holds
([ADR 0096](adr/0096-a-gate-reopens-only-once-it-has-held-open.md)).
`sessionYield.since` in `fleet status --output json` dates a refusal from its
first refused tick. It rejoins by itself once admission has been allowed
continuously for `sessionYieldHealthyForSeconds` (default 120). The operator's job is the cause,
not the withdrawal: read `admission` in `HOST PRESSURE` and clear whatever it
names, usually free disk against `minFreeDiskGb`, free inodes against
`minFreeInodePercent`, or load against
`maxLoadAverage`.

Two facts matter while a node is withdrawn. Its bindings report `stale`
observations detailed `session_yielded`, so it reports NOT READY on purpose —
it is holding no session and observing nothing. And jobs bound to its scale
sets *before* it withdrew do not migrate: like a discarded session above, they
need a cancel and re-run. Withdrawal prevents a backlog; it does not drain one.
It does not stop the node cleaning up after itself either: a withdrawn binding
still observes and deregisters the runners it owns, so a drain of a VM the node
already held completes while it is withdrawn (issue #432). A drain that fails at
`deregister:runner_admin_unavailable` means the binding has no client at all —
it was closed, or never opened its first session — not that it withdrew.

`sessionYieldBlockedForSeconds` (default 600) and
`sessionYieldHealthyForSeconds` (default 120) tune the bounds in `fleet.json`,
and `sessionYieldDisabled: true` turns the behaviour off for a node that should
hold its sessions regardless. All three are omitted from a rewritten file while
they hold the defaults.

### A scale set the membership ladder excluded

Only on a node whose `fleet.json` declares `"membership": "stationary"` or
`"membership": "roaming"` ([ADR 0063](adr/0063-an-absent-nodes-work-is-adopted-a-failing-node-excludes-itself.md)). A node that declares
nothing runs no ladder and none of this applies.

The ladder reads the authority's own scale-set audit. A set the audit judges
**wedged** (the `strandedScaleSets` verdict of ADR 0056: GitHub holds work for
it, no runner is registered, this node holds no instance, and its own queue for
the set is empty) climbs one rung per audit:

| Stage | What the node did | What you see |
| --- | --- | --- |
| `healing` | Closed and reopened that one set's session. Stationary nodes allow 2 attempts, roaming nodes 1. | `fleet doctor`'s `membership` row passes and names the attempt. |
| `excluded` | Released that set's session, so GitHub binds new jobs to a sibling advertising the same labels. The node's other sets keep serving. | `MEMBERSHIP EXCLUDED` above the queues. The `membership` row FAILS. `fleet_membership_scale_sets{stage="excluded"}` is 1. The binding's observation reads `stale` / `session_yielded`. |
| `probation` | Reopened the session once the exclusion elapsed. The next audit decides. | The `membership` row passes and says `probation`. |

An exclusion lasts 4 audit cadences on a stationary node and 2 on a roaming
one. Each consecutive exclusion doubles it, up to 16 cadences. With the
default 15-minute audit that is 1 h (stationary) or 30 min (roaming), at most
4 h. An exclusion ends on elapsed time alone, even without a fresh audit, and
moves the set to `probation`. An audit outage never holds a set out, but stale
or missing evidence freezes every audit-judged step of the ladder.

Jobs GitHub bound to the set before it was excluded do not move (ADR 0047's
measurement). The ladder stops new work from binding there; it does not drain
what is already bound. Those jobs need a cancel and re-run, exactly as before.

The remedy for a set that keeps failing probation is unchanged. Recreate it
with `fleet scale-sets recreate` (ADR 0056) and restart the daemon. The ladder
never deletes a GitHub object. A restarted daemon starts every set back at
`serving`, and a set that is still wedged climbs the ladder again within a few
audits.

To opt in, add `"membership": "stationary"` (or `"roaming"` for a laptop) to
the node's `fleet.json`. It requires `github.scopes` and a non-zero
`github.parkedScaleSetAuditMinutes`, because the audit is the ladder's only
evidence, and `fleet config validate` refuses it without them. It takes effect
only in authority mode.

### A breached queue SLO while the host still has free capacity

`queue_slo_breached` with `admissionAllowed: true` and idle cores is normally
head-of-line blocking, not a fault. The aged global-FIFO head reserves its turn,
and admission behind that reservation is bounded on purpose.

A breach with NO idle cores, on a node whose slots are all held by one GitHub
scope while another scope's queue ages, is the 2026-09-21/22 shape. It is
answered by ordering, not by capacity: inside the aged band, among demands of
one profile, a scope already holding slots yields the next one to a scope
holding none (ADR 0057). Read it from the published queues and instances --
group `.data.queues[].scope` against the repositories in `.data.instances[]` --
and expect the waiting scope to be admitted on the next slot that frees, not
after the holding scope's backlog drains.

The guarantee is that narrow on purpose, and three conditions qualify it before
a wait is a defect:

- **same profile** -- two profiles are two different slots, and the key never
  compares them;
- **no demand of the other platform between them** in the aged band, which is
  ADR 0049's boundary and a barrier to this key;
- **no higher effective tier** on the incumbent -- a declared tier still
  overtakes, bounded by escalation (ADR 0037).

Read occupancy from the host vector rather than from what looks busy. A scope
whose only instance is `online-idle`, `draining`, `deregistering` or `stopping`
is still occupying that core and still holds its share of the node, even though
its repository's cap slot may already be released (ADR 0043 releases the cap
early on purpose, and ADR 0057's amendment for issue #350 says fair share does
not borrow that edge). A scope looks empty only once its guest has stopped
charging the host.

With all three satisfied, a wait longer than one job on that node is a fleet
defect, not a policy: report it with the queue rows and the instance list.

Both halves of the answer are published. Do not reconstruct them:

```sh
fleet status --endpoint "unix://$ROOT/state/fleetd.sock" --output json |
  jq '{reservation: .data.reservation, envelope: .data.envelope, queues: .data.queues}'
```

`reservation.axis` says WHY the head is refused; `envelope` says what it was
refused AGAINST. **Read a `vector` hold against `agedCpu`/`agedMemoryMiB`/
`agedSlots`, never against `cpu`/`memoryMiB`/`slots`** — the two differ by the
advisory CPU-idle clamp, which aged work does not pay, and comparing the head to
the young vector is how issue #263 spent hours proving an impossibility.

An older daemon omits `envelope`, and a tick whose observation was unusable
publishes none; only then fall back to deriving it from `instances` and
`hostPressure`. Reading the head's configured vector against the published
envelope, there are two cases:

- The reserved head **does not fit** what is free: it is waiting for a live
  instance to exit, not for the queue behind it to stay idle, so work that fits
  the residual — Linux *or* macOS — is admitted every tick behind it
  ([ADR 0017](adr/0017-infeasible-reservation-residual-backfill.md),
  [ADR 0029](adr/0029-remainder-admission-behind-a-reservation.md)). A queue
  still frozen in this state with a demand that fits is a bug worth reporting;
  that is exactly the 2026-08-02 incident, where a `maestro` fitting the four
  free cores waited over an hour behind an `xl` head that could not use them.
  Work in the head's **own** repository is admitted here too, but only up to the
  slack its cap leaves once the head's own slot is set aside — so a repository
  at its last free slot still lends nothing to work behind the head. A macOS job
  that goes before the head may take that slot
  ([ADR 0030](adr/0030-a-reserved-head-holds-one-repository-slot.md)). Read the
  cap and the live instance count for that repository before calling it a wedge.
- The reserved head **does fit** what is free: it is blocked by a non-resource
  gate, usually its repository cap. Its whole vector is then held for it and
  only the leftover is lent out, so a queued job larger than
  `free - reservation` correctly waits. This is policy, not a wedge.

Neither case is repaired by restarting the daemon. Both clear when the blocking
instance finishes; the reserved head is re-checked first on every tick and takes
the first vector large enough for it.

A queue whose OLDEST is implausibly ancient (days) on a node that was recently
down is usually not real work: rows delivered before an outage outlive jobs
that finished during it. Since issue #315 the tick itself retires any
`JobAvailable` row older than 48 h — double GitHub's own 24-hour job-start
bound — and logs `overdue demand expired` with the count, so the condition
clears within a tick of the daemon returning and no longer needs the manual
`expired_at` SQL this section once required.

If the arithmetic says the head fits and it is still not admitted, the fault is
one level up from the scheduler and the envelope will look unremarkable. Check
that this node's config carries the keys its peers carry — `mixedPlatformAdmission`
above all, whose absence sends every tick with an infeasible macOS head into
`planMacHandoff`, which drains an aged *Linux* instance and plans nothing when
there is none. That is the whole of issue #263: the studio stalled Linux
admission behind every long macOS build for weeks because one node had the key
and the other did not.

Since [ADR 0053](adr/0053-a-node-declares-the-policy-it-runs-with.md) each node
declares the load-bearing subset of its own configuration, so this is one
command rather than a hand-written diff of one block. Compare the two nodes
after any config change:

```sh
fleet config policy ./state/fleet.json /path/to/peer-fleet.json
```

Without file access on the peer, compare what each node published about itself
instead — `data.policy` is in the status document, so this needs no SSH at all:

```sh
fleet status --output json > node-a-status.json       # on this node
fleet status --output json > node-b-status.json       # from the peer
fleet config policy node-a-status.json node-b-status.json
```

It exits `5` and prints one row per disagreeing key — `macosBurst.mixedPlatformAdmission`
included, with `true` against the `false` an absent key means — `0` when the two
agree, and `2` when it could not read a side. `fleet status` prints
`policy <digest-prefix>` and `fleet doctor` carries the same digest on its
informational `policy` row, so two nodes that are already known to match can be
confirmed by eye before anything is diffed. `fleet config validate` with both
paths still applies ADR 0034's cross-node rules, which is a different question:
legality, not agreement.

### A job waiting on one node while its sibling has room

Two nodes that advertise the same labels split a scope's jobs by the capacity
each scale set last advertised, and a job GitHub has placed never moves. Since
[ADR 0076](adr/0076-a-nodes-residual-is-offered-once.md) a node divides its
residual among its scale sets once. Everything the sets are offered beyond
what they hold could start on the node at once, so a burst across several
scopes lands on whichever node has the room. A set whose scope has a job
queued that the node has not been handed is served first. The remainder
rotates every 30 seconds.

Expect a set to advertise what it holds plus one free slot while its node is
full, or exactly what it holds once one job waits here for a guest or while its
node is behind a host-pressure gate (ADR 0084), or while running macOS guests
and queued macOS demand hold the CPU or memory its Linux vector needs
(ADR 0085), even though
its scope's queue is not empty. Its scope's
next job then goes to a sibling whose matching set advertises room, or waits here as the set's one
not-yet-startable job (ADR 0082).

A job that waits here is not stuck here. After 90 seconds an equal node with room and
nothing of its own to start runs it
([ADR 0115](adr/0115-a-free-node-runs-a-job-that-waits-at-an-equal-node.md)). That node
logs `helping another node` with the job and the scale set, and its guest has a
`helpsSet` in `fleet status --output json`. Nodes are equal for a job if their scale sets
have the same labels apart from the set's own name; `fleet scale-sets audit` lists them.
Only a node in authority mode helps, and only while `parkedScaleSetAuditMinutes` is not
off.

Three readings would be a defect to report with the queue rows and instance
lists of both nodes:

- a job **placed** on a node (`fleet queues` shows it delivered) while that
  node had no free slot and its sibling had one;
- a node whose sets advertise nothing for longer than one REST refresh while it
  has a free slot and a scope it serves has a job queued;
- a job `queued` in a scope a node serves that `fleet scale-sets audit` shows
  assigned to no set (`assigned=0` on every matching set) for more than a few
  minutes, while at least one matching node is neither behind a host-pressure
  gate nor held by macOS guests or queued macOS demand: the standing offer of
  ADR 0082 should have prevented it. When every matching node is gated
  (ADR 0084) or held by running macOS guests and queued macOS demand that the
  job's vector cannot fit beside (ADR 0085), an unassigned job is expected.
  GitHub does not reconsider that placement when a guest exits or a gate
  opens, so the job stays queued: once a matching set advertises room, cancel
  and rerun it;
- either of the above while the node's ticks are failing. A tick that cannot
  plan keeps the last view rather than advertising the configured maximum, so
  a struggling node invites no more work than it last knew it could start.

## The LAN Actions cache (ADR 0078)

A podman node can serve its own guests' GitHub Actions cache instead of sending
every save and restore over the WAN. It is three pieces, all in
`deploy/actions-cache/`:

| Piece | What it is | Where it listens |
| --- | --- | --- |
| `tart-runner-fleet-actions-cache.service` | falcondev-oss/github-actions-cache-server v9.10.0, a rootless quadlet | `127.0.0.1:3018` only |
| `tart-runner-fleet-cache-gate.service` | `fleet cache-gate`: refuses pull-request saves, routes cache calls to the server and everything else to GitHub | `0.0.0.0:3017` (guests use `host.containers.internal:3017`) |
| `localhost/trf-runner-amd64:<base>-actions-cache.N` | the node's runner image plus `runner-tools.txt` (the tool list the arm64 Tart base shares, `zstd` included), the results-URL patch and `ACTIONS_RESULTS_URL` | — |

Nothing changes for a node until `executor.image` names the patched image. The
two services can run for days beforehand without any guest using them.

Keep the sidecar's `ContainerName=fleet-actions-cache` outside the reserved
`trf-` runner namespace. Issue #415 reproduced the old `trf-actions-cache`
name making the scheduler unavailable with `untracked controller VM requires
reconciliation`, even before any runner used the cache. To repair an existing
installation, stop only the cache service, install the corrected quadlet,
reload systemd and start that service again. Keep its data directory. Do not
delete runner instances or alter fleet state to work around a sidecar name.
Verify `fleet doctor` reports scheduler ready after the next observation.

### Budget

| Node | `CACHE_MAX_SIZE_BYTES` | Disk free before | Memory cap |
| --- | --- | --- | --- |
| ubuntu-vitalii (site B) | 64424509440 (60 GiB) | 305 GB of 914 GB | 1.5 GiB, 2 CPUs |
| omarchy (site A) | 64424509440 (60 GiB) | 461 GB of 930 GB | 1.5 GiB, 2 CPUs |

60 GiB is six repositories at GitHub's own 10 GiB each. Past it, the server
evicts least-recently-used entries; independently it deletes entries nobody
restored for seven days. Both budgets leave the node far above its
`minFreeDiskGb` floor with every runner container at its profile's disk size.

### Install on a node

Do this between rollouts, never during another node update or drain: read
`fleet status` on every node first. The `fleet` release must contain
`cache-gate` (`fleet cache-gate --listen x` prints its usage).

```sh
set -eu
REPO=/path/to/a/clone/of/tart-runner-fleet
mkdir -p ~/.config/containers/systemd ~/.local/share/tart-runner-fleet-actions-cache
install -m 0644 "$REPO/deploy/actions-cache/tart-runner-fleet-actions-cache.container" ~/.config/containers/systemd/
install -m 0600 /dev/null ~/.config/tart-runner-fleet-actions-cache.env
echo 'CACHE_MAX_SIZE_BYTES=64424509440' > ~/.config/tart-runner-fleet-actions-cache.env
install -m 0644 "$REPO/deploy/actions-cache/tart-runner-fleet-cache-gate.service" ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user start tart-runner-fleet-actions-cache.service
systemctl --user enable --now tart-runner-fleet-cache-gate.service
```

A quadlet unit is generated, so it is started rather than enabled; its
`[Install]` section starts it at boot.

Build the runner image from the node's **current** `executor.image`:

```sh
BASE=$(jq -r .executor.image "$CONFIG")
podman build --build-arg BASE="$BASE" \
  -t "localhost/trf-runner-amd64:${BASE##*:}-actions-cache.1" \
  -f "$REPO/deploy/actions-cache/Containerfile.runner" "$REPO/deploy/actions-cache"
```

### Browser tests on the graphics chip

[ADR 0116](adr/0116-browser-tests-draw-on-the-nodes-graphics-chip.md) gives the node's graphics chip
to one runner profile. Every node that serves the label needs all four things below, in this order. A node
with the scale set but without the grant would run the jobs on the CPU.

1. **Access.** The container's user has no groups of the host, so everyone must be able to open the
   render node. `ls -l /dev/dri/renderD128` shows `crw-rw-rw-` on Arch Linux. On Ubuntu, add a rule once. It lets
   every account of the machine compute and draw with the chip, but not reach the screen:

   ```sh
   echo 'SUBSYSTEM=="drm", KERNEL=="renderD128", MODE="0666"' | sudo tee /etc/udev/rules.d/70-render-node.rules
   sudo udevadm control --reload && sudo udevadm trigger --subsystem-match=drm --action=change
   ```

2. **The driver.** `Containerfile.runner` installs it, but only builds on an unpatched base. Add it to the image a node
   already runs as one layer, under the next number:

   ```sh
   printf 'FROM %s\nUSER root\nRUN apt-get update && apt-get install -y --no-install-recommends mesa-vulkan-drivers && rm -rf /var/lib/apt/lists/*\nUSER runner\n' \
     "$BASE" | podman build --pull=never -t "$IMAGE" -
   ```

   `scripts/check-runner-image.sh` fails on an image without the driver. From inside a container the chip must appear by its name, `AMD Radeon ... (RADV ...)`; `llvmpipe` alone is the CPU:

   ```sh
   podman run --rm --device /dev/dri/renderD128 --user root "$IMAGE" \
     sh -c 'apt-get update -qq && apt-get install -y -qq vulkan-tools >/dev/null && runuser -u runner -- vulkaninfo --summary' | grep deviceName
   ```

3. **The configuration**, once the node runs a release that knows `gpuProfiles`; an older one refuses the key. Put
   everything into one copy of the active configuration: the image, the profile, its grant, and a scale set in the
   scope of the one repository whose jobs need it, never of an organization. That repository must be trusted: its jobs
   share the chip with the host, and graphics memory is outside the container's memory limit. Name the set after the
   node, with `sharedLabels: true` when another node serves the label too, and a truthful `maxCapacity`:

   ```json
   "linuxProfiles": [{"id": "linux-gpu", "label": "trf-linux-amd64-gpu", "cpu": 4, "memoryMb": 6144, "diskGb": 50}],
   "executor": {"image": "<the image of step 2>", "gpuProfiles": ["linux-gpu"]}
   ```

4. **Activation.** Provision the set, which writes its ID into the copy, validate the copy, and only then activate it, once.
   The updater goes back to the old file by itself if the node does not get ready, and skips a path that is already active.

   ```sh
   fleet scale-sets provision --config "$COPY" --apply --write \
     --confirm provision-scale-sets --reason "browser tests on the graphics chip"
   fleet config validate --mode authority "$COPY"
   fleet update apply-latest --mode authority --config "$COPY" --confirm automatic-release-update
   ```

A job asks for it with `runs-on: [self-hosted, trf-linux-amd64-gpu]`. The label of the shape, here
`trf-linux-amd64-4x6`, reaches the set too.

To take the chip away again, or before a rollback to a release without `gpuProfiles`, activate a copy without the scale
set, the profile and the grant. The scale set stays at GitHub and still takes jobs that nobody runs. If the other node
keeps its own set, delete this node's set at GitHub once it holds no job, because deleting it drops the jobs it
holds. If no node keeps one, first change the workflows that ask for the label. On Ubuntu, also delete the udev rule
and run the second command of step 1 again. If the chip is missing, first cancel the jobs that wait for it on this
node: the updater refuses to activate anything while their containers are still being tried.

### Byte counters (ADR 0080)

`fleet cache-gate --metrics-listen 127.0.0.1:3019` serves
`fleet_cache_gate_bytes_total{upstream,direction}` on loopback only. It is
refused on any non-loopback address, and the guest-facing `:3017` never serves
it. The shipped unit passes the flag, and `--identity-key` beside it. Install
that unit only once the node's `fleet` release understands both; an older release
exits with its usage text and systemd restarts it in a loop.
`cache/to_guest` is what guests read from the LAN cache, and `npm/to_guest` what they
read from the npm cache (ADR 0093), and `npm/from_registry` what that cache really drew from
npmjs. The npm series exist only on a gate with `--npm-cache`, so their absence means the route is off. Subtract both increases from `fleet traffic`'s
receive bytes for the WAN estimate (see
[`AGENT_RUNBOOK.md`](AGENT_RUNBOOK.md#analyze-ci-traffic)).

### Health

```sh
curl -fsS http://127.0.0.1:3018/health        # the server: prints healthy
curl -fsS http://127.0.0.1:3017/health        # through the gate: prints healthy
podman healthcheck run fleet-actions-cache && echo ok
podman run --rm "localhost/trf-runner-amd64:<tag>" \
  curl -fsS http://host.containers.internal:3017/health   # what a guest sees
curl -fsS http://127.0.0.1:3018/metrics | grep -E '^cache_(requests_total|storage_bytes)'
tail ~/.local/share/tart-runner-fleet/state/cache-gate.log # one line per refused save, at most 60 a minute
```

The quadlet's health check kills the server after three failed probes and
systemd restarts it. The gate restarts on any exit. A server that logs
`Listening on http://[::]:3000` and then exits 137 about a minute later, with
`NRestarts` climbing, is being killed by a probe that cannot run: read
`podman inspect fleet-actions-cache --format '{{json .State.Health}}'`. The
probe carries no quoting because Podman 5.7's Quadlet dropped the closing quote
of a nested-quote `HealthCmd`; every probe then failed with `unterminated
quoted string` and the server never stayed up on that node. A guest that cannot reach the
server logs `Failed to restore` / `Failed to save` as warnings and runs cold; its
artifact uploads do not touch the server.

A health check that runs for minutes while the controller stops ticking is usually
finishing a removal that was killed: it holds `storage.lock` (its PID is in
`/proc/locks`) and deletes `~/.local/share/containers/storage/overlay/tempdirs`.
Let it finish; killing it hands the same work to the next podman command. The
controller deletes a container's files before `podman rm`, so this should be rare
([ADR 0107](adr/0107-a-container-removal-is-not-cut-short.md)).

The gate judges a refusal before the cache server verifies the token, so it
bounds what an unverified caller can cost it: a refused scope is quoted to at
most 128 bytes, refusals are logged at most 60 a minute with the excess counted
in one `cache write refusals suppressed` line, an idle keep-alive connection is
closed after two minutes, and a request body that delivers nothing for 60
seconds is cut. There is no whole-request timeout, so a long save that keeps
sending is never interrupted.

### Enable and verify

1. Copy the node's configuration, set `executor.image` to the patched tag,
   `fleet config validate` it, swap it in, and restart the daemon. Running
   containers keep their image; only new guests get the patched one.
2. On the next job on that node, the "Set up job" log shows nothing new. Look
   instead for `Cache saved with key` on a default-branch run, and confirm the
   entry is local:
   `curl -s http://127.0.0.1:3018/metrics | grep cache_storage_bytes`.
3. A pull-request save must log `Failed to save: ... permission_denied` and add
   a `cache write refused` line to `cache-gate.log` naming `refs/pull/N/merge`.

### Upgrade the server from v9.8.0 to v9.10.0

Do this between rollouts, one node at a time. Cache calls in flight fail when the
service stops, and jobs run cold until it is back. On its first start v9.10.0
migrates the database, and v9.8.0 then refuses to start on it (`corrupted
migrations`), so back the database up while the service is stopped:

```sh
set -eu
REPO=/path/to/a/clone/of/tart-runner-fleet
UNIT=~/.config/containers/systemd/tart-runner-fleet-actions-cache.container
DATA=~/.local/share/tart-runner-fleet-actions-cache
BACKUP=~/.local/share/tart-runner-fleet-actions-cache-v9.8.0
podman pull "$(sed -n 's/^Image=//p' "$REPO/deploy/actions-cache/tart-runner-fleet-actions-cache.container")"
test -f "$DATA/sqlite.db"
test -f "$UNIT"
mkdir "$BACKUP"
systemctl --user stop tart-runner-fleet-actions-cache.service
cp -a "$DATA"/sqlite.db* "$BACKUP"/
cp -a "$UNIT" "$BACKUP/unit.partial"
mv "$BACKUP/unit.partial" "$BACKUP/tart-runner-fleet-actions-cache.container"
install -m 0644 "$REPO/deploy/actions-cache/tart-runner-fleet-actions-cache.container" "$UNIT"
systemctl --user daemon-reload
systemctl --user start tart-runner-fleet-actions-cache.service
```

If the block stops early, look in the backup directory. `tart-runner-fleet-actions-cache.container`
is written there last, so without it nothing has changed yet: start the service again.
With it, run the rollback block below. Either way, delete the backup before you try again.

After a complete run, do the checks under Health, and confirm that
`podman inspect fleet-actions-cache --format '{{.ImageName}}'` names the new digest.
Delete the backup once the new version has served a normal day of CI.

To go back, run this block. It can be repeated if it is interrupted:

```sh
set -eu
UNIT=~/.config/containers/systemd/tart-runner-fleet-actions-cache.container
DATA=~/.local/share/tart-runner-fleet-actions-cache
BACKUP=~/.local/share/tart-runner-fleet-actions-cache-v9.8.0
test -f "$BACKUP/sqlite.db"
podman pull --policy=missing "$(sed -n 's/^Image=//p' "$BACKUP/tart-runner-fleet-actions-cache.container")"
systemctl --user stop tart-runner-fleet-actions-cache.service
rm -f "$DATA"/sqlite.db*
cp -a "$BACKUP"/sqlite.db* "$DATA"/
install -m 0644 "$BACKUP/tart-runner-fleet-actions-cache.container" "$UNIT"
systemctl --user daemon-reload
systemctl --user start tart-runner-fleet-actions-cache.service
```

The backup holds the database, not the 60 GiB of entries. Entries saved, merged or
evicted since then become cache misses, never wrong data. The files v9.10.0 wrote are
outside the size budget until the server removes them a day or two later, so check the
free disk space first.

Do not go to v10 by changing the digest. It clears the storage of a database older
than v9.10, and its image has no shell and no `wget`, so the quadlet's health probe
would fail every time and kill the server in a loop. See the 2026-12-23 amendment of
[ADR 0078](adr/0078-a-node-serves-its-guests-actions-cache-pull-requests-only-read-it.md).

### Roll back

1. Restore the previous `executor.image` and restart the daemon. New guests use
   GitHub's cache again.
2. Wait until no container from the patched image is running
   (`podman ps --filter ancestor=<patched tag>`): they still send artifacts
   through the gate.
3. Then, if wanted, `systemctl --user disable --now tart-runner-fleet-cache-gate.service`
   and `systemctl --user stop tart-runner-fleet-actions-cache.service`. The
   cache directory can stay; it is only read again when the image is.

## The npm read-through cache (ADR 0093)

The home site only. Omarchy hosts it. Omarchy, the Mac mini and the MacBook read it over
the home LAN. Ubuntu and the Mac Studio stay direct, and the MacBook goes direct away
from home. Cache data never crosses cloudflared, which stays admin and health only.

| Piece | What it is | Where it listens |
| --- | --- | --- |
| `tart-runner-fleet-cache-gate.service.d/npm-cache.conf` | gives the gate its `/npm/` route and cache directory | the gate's existing `:3017` |
| `tart-runner-fleet-npm-cache-prune.timer` | holds the storage to its limits, about every five minutes | — |
| `tart-runner-fleet-npm-cache-freeze.service` | freezes the cache if the prune is killed or never starts | — |
| `cacheGate.npmRegistry` in a node's config | the registry that node's guests may be given, on each launch's proof | — |

Nothing changes for a node until its config has `npmRegistry`. The drop-in and the timer can
run for days beforehand with no guest using them. There is no separate server: the gate is the
cache, and only the gate reads or writes its directory.

### Install on Omarchy

Do this between rollouts, never during another node update or drain. The `fleet` release
must understand `--npm-cache`, because an older one exits with its usage text and systemd
restarts it in a loop.

```sh
set -eu
REPO=/path/to/a/clone/of/tart-runner-fleet
mkdir -p ~/.config/tart-runner-fleet-npm-cache ~/.config/systemd/user/tart-runner-fleet-cache-gate.service.d
# Its own btrfs subvolume, so that a qgroup limit can be added later with no migration. A rollback
# leaves it in place, and an install then reuses it. A subvolume's root is always inode 256, and
# reading that needs no root, unlike `btrfs subvolume show`.
STORAGE=~/.local/share/tart-runner-fleet-npm-cache
if [ ! -e "$STORAGE" ] && [ ! -L "$STORAGE" ]; then
  btrfs subvolume create "$STORAGE"
elif [ -L "$STORAGE" ] || [ ! -d "$STORAGE" ] || [ "$(stat -c %i "$STORAGE")" != 256 ] || [ "$(stat -f -c %T "$STORAGE")" != btrfs ]; then
  echo "$STORAGE exists and is not a btrfs subvolume: migrate it first (see below)" >&2
  exit 1
fi
install -m 0755 "$REPO/deploy/npm-cache/prune-npm-cache.py" ~/.config/tart-runner-fleet-npm-cache/
install -m 0644 "$REPO/deploy/npm-cache/tart-runner-fleet-npm-cache-prune.service" \
  "$REPO/deploy/npm-cache/tart-runner-fleet-npm-cache-freeze.service" \
  "$REPO/deploy/npm-cache/tart-runner-fleet-npm-cache-prune.timer" ~/.config/systemd/user/
install -m 0644 "$REPO/deploy/npm-cache/tart-runner-fleet-cache-gate.service.d/npm-cache.conf" \
  ~/.config/systemd/user/tart-runner-fleet-cache-gate.service.d/
systemctl --user daemon-reload
# The limits go on before the cache can take any traffic.
systemctl --user enable --now tart-runner-fleet-npm-cache-prune.timer
systemctl --user restart tart-runner-fleet-cache-gate.service
curl -fsS http://127.0.0.1:3017/npm/-/ping
```

Restarting the gate interrupts Actions cache calls in flight, which those jobs treat as
warnings, and artifact uploads, which they do not. Do it with no guest running.

If the install refuses because `$STORAGE` is not a btrfs subvolume, move it aside and run the install
again. The cache is rebuildable, so nothing needs copying. Do this with no guest naming the cache:

```sh
mv ~/.local/share/tart-runner-fleet-npm-cache ~/.local/share/tart-runner-fleet-npm-cache.old
```

Delete the `.old` directory once the cache serves again.

### Moving a node off Verdaccio

Omarchy still has what the first design installed. It is idle, because no guest names it. Remove it before
installing the above, with no guest naming the cache, so that nothing can read a half-removed cache:

```sh
systemctl --user disable --now tart-runner-fleet-npm-cache-prune.timer
systemctl --user stop tart-runner-fleet-npm-cache.service
rm -f ~/.config/containers/systemd/tart-runner-fleet-npm-cache.container
rm -f ~/.config/tart-runner-fleet-npm-cache/config.yaml
rm -f ~/.config/systemd/user/tart-runner-fleet-npm-cache-stop.service
systemctl --user daemon-reload
podman rmi docker.io/verdaccio/verdaccio@sha256:8fc9be34bc675ccc96f7c68c7999911fdac8019158a9f79239b68776507d8e5b
rm -rf ~/.local/share/tart-runner-fleet-npm-cache/data
```

The last line matters: the prune refuses, and freezes, a directory holding anything the gate did not write. The
subvolume itself stays, and the install above reuses it. Until the new drop-in is in place, the old one is harmless: a
gate restarted on it starts normally and answers `/npm/` with 404, because `--npm-upstream` names a registry and the
route needs `--npm-cache`.

### Enable a node

Add the key, `fleet config validate`, swap the file in, and restart the daemon. The Mac
mini goes first, because it never roams:

```json
"cacheGate": {"url": "http://192.168.1.64:3017/", "publicKey": "…", "npmRegistry": "http://192.168.1.64:3017/npm/"}
```

Then Omarchy, whose guests need pasta's name for the host, and which proves the gate on
loopback:

```json
"cacheGate": {"url": "http://127.0.0.1:3017/", "publicKey": "…", "npmRegistry": "http://host.containers.internal:3017/npm/"}
```

Then the MacBook, with the Mac mini's values, while it is at home. After each, `fleet
doctor` on that node must read `verified … npm cache …`, and one of its jobs must move the
counter. The counter lives in the gate, so **run this on Omarchy, whichever node ran the
job**. It counts every node's guests, so read it across a job on that node alone:

```sh
ssh omarchy "curl -fsS http://127.0.0.1:3019/metrics | grep 'upstream=\"npm\"'"
```

That doctor row is the host's own probe. A guest also asks from its own network and can
stay direct while the row passes, which is why a job moving the counter is the check.

Validation refuses a hostname, a public address, HTTPS and anything but the gate's own
host and port, so a tunnel address cannot be configured. Ubuntu and the Mac Studio never
get this key.

### What a launch does

The node proves the gate and removes any `~/.npmrc` an earlier attempt wrote. If it cannot
show that file is gone, the runner does not start, because that guest may still name a gate
this launch did not prove. Then it asks the npm route, and asks again from inside the
guest, where only an exact 200 counts. Only when both answer does the guest get a new file.
Anything else, including a failed write, means no file, which means npmjs. A guest image
must not bake a `~/.npmrc`: a guest with its own is left alone and goes direct.

[USAGE.md](../USAGE.md#the-npm-cache-at-the-home-site) says what each client does and how
a job opts out.

### What happens when something fails

| What failed | What a job sees |
| --- | --- |
| npmjs, with metadata cached | Stale metadata, and no error |
| npmjs, with nothing cached | A `502`, which pnpm retries, as a direct install would fail too |
| The disk, or the cache frozen | Nothing: hits serve and misses pass straight through to npmjs |
| The gate restarted or killed | Retries, and about a minute lost at worst. `kill -9` mid-burst left 4 installs of 4 green |
| The gate down past about 70 s | **The install fails and needs a rerun.** There is no fallback mid-job: no client can change its registry. The rerun gets a fresh launch, which goes direct |

Actions cache and artifact calls are not affected by anything in this path except the gate process itself going down.

### Disk: limits and what enforces them

`tart-runner-fleet-npm-cache-prune.timer` holds the gate's cache directory to its limits about every five minutes:

| Limit | Value | What happens |
| --- | --- | --- |
| Size | 40 GiB in `~/.local/share/tart-runner-fleet-npm-cache/data` | evicts the least recently used files, down to 32 GiB |
| Reserve | 100 GiB free on the filesystem (`minFreeDiskGb` plus 40 GiB) | freezes new writes and keeps every cached file; thaws only above the reserve plus `--margin-gib` (8 GiB), so it does not flap |
| Write floor | 60 GiB free (`--floor-gib`, defaulting to the same 60 GiB as the gate's `--write-min-free-bytes`; the npm route enforces that only with the gate's artifact write budget, and the standalone drop-in sets none) | evicts the least recently used files, even below the size limit |
| Under the reserve (or under reserve plus margin while frozen), cannot get back under the size limit or above the floor, or cannot enforce at all | | freezes the cache and confirms it, and the prune unit reads `failed` |
| Backstop | the node's own `disk reserve` and `inode reserve` (ADR 0083) | stops admission |

Eviction needs no restart and no quiet moment. A reader with a file open keeps its bytes, the next read fetches the file
again, and anything touched in the last 15 minutes is left alone. The order relies on access time, so it is coarse on
`relatime`, where a repeat read moves it at most once a day, and roughly age on `noatime`.

It deletes only in that exact directory, refuses a symlink or a mount on the way there, and the unit can write nowhere
else. Anything in that directory the gate did not write freezes the cache rather than being deleted.

It is a timer, not a hard quota. Runs never overlap, so a slow run stretches the gap, and growth past the limit between
checks has no strict bound. A kernel-enforced cap needs root.

```sh
systemctl --user list-timers tart-runner-fleet-npm-cache-prune.timer
journalctl --user -u tart-runner-fleet-npm-cache-prune.service -n 5 -o cat   # size, free, evicted
```

**A frozen cache is safe, and needs no rush.** With no write permission on its directory, the gate serves what it holds
and passes every miss straight to npmjs, so jobs keep working and only the saving is lost. The next run that gets back
inside the limits thaws it by itself.

**If the prune unit reads `failed`, read its journal.** Exit 1 means it froze the cache. If it was killed at its 300 s
timeout or never started, `tart-runner-fleet-npm-cache-freeze.service` froze the cache instead. **Exit 3, or that freeze
unit reading `failed`, means the freeze could not be confirmed, so the cache may still be growing, and needs you now.**
Clear the failed state once the cause is fixed:

```sh
systemctl --user reset-failed tart-runner-fleet-npm-cache-prune.service tart-runner-fleet-npm-cache-freeze.service
```

To empty the cache by hand, at any time, since running installs just fetch again:

```sh
find ~/.local/share/tart-runner-fleet-npm-cache/data -type f -delete
```

### A bad package

A version npmjs removed leaves metadata within 10 minutes, because the document is replaced whole. Its tarball stays until
evicted, and only a lockfile already pinning that version can ask for it, which then fails its integrity check only if the
bytes changed. To remove everything at once, empty the cache as above: objects are stored under a hash, so a single package
has no path of its own.

### Roll back

1. Remove `npmRegistry` from a node's config and restart its daemon. New guests get no
   setting. **Existing Actions-cache behaviour is unchanged**, because nothing else moved.
   On a podman node remove the whole `cacheGate` key, since it exists only for this.
2. Wait until that node's running guests end: they still name the gate.
3. Then, if wanted, on Omarchy remove the drop-in, `systemctl --user daemon-reload`, restart the gate, and
   `systemctl --user disable --now tart-runner-fleet-npm-cache-prune.timer`. The route then answers 404, and the prune has
   nothing left to hold. The data directory can stay.

## Recovery

1. Stop admission; do not delete uncertain VMs.
2. Preserve `fleet.db`, `fleet.db-wal`, and `fleet.db-shm` together.
3. Run `PRAGMA quick_check` through a normal `fleet` startup.
4. Reconcile Tart inventory, GitHub runners/jobs, ownership, and outbox leases.
5. Resume observe, then shadow. Never jump directly to authority.


### Automatic recovery of a parked stopped cleanup (ADR0061)

An authority controller automatically resumes a parked stop/delete cleanup on
its ordinary tick when backend power and fresh runner/job confirmation prove
inactivity. It queues a new durable cleanup attempt; it does not directly retire
or delete the VM. Failed deletion remains retryable under the normal worker.
Unknown/busy evidence or another progressing operation preserves the resource.
Other dead-letter classes still require diagnosis and explicit operator action.
No extra monitor, restart or cleanup script is needed. Public failure codes stay
`stop`/`delete`; `automatic cleanup resumed` identifies the old operation and
instance without logging its payload. Legacy stop rows restart conservatively
rather than counting old GitHub/guard failures as stop attempts.

### Automatic recovery of a dead stop with a running guest (ADR 0081)

A drain that spent its stop budget during a host-wide fault (for example inode
or disk exhaustion) dies with the plain `stop` code and its VM still running.
It is not parked, so `fleet operations discharge` refuses it (`vm_running`).
Once the host's own guardrails pass again on a fresh observation, GitHub freshly
confirms the runner and its jobs inactive, and the backend still reads the VM
running, the authority tick queues one new durable attempt. The worker, not the
tick, then stops and deletes the VM. The log line is the same `automatic
cleanup resumed`, with `power=running`.

Automatic recovery of one cleanup (stopped or running) happens at most three
times: immediately, then 10 and 20 minutes after each successor dies. A dead
letter that is still there after that has failed four times; diagnose it and
recover it by hand. Do not `podman stop` or `tart stop` a guest whose dead
letter the controller may still resume while the host is under pressure; fix
the pressure first and let the tick resume it.

### A queue observation fails on a sibling's explicit selector

`queue_reconcile_failed` means REST data was obtained but could not safely be
applied. It is different from a failed network refresh. If a queued job selects
another node's exact scale-set name, compare that selector with fresh scope-
qualified audit metadata before diagnosing the local runner as absent. Under
ADR 0064, fresh proof of a foreign selector excludes only that job from local
inventory. Missing or expired proof remains unavailable; unknown labels remain
errors. Do not add a sibling's selector to this node or remove an intentional
workflow selector to make readiness green. This classification neither moves
existing assignments nor grants authority over a foreign scale set.

A queued job that a standalone runner of the same repository serves (one that
is not a fleet scale-set runner, such as `macmini-webkit` on
`[self-hosted, macOS, webkit]`) is excluded the same way under ADR 0095, while
that runner is online and advertises every label of the job. The node reads the
repository's runner list only for such a job. If the GitHub App cannot read it
(no Administration read on the repository), the job stays uncertain; check
`gh api repos/OWNER/REPO/actions/runners` to confirm a runner serves it before
granting that permission. Do not register a fleet set with the job's labels to
make readiness green.

### A provisioning VM is missing from inventory

A successful backend enumeration that cannot find a Cloning, Booting or Reachable
VM reports that instance as absent, retaining its state-entry age and resource
charge. The existing provisioning deadline then requests its guarded recovery
([ADR 0067](adr/0067-a-provisioning-instance-may-not-retry-forever.md), issues #159/#380). A failed enumeration remains unavailable; missing
registered or running VMs still block inventory. Never delete state rows or
fabricate a replacement VM. An older incumbent that cannot expose the row to
recovery also cannot pass the updater's healthy-generation gate; preserve the
failure evidence and use a separately validated operational recovery path.

### Completed-run demand after a node outage (#405)

A returning node may retain uncorroborated queued demand or started demand whose
completion message was lost. After REST queue reconciliation, demand at least
15 minutes old is eligible for a bounded terminal-run check (at most ten distinct
run identities per REST poll, rotating across polls). Positive `completed`
evidence retires the demand without waiting for the 48-hour overdue bound.
Known attempts are checked individually; an unknown attempt requires the latest
run to be completed. A run already in the fresh active REST snapshot costs no
completion GET when the recorded attempt is unknown or matches. Missing/deleted,
malformed, or unknown evidence leaves only that run's demand unchanged; other
confirmed completions still retire. Completion errors are reported separately
without failing successful queue reconciliation or its critical observation.
Authentication, rate-limit, and transport failures stop further completion reads;
rate limits defer the next poll through the existing bounded pacing.

Started/assigned demand remains active while a nonterminal local instance names
its runner or scheduling identity. This path never deletes or drains instances,
changes authority mode, or bypasses update quiescence. Inspect the versioned
status/queues/instances interface; do not delete demand rows manually.

## Actions artifacts: one Ubuntu owner (ADR 0097, default off)

The artifact feature does nothing without explicit owner or forwarding flags.
The shipped units remain unchanged. Do not enable it as part of a code rollout.
The single owner is **ubuntu-vitalii**. Omarchy forwards artifact RPCs and blob
PUT/GET to it; Mini/MacBook Linux guests using Omarchy follow the same route.
A roaming MacBook's guests reach the owner through the MacBook's own forwarding
gate once `cacheGate.roamingUrl` is configured (see "Roaming Tart guests" below);
until then they use GitHub. Cache/npm still use their current local stores.
macOS Tart and explicit `github-token` REST downloads keep using GitHub and
cannot consume gate-only artifacts. Validate complete handoff reachability first.

For this repository, main releases publish in `ci.yml` after `Required CI`,
using the same run's verified candidate without a REST token. The old
`main-release.yml` cross-run workflow is removed (ADR 0097 amendment). Drain
existing main CI/Main Release runs before merging, so removing the old workflow
does not strand their candidates. Merge **before** gate enablement.
After routing both handoff legs to the gate, verify a new main CI run publishes
both node archives before declaring rollout complete. Default-off uploads
still face the existing GitHub quota. Producer and publisher must reach the
same artifact owner: before enabling routing, confirm every `linux-go-4x8`
provider reaches the gate (an off-LAN MacBook, #446, without `roamingUrl` uploads to GitHub and its
build cannot be published). Recover a failed publish with a complete CI re-run,
not a failed-jobs-only re-run, until attempt sharing is proven; drain runs before
changing routes or rolling back. If expiry/LRU removes a candidate, rerun the
complete CI workflow; never substitute an unverified rebuild in publish.
The tag release and cache canary also use same-run runtime downloads.

Supported CreateArtifact client protocols: version 4, and version 7 with
`"mime_type": "application/zip"` (a JSON string). Version 7 raw uploads,
including `archive: false` non-ZIP files, are unsupported and return an explicit
400 invalid_argument. Both supported versions use the same storage and ZIP
download path. Repository workflows pin upload-artifact v6.0.0 (`b7c566a7`,
protocol 4) to bootstrap deployment; download-artifact v8.0.1 remains compatible.

Owner flags, added to its existing gate command after operational approval:

- `--artifacts-dir /absolute/private/path`: proposed
  `~/.local/share/tart-runner-fleet-artifacts`; holds `artifacts.db` and SQLite's
  transient journal, outside fleet.db. Requires a private directory.
- `--artifacts-listen 127.0.0.1:3021`: owner artifact-only listener. All
  non-artifact routes return 404; the SSH forward must target this port.
- `--artifacts-repositories 123,456`: allowed **numeric** repository IDs.
- `--artifacts-origin http://host.containers.internal:3017`: signed blob URLs
  reach each guest's own gate, which forwards them to the same owner. The Tart
  image's existing hosts mapping must still resolve to Omarchy. Never use the
  SSH tunnel's loopback origin here.
- `--artifacts-max-bytes 21474836480`: 20 GiB of blocks, including staging.
  Database allocation is capped at this plus 1% and 8 MiB; free pages are reused.
- `--write-budget-path /existing/shared/filesystem/path`: filesystem holding
  **all** local Actions cache, npm cache (if enabled), and artifacts. Gate
  verifies owner/npm device identity; verify the sidecar mount separately.
- `--write-min-free-bytes 64424509440`: 60 GiB reserve, never below the node's
  `minFreeDiskGb`. The gate also preserves 5% free inodes when applicable. A write
  the reserve refuses answers 503, which the toolkit retries, with its cause in the
  message: `artifact store: disk below write floor (59.9 GB free < 64.4 GB)`, or
  `write would cross the disk's write floor`, `disk below its 5% free-inode floor`,
  `free disk space unreadable`. Guests see it in `upload-artifact`'s error. A cache
  save logs it on each `Attempt N of 5 failed` line, but its final error still reads
  `Unable to reserve cache with key …`, so look at the attempt lines. Before issue
  #559 it read `artifact service: Service Unavailable`, which looks like GitHub.
  Recovery depends on the cause, and the floor is never lowered: for the two
  free-space refusals, free space on the write-budget filesystem; for the inode
  floor, remove small files to reclaim inodes; for an unreadable disk, find the
  filesystem error (mount, permissions, I/O) behind the failed probe. A forwarding gate whose SSH forward to the owner refuses
  the connection answers `artifact store: owner unreachable through this node's
  forward`: check the SSH forward this node supervises
  (`ssh -N -L 127.0.0.1:3020:127.0.0.1:3021 ubuntu-vitalii`, see Forwarding gate below). An owner that is
  down behind a live forward still answers the generic 503, because a closed stream
  cannot be told apart from a guest that went away.
- `--cache-write-peak-bytes 64424509440`: required cache commit-copy peak (no default),
  at least the sidecar's `CACHE_MAX_SIZE_BYTES`. Match any later cap increase.

The write-budget path and all guarded stores must share one filesystem free-space
pool. Admission accepts a matching device ID, or on Linux two btrfs paths with
the same read-only btrfs filesystem UUID (subvolumes get distinct device IDs).
`statfs` IDs are never compared. Separate filesystems and failed observations
remain refused. An artifact configuration/storage failure still stops startup;
there is no unbudgeted fallback for cache or npm writes.

Artifact block and block-list PUT bodies have a fixed 5-minute read deadline,
including clients that trickle bytes. The toolkit keeps 16 x 8 MiB blocks in
flight, so this needs only about 450 KB/s in total across the forwarding tunnel. Blocks remain capped at 16 MiB and timed-out
requests release their buffer slots. Cache/npm streams retain progress deadlines;
artifact downloads retain a write deadline per block, bounding slow readers
without imposing a total deadline on a large artifact.

Forwarding gate: configure `--artifacts-upstream http://127.0.0.1:3020` plus
its own write-budget-path/reserve/cache-peak for its local cache/npm writers.
It keeps no artifact state and makes no artifact auth decisions. The target
must be a literal loopback address with a port; plaintext public/LAN targets,
credentials, URL paths, redirects and forwarding back to the listening port
are refused. Neither owner nor forwarder falls back to GitHub on a failure.

**Transport still needs provisioning.** Existing docs reserve cloudflared for
admin/health, and there is no artifact data tunnel deployed by this change.
The smallest path is an independently supervised SSH local forward from
Omarchy `127.0.0.1:3020` to Ubuntu artifact-only `127.0.0.1:3021` over the fleet's existing
cloudflared-backed SSH host access. Pin/verify host keys, require
ExitOnForwardFailure and server-alive limits, and bind only loopback. This is
an artifact-only data exception; npm and Actions cache stay local. The gate
never invokes SSH, creates credentials or installs a service. Do not enable
forwarding until this encrypted authenticated transport and its outage
behavior are verified. The SSH forward must not use a pooled CI runner slot.

Proposed command on Omarchy (for a separate approved operational task; not
run by this change), using its already-configured SSH/cloudflared host alias:

```sh
ssh -N -o BatchMode=yes -o StrictHostKeyChecking=yes \
  -o ExitOnForwardFailure=yes -o ServerAliveInterval=30 \
  -o ServerAliveCountMax=3 \
  -L 127.0.0.1:3020:127.0.0.1:3021 ubuntu-vitalii
```

Supervise this independently of CI jobs, verify the target host key first,
and test disconnect/reconnect before configuring the forwarding gate.

Retention is min(requested absolute expiry, 72 hours); missing/0 retention
uses 72 hours. Abandoned staging expires after one hour without block activity.
A minute sweep removes expired records when its write budget permits. LRU
reclaims finalized objects at the byte cap; active downloads are leased.
Reads never extend retention. SQLite files can remain allocated after rows
are deleted; page reuse avoids a repeated VACUUM/copy cost. Bounded block/copy peaks
are included in reservations; delete and prune can reclaim below the write
floor. Cache bodies stream with a progress deadline, including 128 MiB
single-shot PUTs; only commits reserve the explicitly configured cache cap. This protects cooperating gate writes, not
unrelated host writers; retain host admission guardrails and capacity headroom.
Unknown disk space blocks writes. Reads continue. A write/expiry error is
explicit; do not delete VMs or modify fleet.db to repair artifact storage.

Metrics stay on the gate's existing loopback listener:
`fleet_cache_gate_bytes_total{upstream="artifacts",direction="from_guest"|"to_guest"}`,
`fleet_artifacts_used_bytes`, `fleet_artifacts_staged_bytes`,
`fleet_artifacts_objects`, `fleet_artifacts_ttl_evictions_total`,
`fleet_artifacts_lru_evictions_total`, `fleet_artifacts_auth_refusals_total`,
`fleet_cache_gate_write_reserved_bytes`, `fleet_cache_gate_write_refusals_total`,
`fleet_cache_gate_write_free_bytes`, `fleet_cache_gate_write_floor_bytes`.
The last two show the write-budget filesystem nearing its floor before any write
is refused (issue #559); free is read at scrape time and is absent, never zero,
when the disk cannot be read. A write is admitted only while free space, less
`write_reserved_bytes` and the write itself (up to `--cache-write-peak-bytes` for a
cache commit), stays above the floor. Check the owner before a long E2E window;
the command fails if the free figure is missing:

```sh
ssh ubuntu-vitalii "curl -fsS http://127.0.0.1:3019/metrics" | awk '/^fleet_cache_gate_write_(free|floor|reserved)_bytes /{print; if ($1 ~ /free/) ok=1} END{if (!ok) {print "free bytes missing: disk unreadable"; exit 1}}'
```

The forwarding gate exposes transfer bytes; owner storage metrics live only
on Ubuntu. The `fleet_artifacts_*` gauges refresh at startup and on the minute
sweep, not on each request; the two write gauges are read at scrape time.
A failed query preserves its last valid observation. JWTs and
signed URL queries are never logged or put in labels.

**All failure reports stay local; no viewer or GitHub exception.** Artifacts
are absent from GitHub UI/REST and `gh run download`; upload-artifact's
hardcoded `artifact-url` output is unusable for local IDs. Standard same-run
v4 transfers still work through the gate. This includes Playwright reports.

Rollback must complete/drain affected runs before disabling owner/forwarding
or restoring the previous executor.image/Tart baseVm and gate configuration.
Preserve owner database/read routes through remaining consumers. Read URLs last 15 minutes; upload URLs last six hours to accommodate large
site-A transfers, both capped by retention. A process
restart invalidates signed URLs; create/list/sign retries obtain fresh URLs.
New GitHub uploads can encounter the original quota. Before promotion, prove
a knee-doctor PR build -> all seven lanes with matching bytes, zero GitHub
artifact creates/listings, transport reachability and an actual rollback.

Removing both artifact modes makes remaining artifact-related flags inert
with a warning. Global LRU has no per-run quota and can evict an active run's
finalized artifacts under pressure; size the cap for all concurrent runs.

The artifact owner admits at most 16 buffered upload bodies across its guest
and artifact-only listeners. Each slot covers a full 16 MiB block (256 MiB
payload total, excluding allocator/SQLite overhead); block-list bodies share
this limit. Excess PUTs return 503 immediately without consuming their bodies
so the SDK retries. Slots remain held through persistence and are released
on all failures as well as success. Slow trickling clients therefore occupy
bounded memory even before the disk write budget is reserved.

Downloads have their own 16-slot owner-wide limit, shared by both listeners
and independent of upload admission. Excess GETs wait without loading block
bytes or holding the store mutex; request cancellation abandons the wait.
After admission the gate rechecks the artifact and capability expiry, then
streams outside the mutex. Completion, error and panic release the slot.
Active GET payload buffers total at most 256 MiB (excluding allocator/SQLite
overhead). A busy owner does not reject queued downloads with 503, preserving
parallel E2E handoffs whose download client may not retry a busy response.

### Roaming Tart guests (ADR 0097 amendment, #446)

Evidence: knee-doctor job 137580595802 (run 45141478595, E2E Build) ran on the
MacBook's `trf-linux-4x8-b72723b2c49059cb` while the MacBook was off the home
LAN. Its pinned LAN gate failed the identity proof (`cache gate did not prove
its identity`, 09:48 CET), so the launch rewrote the guest's `.env` to GitHub
and `upload-artifact` hit GitHub's artifact quota. Omarchy's forwarder never saw
the call.

A Tart node may name its own forwarding gate as `cacheGate.roamingUrl`: the
address its guests reach the host on, `http://192.168.64.1:3017` for Tart's
default NAT. Validation accepts only plain HTTP at a private IP literal on port
3017, the port of the owner's signed `--artifacts-origin`, never the LAN gate's
address, never beside a LAN gate that is not plain HTTP at an address, and never
on a podman node. When the LAN gate fails its proof, the launch checks from
inside the guest that the guest's default route goes via that address, so it is
the guest's own host, and that an unsigned read of `/.trf/artifacts/blobs/0`
there gets the owner's 403 across the SSH forward (3 s). A forward that is down
answers 503, and a gate with no artifact route sends the path to GitHub, which
answers 404; any code but 403, or a curl failure, keeps the guest on GitHub. On
403 it rewrites the image's `host.containers.internal` line in `/etc/hosts` to
that address with `sudo -n`, because the owner signs blob URLs for that name,
and then points `ACTIONS_RESULTS_URL` at the roaming gate. If any check fails or
the hosts line cannot be moved, the guest uses GitHub exactly as before. A
proven LAN gate returns a guest that an earlier attempt sent to the roaming gate
to the LAN gate's address in both files, and stops the runner if it cannot, as
the npm clear does. `fleet doctor` names the roaming gate in its `cache gate
unreachable` reason.

The roaming gate is an ordinary forwarding `fleet cache-gate` on the MacBook,
plus the same SSH local forward Omarchy uses, both supervised by launchd and
both an operational task needing owner approval (not run by this change):

```sh
ssh -N -o BatchMode=yes -o StrictHostKeyChecking=yes \
  -o ExitOnForwardFailure=yes -o ServerAliveInterval=30 \
  -o ServerAliveCountMax=3 \
  -L 127.0.0.1:3020:127.0.0.1:3021 ubuntu-vitalii

fleet cache-gate --listen 0.0.0.0:3017 \
  --upstream https://results-receiver.actions.githubusercontent.com \
  --identity-key <state>/cache-gate-identity.key \
  --artifacts-upstream http://127.0.0.1:3020 \
  --write-budget-path <data volume> --write-min-free-bytes <minFreeDiskGb in bytes> \
  --cache-write-peak-bytes 1
```

Cache calls go to GitHub, as they did for a roaming guest, but through the gate,
so a pull request's cache save is refused there as on the LAN (ADR 0078); reads
are unchanged. The gate's cache proxy sends the upstream's own Host, which
GitHub requires and the loopback cache server ignores. Artifacts follow ADR
0097 exactly: no GitHub fallback once a guest is routed, the owner's allowlist
and JWT checks, and an explicit failure when the SSH forward is down.

The listener must reach Tart guests on the `bridge100` NAT interface, which
exists only while a VM runs, hence `0.0.0.0`. The gate is not the network
boundary; a pf anchor is, and it is required before `roamingUrl` is set. It
passes TCP 3017 in on `bridge100` from Tart's `192.168.64.0/24` and on `lo0`
for the host's own checks, and drops it from every other source, whatever
network the MacBook joins. So that the listener never runs without it, the
gate runs from one root LaunchDaemon whose every start loads the anchor,
enables pf, checks both, and only then drops to the fleet user and binds; a
failed check exits, and launchd retries:

```sh
#!/bin/sh
set -eu
anchor=com.apple/trf-roaming-gate
printf '%s\n' \
  'pass in quick on lo0 proto tcp from any to any port 3017' \
  'pass in quick on bridge100 proto tcp from 192.168.64.0/24 to any port 3017' \
  'block drop in quick proto tcp from any to any port 3017' |
  /sbin/pfctl -a "$anchor" -f -
/sbin/pfctl -E >/dev/null 2>&1 || true
/sbin/pfctl -s info 2>/dev/null | grep -q '^Status: Enabled'
/sbin/pfctl -a "$anchor" -sr 2>/dev/null | grep -q 'block drop in quick proto tcp from any to any port = 3017'
/sbin/pfctl -sr 2>/dev/null | grep -Fq 'anchor "com.apple/*" all'
exec /usr/bin/sudo -n -u <fleet user> -- fleet cache-gate --listen 0.0.0.0:3017 ...
```

Verify it, with the forward and the gate running, before configuring
`roamingUrl`, and after every reboot:

```sh
sudo pfctl -s info | grep '^Status: Enabled'
sudo pfctl -a com.apple/trf-roaming-gate -sr   # exactly the three rules above
# From a guest: the owner's refusal across the forward, 403.
curl -s -o /dev/null -w '%{http_code}\n' http://192.168.64.1:3017/.trf/artifacts/blobs/0
# From another machine on the MacBook's current network: must fail (timeout).
curl --max-time 5 http://<MacBook's address on that network>:3017/.trf/artifacts/blobs/0
```

If the guest check times out, pf may see the guest's traffic on the bridge's
member interface (`vmenetN`) rather than `bridge100`: compare the anchor's rule
counters in `sudo pfctl -a com.apple/trf-roaming-gate -vvsr` with the members
listed by `ifconfig bridge100`.

Rollout order, each step before the next:

1. Install the `fleet` binary that knows `roamingUrl` on the MacBook and
   restart its daemon. An older binary refuses a config with the unknown key.
2. In one Linux and one macOS guest of the node, as the runner user, check that
   `sudo -n cat /etc/hosts >/dev/null` succeeds and that `sudo -n -l` allows
   `sed` and `grep` too: with `roamingUrl` set, every proven launch reads the
   guest's `/etc/hosts` through `sudo -n` and may rewrite it with `sed`, and a
   refusal stops the runner.
3. Start the forward, and the gate through the pf-guarded LaunchDaemon above.
4. Run the guest 403 check and the off-host check above.
5. Only then add `roamingUrl` and restart the daemon. Rollback: drain runs
first, as for any artifact route change, then remove `roamingUrl` and restart
the daemon, and only then roll the binary back; guests return to GitHub on the
next launch.

### Old REST jobs assigned to no matching scale set (#520)

`fleet doctor` adds an **unassigned job candidate** to **ingest delivery** detail
while keeping the row passing. The REST job must exceed the queue SLO (normally
ten minutes), all matching local and sibling sets in the scope must have fresh
completed-audit readings with `assigned=0`, and no local demand may name the job.
A zero counts once it has stood for more than five minutes: that long GitHub leaves a
job with a runner that died, and the set reads zero meanwhile (ADR 0115).
The audit uses the same freshness budget as foreign selectors (twice the larger
of audit and REST poll intervals); idle broker message counters are not used.
Missing or stale audit evidence cannot establish a candidate.

Rule out both benign causes first: a **concurrency group hold** and a **sibling
backlog**. GitHub REST cannot identify `concurrency: queue: max` holds; healthy
simulator/emulator farm jobs may remain queued and unassigned for a long time.
Any matching audited sibling with assigned work suppresses the candidate, but
its counters and REST are not an atomic fleet-wide verdict.

Only after confirming the run is not held by a concurrency group and checking
sibling backlog, consider `gh run cancel <run> -R <owner/repo>`, wait for
cancellation, then `gh run rerun <run> --failed -R <owner/repo>`. With recovery
off, the fleet does not perform these actions automatically; opt-in recovery is
described below (ADR 0099). Diagnostic read errors clear candidates
for that pass and log a separate warning; they do not fail committed ingestion.

Session retention alone is not proven to prevent this: a gated idle set advertises
zero capacity even with a session. [ADR 0098](adr/0098-unassigned-rest-jobs-are-an-ingest-finding.md)
records why prevention remains deferred and what evidence is still needed.

### Automatic orphaned-run recovery (#520, ADR 0099)

The default is off and publishes no inactive recovery finding. Configured
observe/act recovery that cannot execute in this daemon reports that it is
inactive. On the authority node, configure `github.orphanRequeue`:

```json
{
  "mode": "observe",
  "thresholdMinutes": 15,
  "cooldownMinutes": 30,
  "runsPerHour": 3,
  "exclusions": [
    {"repository": "budgie-at/budgie", "workflow": "Pull Request"},
    {"repository": "budgie-at/budgie", "workflow": "Media smoke"},
    {"repository": "budgie-at/budgie", "workflow": "Store screenshots"}
  ]
}
```

Exclusions use case-insensitive whole-string globs: * matches any sequence,
? matches one character, and / is an ordinary character. Character classes and
escapes are rejected. Omitted fields match everything; supplied fields must all match, and a job pattern matching any job excludes the whole run.
Workflow matches the workflow run's display name, not its YAML filename. Match the display name returned by the workflow/run API, never the
concurrency group (which is not a workflow name). These Budgie names were
verified with gh api repos/budgie-at/budgie/actions/workflows. Exclusions default empty. Budgie's farm
workflows can legitimately wait in `concurrency: queue: max`; REST cannot identify
that hold. Add exclusions before considering act mode.

Use `fleet doctor --output json` to inspect the ingest detail: mode, intended
actions, recent outcomes and permission remedy. Recovery requires canonical REST
inventory, configured scopes and the existing fresh scale-set audit. The node at rank k among matching scale-set IDs becomes eligible at threshold +
k × cooldown, so an offline/off lowest owner cannot veto recovery forever.
Threshold is never smaller than the queue SLO and must cover the audit interval.
Recovery requires assigned=0 audits within twice the REST interval or after the
job crossed the threshold, and a zero that has stood for more than five minutes since the job came. Every queued/waiting job must also exceed the threshold.
Observe and act share durable claims and per-run cooldown. Held and excluded outcomes do not consume the rolling budget. Observe assessments also consume this budget. A run can
have at most two successful or uncertain mutations in the local lifetime ledger;
reserved and cancelled_not_rerun consume this budget. Doctor reports gave_up
for recovered runs at the cap. Independently, GitHub run_attempt >= 3 vetoes
new mutations on every node, including resumes.

In GitHub **Settings → Developer settings → GitHub Apps → the fleet App →
Permissions & events → Repository permissions**, change **Actions** from Read-only
to **Read and write**, save, then approve the updated permissions on **every
installation used by the affected scopes** (organization or personal Settings →
GitHub Apps → Installed GitHub Apps → Configure). Keep existing runner/admin
permissions. No PAT is needed: each scope already resolves an installation ID;
the daemon signs an App JWT with its existing secret and exchanges it for a
short-lived installation token held only in memory. Tokens inherit installation
grants; the recovery adapter checks the token response's granted Actions write
permission before mutation. Cached tokens refresh before expiry.

After reviewing observe evidence, exclusions, rollback and the documented
read/cancel race, the owner may explicitly switch `mode` to `act`. This code
change does not switch any node. Shadow/canary/daemon-observe never act. Rollback
is `mode: off`; this stops future attempts and does not undo an already cancelled
run. A missing grant or permission-only REST 403 produces a doctor remedy and pauses that scope
for an hour, durably; after granting, allow that pause and token refresh to expire.

Cancellation affects an entire run. A fresh running job vetoes it, but a job can
start between the final REST check and cancel because GitHub has no atomic
conditional cancellation. Cancellation completion polling is bounded to one
minute; an interrupted/failed attempt is recorded, not retried every poll. Inspect
recent history and the run before manual intervention. No production cutover is
proven by local tests.

Recovery continuation (#520): after GitHub accepts cancellation, polling and
rerun use a cancellation-independent context bounded to one minute. Every
unresolved cancellation, including an uncertain cancel response, records
cancelled_not_rerun; only cancelled_not_rerun resumes automatically after
cooldown, independently of inventory and across restart. Permission-denied
resumes retain the unfinished reservation while pausing the scope for one hour,
then remain resumable even if exclusions have since changed. Every resume commits
a fresh hourly charge first; prior charges remain durable, while the unfinished
lifetime reservation transfers to the new row. Stale reserved rows require the
doctor remedy because the daemon cannot prove it sent cancel.
The original run attempt is durable (SQLite migration 16). An observed newer
attempt retains the rerun budget charge without mutation. A still-active original
attempt or deleted run (NotFound) terminates as noop. Only the original
completed/cancelled attempt below run_attempt 3 can be rerun.
Doctor includes gh run rerun <id> --failed -R <repo> for unresolved cancellation
and stale reservations. Retry-After responses defer the REST refresh instead of
being classified as missing permission. The final run read, all final job pages
and cancel POST share one 15-second deadline; any observed transition vetoes
cancel. This bounds the client request window regardless of page count, without
a server-side atomicity or acceptance-time guarantee. An unobserved job start in
this window can still be interrupted.
