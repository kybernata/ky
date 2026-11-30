package harness

import "syscall"

// mntNoWait is MNT_NOWAIT from <sys/mount.h>; the syscall package omits it.
const mntNoWait = 2

// platformMounts lists mounts with MNT_NOWAIT, which returns cached
// information instead of asking each filesystem, so a dead network mount
// cannot block the check.
func platformMounts() []mount {
	n, err := syscall.Getfsstat(nil, mntNoWait)
	if err != nil || n <= 0 {
		return nil
	}
	buf := make([]syscall.Statfs_t, n)
	n, err = syscall.Getfsstat(buf, mntNoWait)
	if err != nil {
		return nil
	}
	mounts := make([]mount, 0, n)
	for _, st := range buf[:n] {
		mounts = append(mounts, mount{point: cString(st.Mntonname[:]), fstype: cString(st.Fstypename[:])})
	}
	return mounts
}

func cString(b []int8) string {
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c == 0 {
			break
		}
		out = append(out, byte(c))
	}
	return string(out)
}
