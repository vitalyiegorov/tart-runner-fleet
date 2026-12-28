# ADR 0112: A failed name lookup is asked of the name server

## Status

Accepted, 2026-12-28. Issue [#503](https://github.com/vitalyiegorov/tart-runner-fleet/issues/503).

## Context

macOS remembers a failed name lookup. On 2026-11-10 the home connection was down for a short time.
Half an hour after it came back, the Mac mini and the MacBook still could not resolve
`api.github.com`, while the name server on the same network answered. Neither node took work until a
person flushed the cache as root. Every retry the fleet makes asked the same resolver again, so no
number of retries could help. The Linux nodes recovered alone. The MacBook logged 135 more such
failures in one hour on 2026-12-20.

## Decision

**When the system cannot resolve a GitHub host, the daemon asks the network's name server itself.**
Go has its own resolver, which reads `/etc/resolv.conf` and keeps no memory of failures. The dialer
under the daemon's GitHub clients (REST, message sessions and the scale-set audit) uses it after a lookup error and
only then. If neither finds the name, the system's error is the one reported, so the log still says
`cause=dns`, or `cause=timeout` if the lookup timed out.

The system's resolver stays first. It knows a VPN's private names and encrypted DNS profiles, which
`/etc/resolv.conf` does not. A node whose lookups work behaves exactly as before.

## Considered and not done

- **Go's resolver alone** (`GODEBUG=netdns=go`). One line, but it breaks a Mac on a VPN with private
  names or on a network that allows only encrypted DNS.
- **Asking only for GitHub's public names,** to keep the private name of a proxy or a GitHub server
  away from the name server. Without its VPN the Mac asks that same server for it anyway, and a list of
  names would have to follow GitHub's.
- **Flushing the cache.** It needs root, which the controller does not have and should not get.
- **The updater.** It runs every few minutes, and a missed update costs nothing.

## Consequences

A Mac takes work again on the first poll after its network is back.

The official client takes a whole HTTP client, not a dialer, and changes the retry rules of the one it
is given: its request for an admin token retries a 401 and a 403. The session therefore gets its own,
so an expired session token is still renewed at once. Creating, finding and removing a runner share the
other one, and now retry a 401 or 403 for seven seconds before they report it. The library's own waits
would use up their deadline of 15 seconds, and the refusal would read as a timeout.

A virtual machine asks its host's resolver, so a job may still fail to find a host that the Mac
remembers as missing. [`OPERATIONS.md`](../OPERATIONS.md) has the command that clears it.
During a real outage each attempt to connect takes up to five seconds longer to fail, within the deadline
of its request.
