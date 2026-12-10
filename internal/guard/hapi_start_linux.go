//go:build linux

package guard

import (
	"os"
	"strconv"
	"strings"
)

// processStartToken returns a stable per-incarnation identity for pid: field 22
// (starttime, clock ticks since boot) of /proc/<pid>/stat. ok=false when the
// process is gone or unreadable.
//
// ponytail: boot-relative, so a registry surviving a reboot could in theory
// collide with an identical tick count; add /proc/sys/kernel/random/boot_id to
// the token if registries ever outlive boots.
func processStartToken(pid int) (string, bool) {
	if pid <= 0 {
		return "", false
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false
	}
	return parseProcStatStart(string(b))
}

// parseProcStatStart extracts starttime from a /proc/<pid>/stat line. comm (field
// 2) may contain spaces and parentheses, so parse after the LAST ')': the
// remaining fields start at field 3 (state), making starttime index 22-3 = 19.
func parseProcStatStart(stat string) (string, bool) {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return "", false
	}
	f := strings.Fields(stat[i+1:])
	if len(f) <= 19 {
		return "", false
	}
	return f[19], true
}
