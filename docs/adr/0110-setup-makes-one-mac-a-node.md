# ADR 0110: Setup makes one Mac a node

## Status

Accepted, 2026-12-28. Issues [#589](https://github.com/vitalyiegorov/tart-runner-fleet/issues/589)
and [#161](https://github.com/vitalyiegorov/tart-runner-fleet/issues/161). Adds the case of a
Mac without an incumbent to [ADR 0001](0001-shadow-first.md), and more host paths to
[ADR 0069](0069-local-macos-shares-are-checked-before-startup.md). Extended to a Linux machine by
[ADR 0114](0114-setup-makes-one-linux-machine-a-node.md).

## Context

Installing a node took the six sections of `INSTALL.md`: download and verify a release, write a
configuration, register a GitHub App and move its key, create scale sets, render a LaunchAgent,
adopt the updater. The example configuration describes the owner's fleet. A team with one Mac
could not get through it without help.

Three rules were written for a fleet that already ran something. Authority follows observe,
shadow and canary, so that a new controller is compared with the one it replaces. The App key is
a file or a Keychain item that an operator puts there. Updates come through a logged-in `gh`.

## Decision

**`install.sh` puts a verified release on the Mac, and `fleet setup` does the rest.** The script
compares the archive with the release's published checksums and starts the release's own binary.
Setup connects packages that exist: the image build, scale-set provisioning, the release host and
its updater. `fleet uninstall` is its inverse.

**Setup knows its own installation by a record.** `state/setup.json` says what setup created: the
scope, the App, the name of this node at GitHub, and the runner version of the image it started to
build. It holds no secret. Without the record, a configuration, a database or a LaunchAgent on this
account is somebody else's, and neither command changes anything. The same holds when the
configuration names another session owner than the record. A controller that answers on the health
port, perhaps of another account, also stops setup, because one Mac runs one. Every step finds what
an interrupted run left, so the same command continues.

**GitHub makes the App and its key.** Setup serves one page on a loopback port. The page posts a
manifest to GitHub, GitHub returns a one-time code with setup's random `state`, and setup trades the
code for the App. The key goes to a file with mode `0600`: a LaunchAgent cannot answer a Keychain
prompt. The App must belong to the account the operator named, because GitHub installs a private App
nowhere else; another owner is a wrong login or somebody else's App. It is private to its owner, has
no webhook, and asks for the permissions that `docs/SECURITY.md` explains. Setup waits for the
installation by asking GitHub. A setup URL would stay in the App and point at a port that is closed.

**On a Mac without an incumbent, the operator's typed `start` is the promotion.** Observe and shadow
compare a candidate with a running controller, and canary keeps that controller as the way back.
Here there is neither, and the scale sets are new, so no job can reach the node before that moment.
Setup shows the repositories, the size and what the service will do without asking, and goes on only
after that word. It accepts no flag for it, and asks again after an interruption. The daemon's own
protections do not change: the kernel lock, the exact configuration, the healthy generation that
adoption requires. A node that replaces a controller still follows ADR 0001.

**The configuration is computed from the Mac.** macOS keeps two cores and at least 7 GB, 1 GB of
which is the reserve without which the daemon starts no VM. The builder gets up to 10 cores of the
rest, with 2 GB for each, but at most 60% of the memory. The compact shape is 4 cores with 7 or 8
GB. Two VMs run at once where both fit. Free memory is the kernel's pressure level: the page count
that is still the default elsewhere saw 13 of 24 GB on a nearly idle Mac whose level said 20. The floor
for free disk is at most 40 GB, because the image build leaves 50 of the 130 it asks for. The labels
are the same on every Mac, so a workflow does not depend on the hardware.

**A node without a login still updates.** If `gh` fails, the updater reads the public release with
`curl`. The checks after the download are the same.

**Uninstall ends what it started, and only that.** The random end of the
node's name is in the names of its scale sets, its VM profiles and the image it built, so a name proves
whose they are. It stops while such a VM runs or cannot be read, and while GitHub
has jobs for this Mac. It stops the service, takes the authority lock, looks at both again, and then
deletes this node's scale sets, the App's installation, its stopped VMs, its
image, what its image build left, and the installation directory. GitHub lets only a person delete an App,
so it opens that page. GitHub answers 401 for a deleted App as it does for a refused key.
Uninstall says so and goes on after the typed `remove`, because refusing would keep a customer who
deleted the App from ever uninstalling. The VM checks do not depend on GitHub.

### Invariant

1. Setup and uninstall change nothing on an account whose fleet has no record. Uninstall offers to
   delete a release that was only unpacked.
2. Nothing registers a runner or starts a daemon before the operator typed `start` in that run.
3. The App key exists in one file, and no secret is in any output, argument, configuration or record.
4. Uninstall deletes no VM that runs or whose state is unknown, and none that the fleet did not name.

## Considered and not done

- **Flags for an unattended setup.** Creating the App needs a browser, so nobody could use them.
- **Installing Tart.** It has a one-line installation of its own, and removing it would not be ours.
- **A package or a signed installer.** The checksums come from the same release, so they prove a
  complete download, not its author. That is the trust `INSTALL.md` always asked for.
- **Following the App's list of repositories.** The node reads its targets at start. A repository
  added later needs a change of the configuration.

## Consequences

An organization's Mac gives the App no access to code or settings. GitHub offers nothing narrower
than `administration` for a single repository, so that case can do more than it needs, and setup's
documentation recommends an organization.

Existing installations behave as before. The updater's rendering and activation moved into named
steps and did not change. The public download runs only where an update failed until now. A Mac whose
configured key file or console path is unusable is now refused by `config validate` and at
startup, whichever guests it runs, with the path in the message. Before, it failed later.
There is no schema, migration or API change.
