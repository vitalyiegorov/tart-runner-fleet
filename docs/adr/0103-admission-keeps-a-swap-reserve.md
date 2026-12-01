# ADR 0103: Admission keeps a swap reserve, and job steps lose their OOM penalty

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
4. **Job steps run at `oom_score_adj` 200.** Every container is created with
   `PIPELINE_JOB_OOMSCOREADJ=200`, so steps keep the value they inherit instead
   of a +300 penalty, and are ranked by size like every other user service.

## Why 200 and not lower, or a cgroup protection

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

A refused write (a host where the inherited value is below 200 but its floor
is not) is logged by the runner and leaves the step at its inherited value.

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

## Rollback

Set the top-level `minFreeSwapMb` to `0` in `fleet.json`. The OOM adjustment needs a
code revert.
