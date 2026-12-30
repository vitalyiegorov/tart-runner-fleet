# ADR 0030: A reserved head holds one repository slot, not its repository

## Status

> Unchanged by [ADR 0045](0045-a-reservation-withholds-order-not-a-vector.md),
> and now the only capacity a reservation holds: the head's vector is lent on
> every axis, and its repository slot is lent on none.

Accepted. Amends the repository condition of
[ADR 0029](0029-remainder-admission-behind-a-reservation.md); everything else in
that decision — the vector condition, the infeasible-head rule it inherits from
[ADR 0017](0017-infeasible-reservation-residual-backfill.md), and the passes it
binds — remains accepted unchanged. The aged-FIFO and scheduling-class rules of
[ADR 0004](0004-bounded-control-plane-priority.md), the repository caps of
[ADR 0012](0012-shared-cross-platform-capacity.md), and the
one-admission-per-tick rule of
[ADR 0027](0027-one-tick-admits-a-demand-once.md) are unchanged and still bind
every demand admitted here.

## Context

ADR 0029 made every pass that admits work while another pass holds a reservation
prove two things: that the admission cannot take the reserved head's **vector**,
and that it cannot take the reserved head's **repository cap slot**. The second
condition existed because `activeRepoCounts` counts every live instance
regardless of platform, so a macOS spawn in the head's repository can consume the
exact slot the head is waiting for — a blocker remainder arithmetic cannot see.

It was stated as a wholesale exclusion: *the pass never bids for the reserved
head's repository*. That is sound but far stronger than its own justification,
and the gap showed up in production nine hours after the decision shipped.

### The counterexample

Production Mac mini (Mac16,10: 10 cores, 24 GiB), 2026-08-03 ~06:50Z, running
v0.1.332 — the build that shipped ADR 0029.

- The reserved aged head was a Linux `xl` (6 CPU / 12288 MB) from
  `rnw-community/rnw-community`, infeasible beside a live `xl` from that same
  repository. ADR 0029's vector condition correctly released the residual: a
  head that does not fit is waiting on the live instance, not on backfill.
- Free residual: 4 cores, ~8 GiB.
- Three macOS `maestro` demands (4 CPU / 7168 MB), aged **4h39m**, from
  `rnw-community/rnw-community` — the head's own repository. That repository's
  cap is **4**, and exactly **one** instance was live.
- Result: they were not candidates at all. A **younger** `large` demand from a
  different repository took the residual instead.

Three of four cap slots stood free. The head needs one. Admitting a maestro
would have left two spare, and the cap answer `planLinux` computes for the head
on the tick its vector frees would have been identical either way. The refusal
protected nothing.

Worse, it did not merely refuse — it **inverted aged FIFO**, the property the
whole reservation mechanism exists to protect. Excluding the head's repository
removes its demands from the candidate list entirely, so a young demand from any
other repository wins a residual that the oldest work on the host was never
allowed to bid for. That is the starvation shape ADR 0017 and ADR 0029 were both
written to end, reintroduced by the guard itself.

The cost has the same units ADR 0029 stated: an idle vector the size of the
starved profile for the duration of the blocking job — here 4 cores and 7168 MB,
against demands that had already waited 4h39m.

## Decision

The repository condition becomes a **slot count, not a veto**.

A complementary pass may admit work from the reserved head's repository exactly
up to the repository's **slack**:

```
slack(headRepo) = RepoCaps[headRepo] - occupied(headRepo) - 1
```

where `occupied` is the same occupancy `planLinux`'s `feasible()` will read on
the tick the head's vector frees — live instances counted by `activeRepoCounts`
plus everything this plan already admits, charged by `appendPlannedSpawns`
exactly as the vector condition charges it — and the trailing `- 1` sets aside
the head's own future slot before anything else may bid.

Consequently:

- `slack <= 0` — the head is waiting for the last free slot, or for one that is
  already gone. Nothing from its repository may be admitted. This is ADR 0029's
  wholesale exclusion, and it remains exactly right in this case.
- `slack > 0` — admitting up to `slack` demands from that repository leaves the
  head's slot free by construction. The cap answer for the head is unchanged, so
  the admission cannot delay it and must not be refused.

Where slack is scarce it goes to the **highest-priority** demands of that
repository, in the same global order every other admission obeys: aged before
young, then the existing control-plane and round-robin lanes. Aged work from the
head's own repository therefore outranks young work from any other repository
for the residual, which is what aged FIFO always said.

The **vector condition is unchanged**, including its infeasible-head rule. Both
conditions still bind, and both still bind every pass ADR 0029 named:
`fillMacRemainder` and `planLinuxHandoff`'s bounded one-shot wave.

The reservation contract is preserved, as in ADR 0017 and ADR 0029, by
**ordering, not by idleness**: the reserved head is re-checked first on every
later tick, so it wins the first vector large enough for it.

### Amendment 2026-08-03: macOS admission enforces the cap it is charged for

