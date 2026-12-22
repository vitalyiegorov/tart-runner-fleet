# ADR 0106: The kernel decides who is the controller

## Status

Accepted, 2026-12-22. Issue [#295](https://github.com/vitalyiegorov/tart-runner-fleet/issues/295).
Amends [ADR 0075](0075-a-slow-lease-renewal-is-let-finish-inside-the-lease.md):
the lease it renews lasts five minutes instead of thirty seconds and is no longer
what excludes a second controller of this release. Its invariants 1 to 3 stand;
invariant 4 now needs the kernel lock as well.

## Context

On 2026-12-22 the Omarchy controller exited ten times between 15:45Z and 16:41Z
with `controller authority lost: renew lease`. Each exit re-created every
scale-set session.

The store's WAL write lock was sampled for twelve minutes. The controller held it
for up to 24 seconds at a time, and in nine of the eleven holds longer than two
seconds one of its threads was in btrfs `fsync`. A side-by-side test in the same
filesystem took up to 11.6 s for a commit with `synchronous=FULL` and up to 0.04 s
without `fsync`. Other work on the disk was stalling the controller's commits.

A renewal is a write to that database, so it waited too. ADR 0075 and the
separate lease connection (#302) gave it more time inside a thirty-second lease.
That cannot help when the stalls last as long as the lease.

The lease answered a question the operating system answers better. Only processes
on one host, sharing one database file, can compete for this authority. For that
case a timer is the wrong tool: too short and it kills a healthy controller, too
long and a crash leaves the node idle.

## Decision

**A controller holds an exclusive kernel file lock (`flock`) on
`<database>.authority.lock` for as long as it may act.** The kernel frees it when
the process ends, however it ends. It needs no renewal, no clock and no disk
write, so no stall can take it away. The lock is named after the database, so
canary and authority mode take only a plain path: a SQLite `file:` URI could name
one database, and so its lock, in several ways, and is refused.

**The lease row stays, for releases that cannot see the lock.** During an update
or a rollback, an older release could start beside a newer one, and it reads only
the row. So the row is still taken, renewed and obeyed, with two changes:

- It lasts five minutes and is still renewed every ten seconds. It must outlast a
  stall, and a row lost while the host slept must be noticed soon. It no longer
  has to reveal a crash quickly.
- Every holder of one lock file writes the same owner, `authority-lock/<inode>/flock`.
  Holding the lock proves that the previous holder is gone, so its row is taken
  over at once. A replaced lock file is another owner and proves nothing.

A controller takes the lock first and then the row, and releases them in reverse.
It waits up to 45 seconds for each, as before.

**Authority is the last thing a stopping controller gives up.** It used to release
it before closing its scale-set sessions and admin server, so that a successor did
not wait out the lease. The lock makes that shortcut unnecessary. If the service or
an operator's discharge outlives its shutdown budget, authority is kept until the
process exits. The row is renewed until authority is released, not only until the
stop signal.

**Losing authority stops everything at once.** One context, held while authority
is, ends with the loss. It cancels a start still opening sessions, the running
service and any discharge in flight, and the admin socket refuses new ones while
the service drains. The loss is noticed at the lease's expiry even if a renewal is
stuck in `fsync`. Work that ignores the cancellation gets five seconds, and so does
closing the servers and sessions; removing the row can take five more. Then the
process exits, which ends it. Only a renewal stuck in `fsync` delays the exit until
the disk answers; nothing acts meanwhile.

**A stopping daemon closes its admin socket before its sessions,** so no discharge
starts on the way out.

### Invariant

1. Two controllers of this release or later never act together: the kernel grants
   the lock once.
2. A controller of this release never acts beside an older one. It cannot take a
   live older controller's row, and it still stops when its own row is lost or
   has expired.
3. The lock file is never deleted by the fleet. If someone deletes it under a
   live controller, a second one can lock the new file, but the live controller's
   row names the old one, so the second is refused until that row expires.

## Alternatives rejected

- **A second database for the lease, without `fsync`.** It removes the stall. But
  older releases would not see it, so it needs the same long-lived row, and it
  keeps a timer where none is needed.
- **Only a longer lease.** It is the smallest change, but after a hard kill the
  node would wait the whole lease out.
- **`synchronous=NORMAL` on the main database.** Work must be durable before a
  Scale Set message is acknowledged.

## Consequences

- A storage stall no longer ends a controller unless it blocks every renewal for
  nearly five minutes.
- After a crash the next controller takes authority immediately, instead of after
  up to thirty seconds. If the lock file was deleted as well, it waits up to five
  minutes for the row.
- **Rollback:** after a clean stop there is no wait. After a hard kill, or a stop
  that could not remove the row or kept it for unfinished work (the log then says
  `authority lease row not released`), a release from before this ADR can wait up to five
  minutes for the row, restarting under its supervisor until then.
- A stall still delays the controller's other writes. This decision does not make
  the disk faster. It also does not change the `podman info` preflight timeouts
  that sometimes followed an exit.
- Once no supported rollback target predates this ADR, the row and its renewal
  can be deleted.

Tests: `internal/daemon/authority_lock_test.go` (the stall replay is red on the
thirty-second lease) and `internal/adapters/filelock/filelock_test.go` (a killed
holder frees the lock).
