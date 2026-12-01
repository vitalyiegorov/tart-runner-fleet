#!/usr/bin/env bash
# Rank a Linux node's CI container guests below every process at
# oom_score_adj 0 or above for the host OOM killer (issue #548, ADR 0104).
# Run as root on each Linux node.
#
#   oom-protection.sh [--dry-run] [--unit UNIT] UID GUEST_LIMIT_MIB   apply
#   oom-protection.sh [--dry-run] [--unit UNIT] --undo UID            undo
#
# UID is the fleet user's uid. GUEST_LIMIT_MIB is the memory of the node's
# largest Linux profile (`memoryMb` in fleet.json), the most any one guest
# process can hold; `fleet doctor` prints the exact command for its node.
# UNIT is the fleet's user unit: tart-runner-fleet-authority.service (the
# default), tart-runner-fleet-canary.service, tart-runner-fleet-shadow.service,
# or tart-runner-fleet.service in observe mode. Pass the same UNIT to --undo.
#
# The script is idempotent. It never restarts the user's session or the
# daemon: the daemon takes the new value at its next restart.
#
# UNYOKE_OOM_ROOT (a directory prefix), UNYOKE_OOM_MEMINFO,
# UNYOKE_OOM_PAGESIZE and SYSTEMCTL exist for the repository's tests;
# production leaves them unset.
set -euo pipefail

root="${UNYOKE_OOM_ROOT:-}"
systemctl_bin="${SYSTEMCTL:-systemctl}"
unit="tart-runner-fleet-authority.service"
dry_run=0
undo=0
# What every user service already runs at (the stock user@'s 100 plus
# systemd's +100 for an unprivileged manager). Pinned so lowering the manager
# does not lower the owner's other services with it.
user_service_adj=200
dropin="50-unyoke-oom-protection.conf"

usage() {
	sed -n '2,21p' "$0" | sed 's/^# \{0,1\}//' >&2
	exit 2
}

fail() {
	printf '%s\n' "$*" >&2
	exit 1
}

say() { printf '%s\n' "$*"; }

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
[[ "$uid" =~ ^[1-9][0-9]{0,8}$ ]] || {
	echo "UID must be a positive integer: $uid" >&2
	exit 2
}
[[ "$unit" =~ ^[A-Za-z0-9@._-]+\.service$ ]] || {
	echo "unit must be a service name: $unit" >&2
	exit 2
}
if ((!dry_run)) && [[ -z "$root" ]] && [[ "$(id -u)" -ne 0 ]]; then
	fail "run as root, or pass --dry-run"
fi

user_name=$(getent passwd "$uid" | cut -d: -f1 || true)
manager_dropin="$root/etc/systemd/system/user@$uid.service.d/$dropin"
default_dropin="$root/etc/systemd/user.conf.d/$dropin"
unit_dropin="$root/etc/systemd/user/$unit.d/$dropin"
# The live manager value before the first apply, so undo restores it.
state_file="$root/var/lib/unyoke-oom-protection/user-$uid.state"

