# ADR 0107: A container removal is not cut short by the command timeout

## Status

Accepted, 2026-12-24. Amended 2026-12-30: the files go first. Issue
[#568](https://github.com/vitalyiegorov/tart-runner-fleet/issues/568).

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

## Amendment, 2026-12-30: the files go first

The first version said a slow removal cannot delay the tick. That was wrong.
`podman rm` holds the container's lock until its files are deleted, and `podman ps`
reads every container under its lock. On 2026-12-25 one removal of 2 min 37 s left
the controller without a successful tick for 2 min 47 s, and another stopped it for
over five minutes. Neither had been killed at that point.

The adapter now deletes a stopped container's files itself, with `podman unshare
... find <layer> ... -delete`, and then runs `podman rm`, which has only an empty
directory left. No podman lock is held meanwhile. With 400,000 small files on
podman 5.7, the slowest `podman ps` took 2.67 s during a plain `podman rm`, as long
as the removal itself, and 0.03 s while the files were deleted first. The `podman rm`
after that took 0.26 s.

- The files are deleted only after everything `podman rm` needs is confirmed:
  ownership, the runner and job evidence, and a stopped container.
- One `podman container inspect` gives the state, the mount and the path. The state
  must be `exited`, the layer must not be mounted, and the path must be one
  container's `overlay/<id>/diff` directory. Anything else is left to `podman rm`.
- Both commands are part of the removal, so they run under its deadline and not the
  command timeout: an `inspect` that timed out would hand a full layer to `podman rm`.
- If it is cut short, `find` ends with it (`setpriv --pdeathsig`), no `podman rm`
  starts, and the retry has less to delete.
- If it fails, `podman rm` deletes what is left, as before.

## Consequences

- A slow removal delays the worker's next batch, not the tick.
- A container whose stop was cut short before podman cleaned it up, or a node
  without `setpriv`, still takes the old way and can delay the tick.
- A `podman rm` that is killed still leaves a leftover for the next podman process,
  but it now has almost nothing to delete.

## Rejected

- Moving the health check out of podman: the next podman command would do the same
  cleanup, often the controller's own.
- A separate removal timeout: one more setting, inside a deadline that exists.
- Waiting for a killed `podman rm` to end by itself: the lock would be held for
  just as long.
- Reading the host without `podman ps`: the fleet would need a second answer to
  which containers exist.
