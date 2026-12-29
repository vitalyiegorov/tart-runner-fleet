# ADR 0113: GitHub says which jobs were lost

## Status

Accepted, 2026-12-28. Issue [#590](https://github.com/vitalyiegorov/tart-runner-fleet/issues/590).

## Context

The fleet promises that it does not lose a customer's jobs, and nothing counted the jobs it lost. When
a runner goes silent, GitHub waits about ten minutes and ends the job as `failed`, like a job whose
tests failed.

The node's own records cannot tell the two apart. It knows when it ended a runner, but not that a
guest froze while its VM kept running, or that the network was down. Of the five jobs lost on the
owner's nodes in the second half of December 2026, the node had ended the runner first in two.

## Decision

**A lost job is one that GitHub ended while its runner still had steps to report.** One of its steps
is unfinished, or it ended more than a minute after the job did, because the runner came back and
uploaded what it had. This was checked against 3,941 jobs of that time. It named the five jobs that
carry GitHub's own note "lost communication with the server", one job that was cancelled after its
container had died, and no other. A failed job without any step counts too, because its runner died at
once; there was none among them.

`fleet lost-jobs` asks the daemon which jobs are not known to have passed here, and then asks GitHub
about each of their runs with the App key from the configuration. It is a command, so the daemon makes
no extra requests and stores nothing new. The daemon gains one read-only route, `/v1/failed-jobs`.

**The cause is the node's record of the runner's end:** a drain phase, if that drain began before GitHub
gave up, or else `runner_silent`. The fleet is to blame, with one exception: a job that ran past its
profile's occupancy budget. The limit is the operator's, and a runner that had been silent for ten
minutes by then would have been given up by GitHub first. A node that lost its connection drains the
runner later than GitHub gave up, and stays to blame.

The word on a job's end can get lost between GitHub and the node. A job whose runner is gone is therefore
asked about as well.

A job that GitHub cancelled after 24 hours without a runner is listed as `never_started`.

## Considered and not done

- **The order of the node's own records:** a runner that was recovered before the job had a result. It
  needs no request, and missed three of the five.
- **GitHub's note itself.** It needs the App permission `checks: read`, which no installed App has.
- **Checking each failure as it happens** and storing the answer. That is a migration and a loop in the
  daemon, for a report that somebody reads once in a while.

## Consequences

The report takes a second or two for each run with a failed job. It stops when the
installation's requests for the hour are nearly used up, because the fleet needs them to read its queue.

A job that GitHub does not list or has not ended yet, or whose runner this node never learned, is counted
as unchecked. The report never takes a missing answer for a clean one.

A network outage counts against the fleet, although the network may be the customer's. So does a
cancelled job whose cleanup steps outlast GitHub's time limit; none was seen. The report links each run,
so a person can settle it.

GitHub drops the steps of old jobs. A window is at most 30 days, as for `fleet traffic`.
