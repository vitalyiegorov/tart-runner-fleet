package podman

import (
	"bufio"
	"bytes"
	"strconv"
	"strings"
)

// ParseOOMScoreAdj reads a /proc/<pid>/oom_score_adj value. Anything else is
// not a value, never 0.
func ParseOOMScoreAdj(raw []byte) (int, bool) {
	value, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || value < -1000 || value > 1000 {
		return 0, false
	}
	return value, true
}

// maxGuestLimitMiB is the largest profile memory the sizing accepts, the same
// seven-digit bound as deploy/oom-protection/oom-protection.sh.
const maxGuestLimitMiB = 9999999

// RequiredGuestOOMScoreAdj is the highest oom_score_adj at which a guest
// process the size of its container's --memory/--memory-swap (limitMiB)
// scores below every process at 0 or above in a global OOM (ADR 0104). It
// mirrors the kernel's oom_badness: the score is a process's pages (rss,
// swap, page tables) plus adj × (totalpages / 1000), with totalpages RAM plus
// swap and the division in integer pages. One further unit is the margin for
// page tables and rounding.
//
// This is a strong preference sized from the container limit, not a bound:
// rss also counts resident file pages a guest maps but another cgroup was
// charged for, so a guest process can score above its own limit.
//
// It reports false rather than guessing when an input is missing, and when the
// answer would be -1000, which also exempts guests from their own container's
// limit.
func RequiredGuestOOMScoreAdj(limitMiB int, meminfo []byte, pageSize int) (int, bool) {
	mem, swap, ok := memAndSwapKiB(meminfo)
	// The script's bound: seven digits keeps limit × 1024 × 1024 far from
	// int64 overflow.
	if !ok || limitMiB <= 0 || limitMiB > maxGuestLimitMiB || pageSize <= 0 {
		return 0, false
	}
	perUnit := (mem + swap) * 1024 / int64(pageSize) / 1000
	if perUnit <= 0 {
		return 0, false
	}
	limitPages := int64(limitMiB) * 1024 * 1024 / int64(pageSize)
	units := (limitPages+perUnit-1)/perUnit + 1
	if units >= 1000 {
		return 0, false
	}
	return -int(units), true
}

// memAndSwapKiB reads MemTotal and SwapTotal from /proc/meminfo, both in KiB.
func memAndSwapKiB(meminfo []byte) (mem, swap int64, ok bool) {
	found := 0
	scanner := bufio.NewScanner(bytes.NewReader(meminfo))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 || (fields[0] != "MemTotal:" && fields[0] != "SwapTotal:") {
			continue
		}
		value, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || value < 0 {
			return 0, 0, false
		}
		if fields[0] == "MemTotal:" {
			mem = value
		} else {
			swap = value
		}
		found++
	}
	return mem, swap, found == 2
}
