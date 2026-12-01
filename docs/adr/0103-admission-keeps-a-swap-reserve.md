# ADR 0103: Admission keeps a swap reserve, and job steps lose the runner's OOM penalty

## Status

Accepted, 2026-12-01. Issue [#546](https://github.com/vitalyiegorov/tart-runner-fleet/issues/546).
Extends [ADR 0102](0102-swap-pressure-is-corroborated-by-memory-stall.md): adds
one admission floor and reuses its stall corroboration. It does not change any
existing floor. The guard makes admission stricter, so deploying it needs the
owner's explicit OK.

## Context

On 2026-11-30 ubuntu-vitalii ran out of memory as a whole host. The kernel's
global OOM killer (`CONSTRAINT_NONE`, every time) killed `pnpm`, `next build`
and `next start` inside seven admitted CI containers. No container was near its
own limit. The load came from outside the fleet: two `mysqld`, several `vite`
and Nest dev servers. At 18:20Z swap was 8191 of 8191 MiB, and PSI read
`full avg10=39.76`. The kernel logged `Free swap = 188kB` at the kills.

Two facts made the fleet's guests the victims:

1. **The swap gate cannot see exhausted swap.** ADR 0089 refuses only while the
   host pages out at or above `swapOutPagesPerSecond`. A host whose swap is full
   has nowhere to page out to, so `pswpout` stands still and the rate reads
   zero exactly when the last cushion is gone. The gate opened.
2. **Job steps run at `oom_score_adj` 500.** The GitHub runner writes 500 into
   every step it starts unless `PIPELINE_JOB_OOMSCOREADJ` says otherwise, to
   protect itself. The fleet's unit, conmon and the container run at 200, the
   systemd default for a user service; `mysqld` runs at 0. A 230 MB node
   process in a CI container scored above a 7 GB `mysqld`.

`MemAvailable` minus the new guest's memory was already a floor:
`minAvailableMemoryMb`, through `Host.Available` in the scheduler envelope.

## Decision

1. **`minFreeSwapMb` (default 1024) is a swap reserve.** Admission is refused
   with `swap reserve` when free swap (`SwapTotal - SwapUsed`) is below the
   floor **and** the memory stall corroborates it: PSI `some avg10` at or above
   `memoryStallPercent`, or not reported. The check runs after `swap pressure`.
   The default matches `minAvailableMemoryMb`: the same gibibyte of cushion,
   kept in swap. A stated 0 turns the reserve off.
2. **The reserve is corroborated by the stall, like the ceiling.** Issue #480's
   cold residue also filled swap to the last page, on a host with 38 GB
   available and no task waiting on memory, and Linux never drains it. A plain
   free-swap floor would close that host for good. With the stall, the
   residue replay stays open and the 2026-11-30 replay closes.
3. **A host with no fixed swap total, or less swap than the floor, has no
   reserve.** macOS grows swap on demand and reports no fixed total; a host
   with 512 MiB of swap would otherwise be closed whenever it held a page.
4. **Job steps run at the daemon's own `oom_score_adj`.** Every container is
   created with `PIPELINE_JOB_OOMSCOREADJ` set to the daemon's
   `/proc/self/oom_score_adj`, read once: the value conmon and the container
   already inherit (200 for the fleet's systemd user unit). The runner's write
   then only cancels its +300 penalty, and never raises steps above the
   services the daemon runs beside, as a fixed 200 would on a node whose unit
   runs at 100. If the daemon cannot read its value, it states 200, never
   omitting the variable, which would leave steps at the runner's 500.

   This is parity, not protection. The kernel scores a process by its size
   plus `oom_score_adj` thousandths of RAM plus swap, so on ubuntu-vitalii
   (about 69 GB of both) the +200 alone counts as about 13.8 GB: a 230 MB step
   at 200 still outranks a 7.8 GB `mysqld` at 0. What it buys is that steps
   are ranked by size against user services at the same value, instead of
   ahead of all of them. The swap reserve keeps new guests off a host that has
   reached that state, and protecting running guests from root-owned load
   needs root-level memory protection (issue
   [#548](https://github.com/vitalyiegorov/tart-runner-fleet/issues/548),
   [ADR 0104](0104-linux-guests-rank-below-root-services-for-the-oom-killer.md)).

## Why the inherited value and not lower, or a cgroup protection

- A process can lower its `oom_score_adj` only down to the value a privileged
  process last set (`oom_score_adj_min`). For a rootless fleet that is 100, from
  `user@.service`; writing 99 is refused with `EACCES` (checked on omarchy).
  `podman --oom-score-adj` below that fails the same way.
- 100 would rank steps below the runner process (200) in the container's own
  cgroup OOM, which inverts what the runner's default protects.
- `memory.low`/`memory.min` on the fleet's cgroup only protect if every
  ancestor up to the root also grants them. `user-1000.slice` is not delegated
  to the user, so setting them needs root.
- Draining on high PSI `full` would kill the guests itself, on a signal that
  arrives once the host is already thrashing. The reserve refuses new guests
  earlier, and the adjustment stops ranking running ones first.

Writing the inherited value is always permitted, so the runner's write does
not fail. A write that is refused anyway is logged by the runner and leaves the
step at its inherited value.

## Consequences

- `fleet status` shows `swap reserve` as the refusal reason, and
  `fleet config policy` gains `hostPressureFloors.minFreeSwapMb`, which changes
  the policy digest.
- Health accepts `swap reserve` as a published refusal reason and measures it
  like every other floor: `swap 0 MiB free, floor 1024`. The host's swap total
  is published as `hostPressure.swapTotalMiB` and
  `fleet_host_swap_total_mib`, so the free swap the guard decided on is
  reproducible from the status document and the metrics.
- A running guest is still exposed to growth from non-fleet load. The reserve
  only stops the fleet adding to a host that has no cushion left.
- Linux never drains swap on its own. A host whose swap is already full keeps
  it full after the pressure passes, so the reserve closes the gate again
  every time the stall crosses `memoryStallPercent`, and reopens when it falls.
  To give such a host its cushion back, run `swapoff -a && swapon -a` (as root,
  only with enough available memory to hold what swap holds), or reboot it.

## Rollback

To disable only the reserve, set the top-level `minFreeSwapMb` to `0` in
`fleet.json`. That does not make the file readable by an older binary: releases
that predate this change decode `fleet.json` strictly and reject the key even
at `0`. To return to such a binary, remove the `minFreeSwapMb` key first, then
deploy it. The OOM adjustment has no setting: undoing it means reverting the
`PIPELINE_JOB_OOMSCOREADJ` code.
