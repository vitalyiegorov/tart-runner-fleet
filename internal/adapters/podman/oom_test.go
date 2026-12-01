package podman

import "testing"

const (
	ubuntuVitaliiMeminfo = "MemTotal:       62327344 kB\nMemAvailable:   34000000 kB\nSwapTotal:       8388604 kB\nSwapFree:          69632 kB\n"
	omarchyMeminfo       = "MemTotal:       28352524 kB\nSwapTotal:      56705016 kB\n"
)

// The required value mirrors the kernel's oom_badness: the adjustment is
// multiplied by totalpages/1000 in integer pages, and one more unit is a
// margin for page tables (ADR 0104). A guest process can hold no more than its
// container's --memory/--memory-swap, the largest Linux profile's memory.
func TestRequiredGuestOOMScoreAdjCoversTheLargestProfile(t *testing.T) {
	for name, testCase := range map[string]struct {
		meminfo string
		limit   int
		want    int
	}{
		"ubuntu-vitalii, linux-4x16": {ubuntuVitaliiMeminfo, 16384, -239},
		"omarchy, linux-4x8":         {omarchyMeminfo, 8192, -100},
	} {
		got, ok := RequiredGuestOOMScoreAdj(testCase.limit, []byte(testCase.meminfo), 4096)
		if !ok || got != testCase.want {
			t.Fatalf("%s: got %d ok=%v, want %d", name, got, ok, testCase.want)
		}
		// The guarantee itself: the largest guest process plus the margin
		// still scores below zero.
		totalPages := parseMeminfoKiBForTest(t, testCase.meminfo) * 1024 / 4096
		if score := int64(testCase.limit)*256 + int64(got)*(totalPages/1000); score >= 0 {
			t.Fatalf("%s: a full guest scores %d", name, score)
		}
	}
}

func parseMeminfoKiBForTest(t *testing.T, meminfo string) int64 {
	t.Helper()
	mem, swap, ok := memAndSwapKiB([]byte(meminfo))
	if !ok {
		t.Fatal("meminfo did not parse")
	}
	return mem + swap
}

func TestRequiredGuestOOMScoreAdjIsUnknownRatherThanGuessed(t *testing.T) {
	for name, testCase := range map[string]struct {
		meminfo  string
		limit    int
		pageSize int
	}{
		"no profile":          {ubuntuVitaliiMeminfo, 0, 4096},
		"no meminfo":          {"", 16384, 4096},
		"garbled meminfo":     {"MemTotal: lots kB\nSwapTotal: 1 kB\n", 16384, 4096},
		"no swap line":        {"MemTotal: 1000 kB\n", 16384, 4096},
		"no page size":        {ubuntuVitaliiMeminfo, 16384, 0},
		"needs -1000":         {ubuntuVitaliiMeminfo, 69058, 4096},
		"a host under 1000 p": {"MemTotal: 1000 kB\nSwapTotal: 0 kB\n", 1, 4096},
		// Past the script's 7-digit bound, and far enough to overflow
		// limit × 1024 × 1024 in int64.
		"limit over 9999999 MiB": {ubuntuVitaliiMeminfo, 10000000, 4096},
		"limit that overflows":   {ubuntuVitaliiMeminfo, 1 << 62, 4096},
	} {
		if got, ok := RequiredGuestOOMScoreAdj(testCase.limit, []byte(testCase.meminfo), testCase.pageSize); ok {
			t.Fatalf("%s: invented %d", name, got)
		}
	}
}

func TestParseOOMScoreAdj(t *testing.T) {
	for raw, want := range map[string]int{"200\n": 200, "-239": -239, "-1000\n": -1000} {
		if got, ok := ParseOOMScoreAdj([]byte(raw)); !ok || got != want {
			t.Fatalf("%q: got %d ok=%v", raw, got, ok)
		}
	}
	for _, raw := range []string{"", "x", "1001", "-1001"} {
		if got, ok := ParseOOMScoreAdj([]byte(raw)); ok {
			t.Fatalf("%q parsed as %d", raw, got)
		}
	}
}