# guest_adj mirrors the kernel's oom_badness: a process scores its pages plus
# adj × (totalpages / 1000), totalpages being RAM plus swap and the division
# in integer pages. -(ceil(limit / unit) + 1) keeps a guest process the size
# of its container's limit below every process at 0 or above; the extra unit
# is the margin for page tables. It is a strong preference, not a bound: the
# score also counts shared file pages another cgroup was charged for. Never -1000: that would also
# exempt guests from their own container's limit. internal/adapters/podman
# RequiredGuestOOMScoreAdj computes the same value for `fleet doctor`.
guest_adj() {
	local limit_mib="$1" page_size mem_kib swap_kib per_unit limit_pages units
	# Seven digits bound the arithmetic far below 64-bit overflow.
	[[ "$limit_mib" =~ ^[1-9][0-9]{0,6}$ ]] || {
		echo "GUEST_LIMIT_MIB must be an integer from 1 to 9999999: $limit_mib" >&2
		exit 2
	}
	page_size="${UNYOKE_OOM_PAGESIZE:-$(getconf PAGESIZE)}"
	read -r mem_kib swap_kib < <(awk '$1 == "MemTotal:" { m = $2 } $1 == "SwapTotal:" { s = $2 }
		END { print m + 0, s + 0 }' "${UNYOKE_OOM_MEMINFO:-/proc/meminfo}")
	per_unit=$(((mem_kib + swap_kib) * 1024 / page_size / 1000))
	((per_unit > 0)) || fail "cannot read MemTotal and SwapTotal"
	limit_pages=$((limit_mib * 1024 * 1024 / page_size))
	units=$(((limit_pages + per_unit - 1) / per_unit + 1))
	((units < 1000)) || fail "a guest limit of $limit_mib MiB needs -1000 on this host: no value protects it"
	echo "-$units"
}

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

# manager_pid prints the user manager's PID, or nothing when systemd reports
# it stopped (MainPID 0). A lookup that fails is never read as stopped.
manager_pid() {
	local pid
	pid=$("$systemctl_bin" show --property MainPID --value "user@$uid.service") ||
		fail "cannot look up user@$uid.service's MainPID; nothing was changed"
	[[ "$pid" =~ ^[0-9]+$ ]] || fail "user@$uid.service reported MainPID '$pid'; nothing was changed"
	if [[ "$pid" != 0 ]]; then
		echo "$pid"
	fi
}

# valid_adj accepts an oom_score_adj value the kernel could hold.
valid_adj() {
	[[ "$1" =~ ^-?[0-9]{1,4}$ ]] && (($1 >= -1000 && $1 <= 1000))
}

# pin_manager opens the user manager's /proc/<pid>/oom_score_adj, then
# checks that the PID is still the manager (comm systemd, cgroup
# user@<uid>.service/init.scope), then reads its current score through the
# open descriptor. A descriptor names the process it was opened on: if that
# process exits, reads and writes through it fail, so a PID reused after the
# open can neither supply the recorded score nor receive a value.
pin_manager() {
	local pid="$1" cgroup comm path
	path="$root/proc/$pid/oom_score_adj"
	if [[ ! -r "$path" ]] || ! exec {manager_rfd}<"$path"; then
		fail "cannot read user@$uid.service's oom_score_adj (pid $pid); nothing was changed"
	fi
	if ((!dry_run)); then
		exec {manager_wfd}<>"$path" ||
			fail "cannot open /proc/$pid/oom_score_adj for writing; nothing was changed"
	fi
	cgroup=$(cat "$root/proc/$pid/cgroup" 2>/dev/null || true)
	comm=$(cat "$root/proc/$pid/comm" 2>/dev/null || true)
	[[ "$comm" == systemd && "$cgroup" == *"/user@$uid.service/init.scope" ]] ||
		fail "pid $pid is no longer user@$uid.service's manager; nothing was changed, rerun the script"
	IFS= read -r manager_score <&"$manager_rfd" || true
	valid_adj "$manager_score" ||
		fail "cannot read user@$uid.service's oom_score_adj (pid $pid); nothing was changed"
}

# set_manager_adj gives the pinned user manager a value without restarting
# it. A root write also moves the kernel's floor (oom_score_adj_min), which is
# what lets the manager start the fleet unit below 100.
set_manager_adj() {
	local value="$1" pid="$2"
	if ((dry_run)); then
		say "would write $value to /proc/$pid/oom_score_adj (user@$uid.service)"
		return
	fi
	printf '%s\n' "$value" >&"$manager_wfd" ||
		fail "user@$uid.service (pid $pid) exited before it was given $value; rerun the script"
	say "user@$uid.service (pid $pid) now runs at oom_score_adj $value"
}

# lock_host holds one host-wide lock for the whole run, so two runs never
# interleave their owner checks and writes. A held lock fails fast.
lock_host() {
	((dry_run)) && return
	local lock_file="$root/run/lock/unyoke-oom-protection.lock" lock_fd
	install -d -m 0755 "$(dirname "$lock_file")"
	exec {lock_fd}>>"$lock_file"
	flock -n "$lock_fd" || fail "another oom-protection.sh run holds $lock_file; nothing was changed"
}

# reload_user_manager makes the running user manager read the drop-in. A
# manager that is not running reads it when it starts; a reload that fails on
# a running one is an error, because the setup is then incomplete.
reload_user_manager() {
	local pid="$1"
	if [[ -z "$pid" ]]; then
		say "user@$uid.service is not running: it reads the drop-ins when it starts"
		return
	fi
	[[ -n "$user_name" ]] || fail "no user with uid $uid: cannot reload its user manager"
	run "$systemctl_bin" --user --machine "$user_name@" daemon-reload ||
		fail "reloading $user_name's user manager failed; the setup is incomplete, rerun the script"
}

# The pin is machine-wide. Never override a DefaultOOMScoreAdjust someone else
# set to a different value, in any place systemd reads user.conf from.
check_default_pin() {
	local file line
	for file in "$root"/usr/lib/systemd/user.conf "$root"/usr/lib/systemd/user.conf.d/*.conf \
		"$root"/usr/local/lib/systemd/user.conf.d/*.conf "$root"/run/systemd/user.conf.d/*.conf \
		"$root"/etc/systemd/user.conf "$root"/etc/systemd/user.conf.d/*.conf; do
		[[ -f "$file" && "$file" != "$default_dropin" ]] || continue
		# The last line counts even without a trailing newline.
		while IFS= read -r line || [[ -n "$line" ]]; do
			line="${line//[[:space:]]/}"
			[[ "$line" == DefaultOOMScoreAdjust=* ]] || continue
			[[ "${line#DefaultOOMScoreAdjust=}" == "$user_service_adj" ]] ||
				fail "$file already sets $line; this setup pins $user_service_adj and will not override it"
		done <"$file"
	done
}

header="# Installed by tart-runner-fleet deploy/oom-protection/oom-protection.sh
# (issue #548, ADR 0104). Undo with: oom-protection.sh --unit $unit --undo $uid"

# The pin and the unit drop-in are shared by every user on the host, so only
# one uid may own the setup at a time.
other_owner() {
	local file
	for file in "$(dirname "$state_file")"/user-*.state; do
		[[ -f "$file" && "$file" != "$state_file" ]] && basename "$file"
	done
	return 0
}

lock_host
pid=$(manager_pid) || exit 1

if ((undo)); then
	if [[ ! -f "$state_file" ]]; then
		say "nothing to undo: no setup is recorded for uid $uid ($state_file)"
		exit 0
	fi
	recorded_unit=$(sed -n 's/^unit=//p' "$state_file")
	prior_adj=$(sed -n 's/^manager_adj=//p' "$state_file")
	[[ "$recorded_unit" == "$unit" ]] ||
		fail "the setup for uid $uid was installed for $recorded_unit, not $unit: pass --unit $recorded_unit"
	valid_adj "$prior_adj" ||
		fail "$state_file records manager_adj '$prior_adj', not a score; nothing was changed"
	owner=$(other_owner)
	[[ -z "$owner" ]] ||
		fail "$owner still records a setup that shares these drop-ins; undo it first. Nothing was changed"
	if [[ -n "$pid" ]]; then
		pin_manager "$pid"
	fi
	# Every check has passed; only now does anything change.
	remove_file "$unit_dropin"
	remove_file "$manager_dropin"
	remove_file "$default_dropin"
	run "$systemctl_bin" daemon-reload
	if [[ -n "$pid" ]]; then
		set_manager_adj "$prior_adj" "$pid"
	fi
	reload_user_manager "$pid"
	remove_file "$state_file"
	((dry_run)) || say "undone. The daemon and the processes the manager started meanwhile keep the lower floor until they restart."
	exit 0
fi

adj=$(guest_adj "${args[1]}")
say "guests will run at oom_score_adj $adj"
check_default_pin
[[ -n "$pid" ]] || fail "user@$uid.service is not running: start it (or log in) so $unit can be checked"
[[ -n "$user_name" ]] || fail "no user with uid $uid"
load_state=$("$systemctl_bin" --user --machine "$user_name@" show --property LoadState --value "$unit") ||
	fail "cannot look up the LoadState of $unit for $user_name; nothing was changed"
[[ "$load_state" == loaded ]] ||
	fail "$unit is not loaded for $user_name (LoadState=${load_state:-unknown}); pass the fleet's unit with --unit"
owner=$(other_owner)
[[ -z "$owner" ]] ||
	fail "$owner already records a setup, and its drop-ins are shared by every user: undo it first. Nothing was changed"
if [[ -f "$state_file" ]]; then
	recorded_unit=$(sed -n 's/^unit=//p' "$state_file")
	[[ "$recorded_unit" == "$unit" ]] ||
		fail "uid $uid is already set up for $recorded_unit; undo that first with --unit $recorded_unit --undo $uid"
fi
pin_manager "$pid"
# Every check has passed; only now does anything change. The first apply
# records the score read from the pinned manager.
if [[ ! -f "$state_file" ]]; then
	write_file "$state_file" "unit=$unit
manager_adj=$manager_score"
fi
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
set_manager_adj "$adj" "$pid"
reload_user_manager "$pid"
if ((dry_run)); then
	say "dry run: nothing changed."
else
	say "done. $unit takes oom_score_adj $adj at its next restart (the next release update)."
fi
