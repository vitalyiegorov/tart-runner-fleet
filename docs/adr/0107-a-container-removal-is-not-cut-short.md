# ADR 0107: A container removal is not cut short by the command timeout

## Status

Accepted, 2026-12-24. Issue [#568](https://github.com/vitalyiegorov/tart-runner-fleet/issues/568).

## Context

`podman rm` moves the container's layer to `overlay/tempdirs` and deletes the files
after it has released `storage.lock`. If it is killed, the next podman process that
opens the store deletes the leftover while holding that lock, and every other
podman command on the node waits.

The adapter killed every command at `tartControlTimeoutSeconds` (45 s). On
Omarchy's loaded btrfs disk a layer can take longer. On 2026-12-24 the lock's owner
was the cache server's health check, deleting two such leftovers one after the
other; the controller had no successful tick from 05:30:08 to 05:33:53 UTC.

## Decision

A removal runs under its caller's deadline only. A drain's is the operation
deadline (405 s with Omarchy's timeouts), with its claim renewed meanwhile. An
operator's discharge ends with its request. Every other podman command keeps the
command timeout.

## Consequences

- A slow removal delays the worker's next batch, not the tick, which can still
  observe the host.
- A removal that outlasts its caller, or a daemon stopped during one, still leaves
  a leftover for the next podman process.

## Rejected

- Moving the health check out of podman: the next podman command would do the same
  cleanup, often the controller's own.
- A separate removal timeout: one more setting, inside a deadline that exists.