The slack arithmetic above rests on an assumption this record stated but did not
enforce: that `RepoCaps` bounds every platform, because `activeRepoCounts`
charges every platform. It did not. `appendMacSpawns` — the single function every
macOS spawn in the planner is emitted by, across the head branch, the mixed
remainder, both handoff waves, and the exclusive path — bounded admission by the
resource envelope and by the profile's `MaxActive`, and read `Config.RepoCaps`
nowhere. A repository's cap bounded its Linux work and not its macOS work, so
`slack = cap - occupied - 1` set aside a slot that a later macOS spawn could take
anyway. Deterministic simulation found the resulting over-cap occupancy on 11 of
150 seeds (ADR 0031, finding 2).

`appendMacSpawns` now applies the same cap the Linux allocator applies, against
the same occupancy every other pass reads: `activeRepoCounts` over live
instances plus this plan's own spawns (`appendPlannedSpawns`). A capped
repository is SKIPPED rather than ending the pass — every candidate there shares
one profile vector, so an exhausted envelope ends admission but an exhausted cap
only ends that repository's turn, and the next repository's work takes the
vector. That is what `exactSelect` already does for Linux.

The reserved-slack arithmetic is unchanged and is now sound: a slot the head sets
aside cannot be taken by a platform that ignores the cap, because no such
platform remains.

### Amendment 2026-08-19: the slack is a budget, and it is charged where admissions happen

The arithmetic above is a COUNT — *admitting up to `slack` demands from that
repository leaves the head's slot free by construction* — and the implementation
turned it into an ASSIGNMENT. `reservedRemainderDemands` ranked the head's
repository by priority and handed the spare slots to the top `slack` demands
before anything asked whether those demands could be admitted at all. A candidate
that won a slot and could not use it spent it anyway, and every other demand of
that repository had already been dropped from the candidate list.

