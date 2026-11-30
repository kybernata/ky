package harness

import (
	"os"
	"strconv"
	"strings"
)

// platformMounts reads /proc/self/mountinfo, which lists mounts without
// touching them. An unreadable table yields no mounts: the stall rule then
// stays silent rather than guessing.
func platformMounts() []mount {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil
	}
	var mounts []mount
	for _, line := range strings.Split(string(b), "\n") {
		left, right, ok := strings.Cut(line, " - ")
		fields, tail := strings.Fields(left), strings.Fields(right)
		if !ok || len(fields) < 5 || len(tail) < 1 {
			continue
		}
		mounts = append(mounts, mount{point: unescapeMount(fields[4]), fstype: tail[0]})
	}
	return mounts
}

// unescapeMount decodes the octal escapes (\040 for space) mountinfo uses.
func unescapeMount(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
