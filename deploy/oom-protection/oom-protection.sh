#!/usr/bin/env bash
# Rank a Linux node's CI container guests below every root-owned process for
# the host OOM killer (issue #548, ADR 0104). Run as root on each Linux node.
#
#   oom-protection.sh [--dry-run] [--unit UNIT] UID ENVELOPE_MIB   apply
#   oom-protection.sh [--dry-run] [--unit UNIT] --undo UID         undo
#
# UID is the fleet user's uid. ENVELOPE_MIB is the node's guest memory
# envelope: `.data.envelope.memoryMiB` from `fleet status --output json`.
# The script is idempotent. It never restarts the user's session or the
# daemon: the fleet daemon picks the new value up at its next restart.
#
# UNYOKE_OOM_ROOT (a directory prefix) and SYSTEMCTL exist for the repository's
# tests; production leaves both unset.
set -euo pipefail

root="${UNYOKE_OOM_ROOT:-}"
systemctl_bin="${SYSTEMCTL:-systemctl}"
unit="tart-runner-fleet-authority.service"
dry_run=0
undo=0
# The stock OOMScoreAdjust of user@.service, which undo restores live.
stock_manager_adj=100
# What every user service already runs at (the stock manager's 100 plus
# systemd's +100 for an unprivileged manager). Pinned so lowering the manager
# does not lower the owner's other services with it.
user_service_adj=200
dropin="50-unyoke-oom-protection.conf"

usage() {
	sed -n '2,13p' "$0" | sed 's/^# \{0,1\}//' >&2
	exit 2
}

args=()
while (($#)); do
	case "$1" in
	--dry-run) dry_run=1 ;;
	--undo) undo=1 ;;
	--unit)
		[[ $# -ge 2 ]] || usage
		unit="$2"
		shift
		;;
	-h | --help) usage ;;
	-*) usage ;;
	*) args+=("$1") ;;
	esac
	shift
done

if ((undo)); then
	[[ ${#args[@]} -eq 1 ]] || usage
else
	[[ ${#args[@]} -eq 2 ]] || usage
fi
uid="${args[0]}"
[[ "$uid" =~ ^[1-9][0-9]*$ ]] || {
	echo "UID must be a positive integer: $uid" >&2
	exit 2
}
[[ "$unit" =~ ^[A-Za-z0-9@._-]+\.service$ ]] || {
	echo "unit must be a service name: $unit" >&2
	exit 2
}
if ((!dry_run)) && [[ -z "$root" ]] && [[ "$(id -u)" -ne 0 ]]; then
	echo "run as root, or pass --dry-run" >&2
	exit 1
fi

manager_dropin="$root/etc/systemd/system/user@$uid.service.d/$dropin"
default_dropin="$root/etc/systemd/user.conf.d/$dropin"
unit_dropin="$root/etc/systemd/user/$unit.d/$dropin"

# guest_adj is -ceil(1000 * envelope / (RAM + swap)): the kernel adds
# oom_score_adj thousandths of RAM plus swap to a process's size, so a guest
# process no larger than the whole envelope still scores at or below zero, and
# below every process at 0 or above. Never -1000: that would also exempt
# guests from their own container's memory limit, and nothing could be killed.
guest_adj() {
	local envelope_mib="$1" total_kib envelope_kib adj
	[[ "$envelope_mib" =~ ^[1-9][0-9]*$ ]] || {
		echo "ENVELOPE_MIB must be a positive integer: $envelope_mib" >&2
		exit 2
	}
	total_kib=$(awk '$1 == "MemTotal:" || $1 == "SwapTotal:" { sum += $2 } END { print sum + 0 }' \
		"${UNYOKE_OOM_MEMINFO:-/proc/meminfo}")
	envelope_kib=$((envelope_mib * 1024))
	if ((total_kib <= 0)); then
		echo "cannot read MemTotal and SwapTotal" >&2
		exit 1
	fi
	adj=$(((1000 * envelope_kib + total_kib - 1) / total_kib))
	if ((adj >= 1000)); then
		echo "an envelope of $envelope_mib MiB is not below this host's RAM plus swap" >&2
		exit 1
	fi
	echo "-$adj"
}

say() { printf '%s\n' "$*"; }

run() {
	if ((dry_run)); then
		say "would run: $*"
	else
		"$@"
	fi
}

# write_file installs a root-owned file, rewriting it only if it differs.
write_file() {
	local path="$1" body="$2"
	if [[ -f "$path" ]] && [[ "$(cat "$path")" == "$body" ]]; then
		say "unchanged: $path"
		return
	fi
	if ((dry_run)); then
		say "would write: $path"
		printf '%s\n' "$body" | sed 's/^/    /'
		return
	fi
	install -d -m 0755 "$(dirname "$path")"
	printf '%s\n' "$body" >"$path.tmp"
	chmod 0644 "$path.tmp"
	mv -f "$path.tmp" "$path"
	say "wrote: $path"
}

remove_file() {
	local path="$1"
	if [[ ! -e "$path" ]]; then
		say "absent: $path"
		return
	fi
	if ((dry_run)); then
		say "would remove: $path"
		return
	fi
	rm -f "$path"
	rmdir "$(dirname "$path")" 2>/dev/null || true
	say "removed: $path"
}

# set_manager_adj gives the running user manager the value without restarting
# it. A root write also moves the kernel's floor (oom_score_adj_min), which is
# what lets the manager start the fleet unit below 100.
set_manager_adj() {
	local value="$1" pid
	pid=$("$systemctl_bin" show --property MainPID --value "user@$uid.service")
	if [[ -z "$pid" || "$pid" == 0 ]]; then
		say "user@$uid.service is not running: the drop-in applies when it starts"
		return
	fi
	if ((dry_run)); then
		say "would write $value to /proc/$pid/oom_score_adj (user@$uid.service)"
		return
	fi
	printf '%s\n' "$value" >"$root/proc/$pid/oom_score_adj"
	say "user@$uid.service (pid $pid) now runs at oom_score_adj $value"
}

reload_user_manager() {
	local name
	name=$(getent passwd "$uid" | cut -d: -f1 || true)
	if [[ -z "$name" ]]; then
		say "no user with uid $uid: skipped the user manager reload"
		return
	fi
	run "$systemctl_bin" --user --machine "$name@" daemon-reload ||
		say "could not reload $name's user manager; it reads the drop-in at its next reload"
}

header="# Installed by tart-runner-fleet deploy/oom-protection/oom-protection.sh
# (issue #548, ADR 0104). Undo with: oom-protection.sh --undo $uid"

if ((undo)); then
	remove_file "$unit_dropin"
	remove_file "$manager_dropin"
	remove_file "$default_dropin"
	run "$systemctl_bin" daemon-reload
	set_manager_adj "$stock_manager_adj"
	reload_user_manager
	((dry_run)) || say "undone. The fleet daemon keeps its lower value until it restarts."
	exit 0
fi

adj=$(guest_adj "${args[1]}")
say "guests will run at oom_score_adj $adj"
# The pin goes first, so no reload in between can lower the owner's services.
write_file "$default_dropin" "$header
[Manager]
DefaultOOMScoreAdjust=$user_service_adj"
write_file "$manager_dropin" "$header
[Service]
OOMScoreAdjust=$adj"
write_file "$unit_dropin" "$header
[Service]
OOMScoreAdjust=$adj"
run "$systemctl_bin" daemon-reload
set_manager_adj "$adj"
reload_user_manager
if ((dry_run)); then
	say "dry run: nothing changed."
else
	say "done. Restart $unit (or let the next release restart it) for guests to run at $adj."
fi
