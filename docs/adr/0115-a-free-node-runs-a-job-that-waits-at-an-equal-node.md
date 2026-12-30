# ADR 0115: A free node runs a job that waits at an equal node

## Status

Accepted, 2026-12-29. Issue [#535](https://github.com/vitalyiegorov/tart-runner-fleet/issues/535).
It replaces the decision of 2026-12-10 on that issue, "bound jobs wait for their node".

It ships in steps, and the first four are in the code:

1. **A runner is ended by GitHub's ID**, for every guest.
2. The owner's side: a node accepts that another one runs its job.
3. The helping guest: its registration and its end.
4. Peers, and the start of a helping guest. Merged once every node runs steps 1 to 3, because the updater
   rolls back by itself and the release it returns to must be able to end a helping guest.
5. After a week of data, delete session adoption (ADR 0063, never built) and the idle bid (ADR 0082).

## Context

The goal is the owner's: never a free machine while a job it could run is waiting, by the simplest reliable
means and without a server.

GitHub gives a job to one *scale set* and never moves it. Every node owns its own sets, so the set decides the
machine before anyone knows which will have room. 49% of the sampled waiting time passed while another
eligible node had room.

Measured on GitHub on 2026-12-29 with scratch scale sets:

1. A program without the set's session registers a runner in the set, and the runner gets the job that waits there
   after 7 s. The session's owner receives `JobStarted` and `JobCompleted` naming that runner.
2. The same works after the owner vanished, closed its session, or never had one.
3. While a job waits, the set reads `assigned=1 running=0`.
4. A registered runner that never connected takes nothing: a second runner beside it got the job.
5. A healthy idle runner gets the set's next job within seconds. A surplus runner is spare, not harmful.
6. GitHub refuses to remove a runner once a job was handed to it, even if the runner is dead. Before that the removal
   succeeds. In one run it freed the waiting job in the same second; in another the job stayed queued with `assigned=0` for
   the 100 s watched, beside a healthy idle runner.
7. A job handed to a runner that died is stuck for 5 minutes. Then GitHub cancels the hand-over (`JobCompleted` with the result
   `canceled`, naming the dead runner, and `JobAssigned` again), and a healthy idle runner had the job 2 s later.

## Decision

**A node with room and nothing of its own to start runs a job that has waited 90 s at an equal set of another node, by
registering its guest's runner in that set.** 90 s lies above the 75 s start target; of 428 sampled jobs, the prompt starts took
under 30 s.

### Ending a runner (step 1, every guest)

GitHub returns a runner ID with each registration. **A guest's runner ID is stored before the guest receives its
configuration, and "remove runner ID" is the only proof that the runner is idle or gone.** GitHub removes and refuses in
one request, so nothing can happen between the check and the act.

Until now the runner was looked up by name. A lookup can wrongly find nothing while a job runs, and the drain then stopped
the guest under its job. The randomized test of this step reproduces that on the code before it.

| GitHub's answer | Meaning |
|---|---|
| Removed, or no such runner | no job runs on it, and none can come |
| Refused, `job still running` | a job runs, or was just handed over |
| Anything else | unknown: nothing changes, ask again |

Where it is asked:

- **Every drain**, before it may stop the guest. The order of a drain stays: one that stops the guest first for its own reason (dead
  guest, occupancy budget) still does. The confirmations after the removal stay lookups by name and only observe, because
  the inventory asks for them too, on every tick and without authority. Alone they no longer allow a stop.
- **A retry of a provision**: removed means clear the ID and register again, unless the guest is a container that already
  took a job (ADR 0010, amendment 2026-12-30); refused means the bootstrap did succeed, so go on.
- **Nowhere while registering.** GitHub registered the runner before the guest got its configuration, so the wait for a lookup by name
  is gone. It left a guest in `registering` for good when a quick job had already taken its one-time runner with it.

A registration that GitHub answers without an ID is refused, and the next attempt removes it by name. A row without an ID keeps the
lookup by name: a crash came before the ID was stored, and then no guest ever had the configuration, or an older release wrote the
row. Its drain asks a second time after the stop, because the first lookup may have missed the runner.

The ID is a column of its own, not a field of the scheduling metadata. Plans compare that document byte for byte, so a release
that does not know the field would refuse every plan that touches such a guest after a rollback. An older release ignores
the column. It cannot leave a wrong ID behind for the next upgrade, because an update waits until no guest is left.

### Peers (step 4)

For each of its bindings a node knows the sets of the same scope whose labels, without the set's own name, equal its own.
The parked-set audit already lists them, and before a start both sets are read again: labels and runner group must still be equal, and the peer's name unchanged.

A set that some queued job asks for by name is no peer meanwhile: that job wants the very node, and GitHub could hand it to the helper.
Such a job can still arrive just after a helper registered. Work that must never run elsewhere needs a set with a label of its own.

### When a node helps (step 4)

Only while the node's admission is open and its refusal episode is over (ADR 0096), the session of its own set is open, the planner's plan
contains no operation, and **no own job waits for room**. Otherwise the small jobs of other nodes could take the room that a large own job
waits for, again and again. An own job that would fit, and whose repository runs as many jobs as its cap allows, waits for one of those and not for room. It does
not count, and once it reaches the reservation age the planner keeps its room from any job as large (ADR 0038). When its cap frees up and it does not fit any more,
helping stops, so it waits at most for the jobs of other nodes that run at that moment.

The planner that exists decides about room: it runs once more per candidate, oldest first, with the same input plus that candidate as the
newest demand, so the reservation of an old own job at its cap, backfill and handoff rules hold. The first run whose only operation is the candidate's spawn is committed whole, in place of the first plan, so a one-time
backfill allowance it used up stays used. Every other run is dropped whole. A candidate is a job that

- a fresh REST snapshot lists as `queued`, created over 90 s ago, with labels that one of the bindings serves and none that names a set;
- none of those bindings' sets holds;
- has a peer set whose fresh counters show `assigned - running` above the number of guests this node already has on the way there;
- got no guest here for that peer set in the last 5 minutes (kept in memory), except one that runs a job by now: GitHub chose the job, so if
  this one still waits, the guest got another. Each guest counts for itself.

The peer's counters decide; the job only shows age and labels. Counters are read outside the tick, and only while an aged
candidate exists. Candidates live in memory, never in the demand tables, and a peer never joins the bindings, so queue
numbers, SLO, trickle and sweeps do not see them. An offer does count the room that a started guest takes, from the same tick on. The loop
that takes the REST snapshot looks for candidates after each one, and what it finds expires after two of its intervals.

Only authority mode helps, because only its audit lists the peers.

### The helping guest (step 3)

An ordinary instance of the ordinary profile, whose row names the peer set. Its runner registers there, with the control
connection of this node's own set for that repository: a registration names its set, and a removal needs only the runner's ID.

This node hears nothing about its job, and has no row for it. So nothing here is decided by such a row:

- **On every tick**, in a mode that runs executors, the node asks GitHub to remove the runner of each helping guest that has been
  Assigned or Running for a minute. Removed: the guest drains as a stalled assignment. Refused: Assigned becomes Running. Anything else changes nothing
  and is reported. Nothing is written before GitHub answered, and a row that moved meanwhile is asked about again. If the runner died
  under a job, the question repeats until GitHub gives the job up (7).
- The inventory does not ask its usual questions about the job, which also cost a lookup per guest and tick. So no rule for a stalled,
  lingering or inactive guest applies, and it is no stall evidence. The rules for a stopped or dead guest and the occupancy budget do.
- Inside a drain, an unreadable start of its own job does not block: the removal that follows is the check.
- It stands for no job that waits here, even if the numbers of the two jobs are equal: it keeps no such job from its own guest, counts as
  no empty exit of it, and no event of this node's own sets moves it.
- It takes no slot of this node's own set, in the offer and in the count of guests per set. It does count as a live guest, so an update
  and a session yield wait for it.

The peer set is a field of the scheduling metadata, not a column like the runner ID. It never changes after the plan that
creates the guest, and step 4 ships only when every release a node can return to knows it.

Both sets, the peer's and this node's own, are part of the operation that starts the guest, whose ID salts the guest's name. So no name repeats
across peers or nodes. Every earlier helping guest for the job raises the generation in the name, even a live one, because the job may need
another guest while the first runs a different job.

**There is no lock.** Two nodes, or the owner and a helper, may both start a guest in the same minute. The surplus runner takes the set's
next job (5) or is removed at the first question.

### The owner's side (step 2)

1. `JobStarted` naming a runner that has no instance row here, live or deleted, is accepted. Today it costs the session.
2. A guest of the owner whose job another runner started or completed is surplus: the existing stalled-assignment drain takes
   it after 60 s instead of 15 minutes, and it is no stall evidence. The removal by ID protects it if GitHub gave it another job.
3. When GitHub took a job back from a dead runner (7), the job waits again, with its runner fields cleared, unless the next
   runner's start arrived in the same message: then that start stands. If the dead runner was a
   guest here, it drains as a stalled assignment, which only the removal by ID decides. Until now such a job counted as canceled, and
   nothing started it again. After a real cancel by a user the REST absence expiry retires the row; until then it
   can cost a surplus guest.
4. Jobs that run elsewhere stay in `Held` while their row says started, also after the statistics are 2 minutes old. Otherwise an
   owner with room would offer no free slot. They take no room here, so they come on top of the set's configured capacity.
   GitHub's last count, however old, less the guests here, bounds them, so a lost completion does not keep an offer open.
5. `lost-jobs` lists a job that another node's runner started only once GitHub reported its end.
6. Orphan requeue (ADR 0099) waits until `assigned=0` has stood longer than the 5 minutes of (7), so it never cancels a job that
   GitHub is taking back. The zero must have stood since a reading from after the job came: while the job waited in the
   set, the set read one. Until then the zero counts as unknown, like a stale reading. The audit keeps the readings, and one that
   failed starts them again.

### What stays the same

Scheduler policy, admission, envelopes, reservations, offers (ADR 0082, 0084) and session yield (ADR 0047). No node touches another
node's session, runner or VM. A single node has no peers. No new setting, process, port or credential.

## Consequences

The simulation has several nodes with equal labels, Linux machines or Macs, a GitHub that behaves as measured, and two properties. No node
helps while an own job waits for room. And while observations are
fresh, a job that is assigned, queued and at least 90 s, one refresh and two ticks old has a guest started for it, if an equal node
admits, could start it now, has fewer guests on the way to that set than jobs wait there, has no own job that waits for room,
did not already try it in the last 5 minutes, and has no older candidate to start first. In its replay of the incident,
the longest wait at a node that is full for 21 minutes falls from 21.5 to 5.5 minutes.

Not guaranteed:

- Full nodes: the job waits. An own job that arrives just after a node started helping waits for the next slot. While an own job waits for
  room, the room that is free beside it stays unused by other nodes. A handoff between macOS and Linux work can refuse a candidate too.
- A job queued while no set offered a slot belongs to no set, so no node helps it. A later offer takes it, or the orphan
  requeue (ADR 0099).
- One helping start per node and tick, so several waiting jobs start one tick apart.
- A set that serves a whole organization may hand the helper a job of another repository than the one it was admitted for. Until it
  ends, the repository cap counts it for the wrong one.
- Orphan requeue knows the audits only. If a job was queued while no set offered a slot, one audit read zero, and later a set got the job
  and handed it to a runner that died just before the next audit, another node may cancel the run and start it again.
- REST or the App is unavailable: no new help once the last look has expired, and a guest that finished keeps its slot until GitHub answers. No running job is touched.
- A node that loses power in the minute between registering and taking a job: its runner can hold one job for the 5 minutes of (7).
  The same happens today to its own jobs.
- A registration whose answer was lost leaves an offline runner that no guest can start. It takes nothing (4), and GitHub expires it.

## Rejected

- **The runner's name as a lock.** It works, but shared names let one node remove another's runner, and a surplus is harmless.
- **Copying REST into the demand tables** as if a session had delivered it. A missing row would read as idle, and the row would outlive
  the decision.
- **Tuning offers further.** An offer is made before anyone knows who will have room.
- **One shared set per label.** One node holds its session, and a sleeping laptop blocks it.
- **Closing the session.** The job does not move.
- **Cancel and rerun.** It needs `actions: write` and restarts jobs.
- **Direct links between nodes, or a hub** ([#167](https://github.com/vitalyiegorov/tart-runner-fleet/issues/167)). GitHub must hand
  out the job anyway.
