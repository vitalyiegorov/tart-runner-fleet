# ADR 0113: GitHub says which jobs were lost

## Status

Accepted, 2026-12-28. Amended 2026-12-29, after the first reports from two busy nodes.
Issue [#590](https://github.com/vitalyiegorov/tart-runner-fleet/issues/590).

## Context

The fleet promises that it does not lose a customer's jobs, and nothing counted the jobs it lost. When
a runner goes silent, GitHub waits about ten minutes and ends the job as `failed`, like a job whose
tests failed.

The node's own records cannot tell the two apart. It knows when it ended a runner, but not that a
guest froze while its VM kept running, that the network was down, or that the Mac slept.

## Decision

**A lost job is one that GitHub ended while its runner still had steps to report.** One of its steps
is unfinished, or it ended more than a minute after the job did, because the runner came back and
uploaded what it had. A failed job also counts if it ended more than six minutes after its last step,
or has no step: its runner died after its last step, or at once. A healthy job ended within five minutes
of its last step in all of 13,268 cases, a network outage included.

This was checked against GitHub's own note "lost communication with the server" on the 1,681 failed jobs
that two of the owner's Macs ran from 2026-12-15 to 2026-12-29 and GitHub still had. Seven carry the
note, and the rule names those seven and no other.

`fleet lost-jobs` asks the daemon which jobs are not known to have passed here, and then asks GitHub
about each of their runs with the App key from the configuration. It is a command, so the daemon makes
no extra requests and stores nothing new. The daemon gains one read-only route, `/v1/failed-jobs`.

**The cause is the node's record of the runner's end:** a drain phase, if that drain began before GitHub
gave up, or else `runner_silent`. The fleet is to blame, with two exceptions: a cancelled job, see below,
and a job that ran past its profile's occupancy budget. The limit is the operator's, and a runner that had been silent for ten
minutes by then would have been given up by GitHub first. A node that lost its connection drains the
runner later than GitHub gave up, and stays to blame.

The time of a drain is that of its `deregister` operation. The transition history has no entry for a
drain that the scheduler planned, which is every kind but the one at a job's normal end. A drain that
gave up on its cleanup and was resumed counts from its resumption.

The word on a job's end can get lost between GitHub and the node. A job whose runner is gone is therefore
asked about as well. A node that was offline hears of the end late. The window therefore covers when the
node learned of it, and the report shows when GitHub ended the job, which can be earlier.

A job that GitHub cancelled after 24 hours without a runner is listed as `never_started`.

**A job that GitHub cancelled on a runner, and that the rule names, is listed as `canceled` and not
blamed on the fleet**, unless the node had drained its runner before. A person who forces the end of a
run leaves the same unfinished steps as a lost runner.
All four cancelled jobs that the rule named on those Macs were ended by force.

## Considered and not done

- **The order of the node's own records:** a runner that was recovered before the job had a result. It
  needs no request, but the node had drained the runner first in only two of the seven, both past their
  budget.
- **GitHub's note itself.** It needs the App permission `checks: read`, which no installed App has.
- **Checking each failure as it happens** and storing the answer. That is a migration and a loop in the
  daemon, for a report that somebody reads once in a while.

## Consequences

The report takes one to three seconds for each run with a failed job, and more for a run with many jobs.
It stops when the installation's requests for the hour are nearly used up, because the fleet needs them
to read its queue.

Jobs without a runner share one entry per run, because GitHub names no runner to tell them apart. One
that was cancelled, or whose end the node never heard, is listed as `never_started` if another in its run
waited 24 hours.

A job that GitHub does not list or has not ended yet, or whose runner this node never learned, is counted
as unchecked. The report never takes a missing answer for a clean one.

GitHub sometimes takes a job back from a runner before it begins. The node hears that it was cancelled,
and GitHub does not name that runner. Such a job is not lost, and not unchecked either, unless a job
without a runner still waits in its run or waited there for 24 hours. There were twelve on those Macs:
six were cancelled in the queue, and six went to another runner.

A long window on a busy node is therefore incomplete: 83 jobs of one Mac were in runs that had been
deleted within two weeks, and the other Mac had more than the 1,500 failed jobs that one report covers.
Such a node needs a report every day.

A network outage and a laptop whose lid was closed count against the fleet, although neither may be its
fault. A frozen guest whose job is then cancelled does not count. The report links each run, so a
person can settle it.

GitHub drops the steps of old jobs. A window is at most 30 days, as for `fleet traffic`.
