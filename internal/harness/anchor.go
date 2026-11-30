package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// AnchorIdentity is the device and inode that the conversation's working
// directory denoted when the conversation was created. Known is false for a
// conversation created before identity was recorded, or whose directory could
// not be read at creation; such a conversation makes no claim that its tree is
// unchanged.
type AnchorIdentity struct {
	Known  bool
	Device uint64
	Inode  uint64
}

// statIdentity follows symlinks on purpose: the directory a command runs in is
// the symlink's target, and os.Getwd can return a path through a symlink.
// Comparing followed identities on both sides keeps a session launched through
// an unchanged symlink a match, while a symlink retargeted elsewhere differs.
func statIdentity(path string) (AnchorIdentity, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return AnchorIdentity{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return AnchorIdentity{Known: true, Device: uint64(st.Dev), Inode: uint64(st.Ino)}, nil
}

// Anchor states what the working directory denotes now compared with
// creation. It is a tripwire, not proof: a filesystem can reuse an inode after
// a delete and recreate, and nothing here restricts where tools may act.
type Anchor struct {
	// State is "same", "unknown", "changed", "missing" or "relative".
	State  string
	Detail string
}

// CheckAnchor compares the session's recorded directory identity with what
// the path denotes now. It only reads; it never refuses a launch.
func CheckAnchor(session Session) Anchor {
	directory := session.Directory
	if !filepath.IsAbs(directory) {
		return Anchor{"relative", fmt.Sprintf("the recorded working directory %q is relative, so it resolves against wherever this process was started rather than one fixed tree", directory)}
	}
	if !session.Anchor.Known {
		return Anchor{State: "unknown"}
	}
	now, err := statIdentity(directory)
	if err != nil {
		return Anchor{"missing", fmt.Sprintf("the working directory %s cannot be read now (%v); commands that run there will fail", directory, err)}
	}
	if now.Device != session.Anchor.Device || now.Inode != session.Anchor.Inode {
		return Anchor{"changed", fmt.Sprintf("the path %s now denotes a different directory than when this conversation was created (moved, recreated or relinked); earlier observations may describe another tree", directory)}
	}
	return Anchor{State: "same"}
}

// Notice is the startup line for a changed anchor, or empty when there is
// nothing to say.
func (a Anchor) Notice() string {
	if a.Detail == "" {
		return ""
	}
	return "Working directory notice: " + a.Detail
}

// AnchorNotice reports the anchor state for the launch notice. It is never
// fatal: relocating a repository is legitimate.
func (e *Engine) AnchorNotice() string {
	return CheckAnchor(e.Session).Notice()
}