Deterministic simulation reached it on the tiered arm's seed 82, tick 298, the
first time `unreadable_power` was drawn (issue #255):

```
reserved head  b/repo-equivalent `xl`, its vector withheld -> four cores left
spare slot     1
took it        an `ops/fleet` builder, 6 CPU, oldest of that repository
could it fit?  no. Six cores into four.
dropped        the `ops/fleet` maestro that fits those four cores exactly
admitted       a maestro of ANOTHER repository, twenty minutes younger
```

That is the aged-FIFO inversion this record exists to end, committed by the guard
that ends it — the second time, and the fourth appearance of one seam's one bug:
**a candidate that cannot be admitted must end its own turn, never consume a
budget and never end a pass.** `remainderMacProfile` already carries the same
sentence about the profile target; the slack allocation did not.

**The head's repository slot is now a charge rather than a pre-selection.**
`chargeReservedHead` models it as occupancy, exactly as it already models the
head's vector, and `appendMacSpawns` reads that occupancy against the same cap it
already reads for every repository — SKIPPING a capped one rather than
pre-allocating it. The bound is unchanged and provably so: admissions from the
head's repository stop at `cap - occupied - 1` either way. What changed is that a
demand which will not be admitted no longer spends the budget, so the slot goes to
the highest-priority demand of that repository that can actually take it.

The two capacities a reservation holds are now stated separately, and the
asymmetry is the decision:

| capacity | withheld when | why |
| --- | --- | --- |
| the head's **vector** | only while the head can use it | a head that does not fit is waiting for live instances to release, not for this pass to stop (ADR 0017, ADR 0038) |
| the head's **repository slot** | always | it is what the head will need WHEN its vector frees, and an admission that takes it keeps it taken past that moment |

A head its own repository cap holds out therefore lends its vector and still
charges its slot, which is the same answer as before by arithmetic: the charge
takes the count past the cap, so nothing from that repository may be admitted.

`reservedRepoSlack` is deleted. The rule is now stated once, in the place the
decision is made.

### Amendment 2026-12-30: the Linux backfill holds the slot too

`safeBackfill`, which admits Linux work behind a Linux head, never counted the head's slot. A guest releases its
repository's slot when it deregisters, one step before it releases its vector. In between, the head was under its cap
and lacked only the vector, so the backfill gave its slot to a smaller job of the same repository. When that one ended,
the same happened again. In the simulation a repository with a cap of 1 and a steady stream of small jobs kept its own
large job waiting for 1 h 50 min, until the stream stopped (issue #625). The unit is unchanged: a second free slot of the
repository is still lent, and so is the room, to any other repository.

The price is the one of this record. A repository with one free slot starts no smaller Linux job on the node while its
head waits for room. They wait as long as the head does, and jobs of other repositories that use the lent room can extend
that (ADR 0017, ADR 0045). An equal node may run them meanwhile (ADR 0115). One exception stays for Linux work: the single
small job that ADR 0005 admits before a switch to macOS may still take the slot, once per switch.

### Amendment 2026-12-30: macOS jobs behind the head leave it the slot, those ahead of it do not

Four passes that start macOS work never counted the head's slot: behind a macOS head that does not fit, beside a handoff
to macOS, after the drain of that handoff, and with a macOS head that starts. A younger macOS job of the repository took
the last slot there. The two passes that did count it, beside a Linux head and in the wave before a switch to Linux, kept
it from **every** macOS job of the repository, also from one that goes before the head, and a younger job of another
repository started instead (issue #627).

The rule is now one function, `reservedSlot`, and `appendMacSpawns` asks it, which every macOS admission passes through: a
macOS job leaves the slot if the reserved head goes before it in the queue. `chargeReservedHead`, which modelled the slot
as an instance that does not exist, is deleted. Under macOS-exclusive admission nothing is kept: Linux waits there until
no macOS job is left, so a kept slot would stop both.

The macOS pass can run before the Linux pass judges the reservation of the tick before. It trusts that reservation. If
another Linux job has overtaken the reserved one, a macOS job behind it in its repository therefore leaves a slot that
nobody needs yet, until the next Linux pass has judged. Checking the order of the queue here was tried and rejected,
because in random plans it gave the slot away in other ticks.

A pass admits one macOS profile. Beside a Linux head and beside a handoff, `startableMacDemands` therefore takes the first
profile with a job that can start: its repository has a slot, it leaves the room of a waiting Linux head (ADR 0049), and
it fits. Otherwise a job that has to wait could end the pass for one that can start. Behind a macOS head only one other
profile is left, so that pass drops just the jobs without a slot: it may drain an idle macOS runner, and no drain frees a
slot.

The instance that did not exist also hid the reserved head from ADR 0049, which then protected the Linux job behind it.
The head itself is protected now, and that job no longer is.

Only a **reserved** head keeps the slot. When a macOS head starts in the very tick in which an older Linux job is first
found not to fit, a younger macOS job of its repository can still take the slot, because the macOS pass runs before the
Linux pass that reserves. The next Linux pass reserves: in the same tick on a node with mixed admission, unless a drain is
planned. The same can happen when another older Linux job of the repository starts in that tick and needs a slot of its
own. Keeping the slot for every aged Linux head would close it, and was tried and rejected: such a head can itself wait,
without a reservation, behind a macOS head that does not fit the host, and then a node with room would refuse work for as
long as that lasts.

## Consequences

The pass is strictly more permissive than ADR 0029 in exactly one direction —
same-repository work that provably cannot cost the head its slot — and identical
everywhere else. Every case ADR 0029's tests proved still holds: a feasible head
keeps its whole vector withheld, a head at its last cap slot keeps that slot, one
tick still admits a demand once, and the head still starts first when its vector
frees.

Aged FIFO is restored for the residual: the oldest eligible demand wins it,
whether or not it shares the head's repository.

The rule reads the cap and occupancy at plan time, so it inherits their
semantics: `activeRepoCounts` ignores idle and teardown instances, and an
unconfigured repository cap is 1 — under which `slack` is always `<= 0` and the
behavior is byte-for-byte ADR 0029's.

## Evidence

- `tests/replay/reserved_repo_slot_incident_test.go`: the incident over 12 ticks
  — a control arm at the last free slot admitting nothing on any tick, then the
  live cap admitting the aged same-repository maestro on the first tick, the
  reservation surviving every later tick with no drain planned, and the reserved
  head taking the released vector FIRST ahead of the maestros still queued.
- `internal/scheduler/scheduler_reserved_remainder_test.go`:
  `TestMacRemainderAdmitsSameRepositoryWorkTheHeadCanSpare` (one topology, two
  caps: slack lends, the last slot does not),
  `TestAgedSameRepositoryWorkOutranksYoungOtherRepositoryWork` (the aged-FIFO
  inversion, red before this decision: the young other-repository demand was the
  one admitted), `TestBoundedHandoffWaveAdmitsSameRepositoryWorkTheHeadCanSpare`
  (the same two answers from the second bound pass, with the handoff latch
  proving which pass decided), and
  `TestTheReservedHeadsRepositorySlotBoundsWhoIsAdmitted` (the bound itself,
  stated where it is enforced: an unconfigured cap and a last slot admit the other
  repository, one spare slot and more admit the aged same-repository demand),
  with `TestReservedRemainderDemandsDropsNothingWithoutAReservation` for the
  no-reservation case.
- `internal/scheduler/scheduler_reserved_remainder_test.go` (2026-08-19
  amendment): `TestASameRepositoryCandidateThatCannotFitDoesNotSpendTheHeadsSpareSlot`,
  seed 82's tick 298 reduced — red before the amendment, where the six-core
  builder took the slot and the other repository took the vector.
- Every ADR 0029 test is retained unchanged, including
  `TestMacRemainderNeverTakesTheReservedHeadsRepositorySlot`, which is now the
  `slack == 0` case and still passes.

## Not addressed here

The residual is shared across platforms but arbitrated one platform at a time:
`planLinux` (with `safeBackfill`) plans before `fillMacRemainder`, so a young
Linux demand can still take a residual that an older macOS demand would have won
under a single global ordering. That is what admitted the young `large` in the
tick above once the maestros were excluded, and it is a separate decision —
co-planning the shared residual across platforms — not a repository-cap
question. This ADR removes the exclusion that starved those maestros for 4h39m;
it does not change which pass plans first.

macOS admission still has no repository-cap accounting of its own, exactly as
ADR 0029 recorded. This decision only refines the guarantee that a macOS spawn
cannot take a *reserved head's* cap slot.
