# ADR 0108: An operation outlives a failed lease renewal

## Status

Accepted, 2026-12-25. Issue [#577](https://github.com/vitalyiegorov/tart-runner-fleet/issues/577).

## Context

The operation worker renews a one-minute lease every 20 seconds. Any renewal
error cancelled the operation at once and killed its running command, although the
lease was still valid.

On Omarchy a `podman rm` died this way before its 405 s deadline, which
[ADR 0107](0107-a-container-removal-is-not-cut-short.md) had made its only limit.
Its leftover layer then held podman's storage lock, and the controller had no
successful tick from 08:18:34 to 08:40:01 UTC. The renewal error is inferred from
the timing: it was logged without a reason.

The controller's authority lease had the same fault and retries since
[ADR 0025](0025-saturation-is-not-durable-failure.md).

## Decision

- A renewal that did not complete is tried again after two seconds while the lease
  is valid. A lost lease, or one that no further attempt could renew before it
  expires, ends the operation.
- Each attempt may take only what is left of the lease. Ending one can make
  `database/sql` replace the store's connection, so the settings SQLite keeps per
  connection now travel in the DSN.
- The next renewal is due 20 seconds after the last successful one *began*, because
  the lease runs from there too. A slow commit no longer eats that margin.
- The failure carries the reason `operation_lease_renewal_failed`.

## Consequences

- A failed renewal ends the operation later than before, normally by the time its
  lease expires. An attempt that is waiting for a lock (up to the five-second
  `busy_timeout`) or inside a stalled `fsync` cannot be abandoned and delays that.
  This fences nothing less: the worker claims again only after its whole batch has
  ended, and the kernel lock excludes another controller
  ([ADR 0106](0106-the-kernel-decides-who-is-the-controller.md)).
- A disk that stalls for the whole lease still ends the operation.

## Rejected

- A longer lease: after a crash, the operation would wait that much longer to be
  claimed again.
