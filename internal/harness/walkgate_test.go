package harness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// In-package so the mount table can be replaced: the stall rule must be
// testable without a real network mount on the host.

func fakeMounts(t *testing.T, mounts ...mount) {
	t.Helper()
	saved := mountTable
	mountTable = func() []mount { return mounts }
	t.Cleanup(func() { mountTable = saved })
}

// TestBashWalkCorpus pins precision as much as coverage: each silent case is
// a command a wrong refusal would teach the model to route around.
func TestBashWalkCorpus(t *testing.T) {
	fakeMounts(t, mount{"/", "ext4"}, mount{"/mnt/c", "9p"}, mount{"/net", "nfs"}, mount{"/run/user/1000/doc", "fuse.portal"})
	const anchor = "/home/u/ky"
	for _, tc := range []struct {
		command, cwd string
		refuse       bool
	}{
		// Provable and refused.
		{"find / -name x", "", true},
		{"find / -xdev -name foo", "", true},
		{"find /home -name x", "", true},
		{"find /home/u", "", true},
		{"find .. -name x", "", true},
		{"grep -rn foo /usr", "", true},
		{"grep -r foo / 2>/dev/null", "", true},
		{"grep -R --include=*.go foo /", "", true},
		{"rg foo /", "", true},
		{"rg --files /", "", true},
		{"rg foo", "/", true},
		{"find . -name x", "/", true},
		{"du -sh /", "", true},
		{"du -sh /nix/store", "", true},
		{"tree -L 2 /proc", "", true},
		{"chmod -R 755 /", "", true},
		{"tar -czf out.tgz /usr", "", true},
		{"find /mnt/c -name x", "", true},
		{"find /mnt/c -xdev -name x", "", true},
		{"find /mnt -name x", "", true},
		{"ls /run/user/1000 && find /run/user/1000 -name x", "", true},
		{"cd /tmp && find / -name x", "", true},
		{"find / -name x | head", "", true},
		{"time find /", "", true},
		{"FOO=1 find /", "", true},
		{"/usr/bin/find /", "", true},
		{"'find' '/'", "", true},
		{"rsync -a /home/ host:/backup", "", true},
		{"cloc /", "", true},
		// Silent: inside the workspace.
		{"find . -name x", "", false},
		{"find internal -name x", "", false},
		{"find /home/u/ky/internal -type f", "", false},
		{"grep -rn foo .", "", false},
		{"grep -r foo /home/u/ky", "", false},
		{"grep -r -e foo -e bar internal", "", false},
		{"rg -g '*.go' foo", "", false},
		{"find . -exec grep -r foo {} +", "", false},
		{"find . -name x", "internal", false},
		// Silent: named targets outside the workspace (I-3's examples).
		{"find /etc -name '*.conf'", "", false},
		{"find /home/u/.config -name x", "", false},
		{"find /nix/store/abc-pkg -name x", "", false},
		{"find /usr/share/doc -name x", "", false},
		{"du -sh /tmp/x", "", false},
		{"find /mnt -xdev -name x", "", false},
		// Silent: unprovable roots run untouched.
		{"find $(go env GOMODCACHE) -name x", "", false},
		{`d=/; find "$d"`, "", false},
		{`find "$HOME/.config" -name x`, "", false},
		{"find ~ -name x", "", false},
		{"find /* -maxdepth 0", "", false},
		{"echo / | xargs find", "", false},
		{"(find /)", "", false},
		{"{ find /; }", "", false},
		{"sudo find /", "", false},
		// Silent: not a walk, or not that verb.
		{"grep foo /usr/share/file", "", false},
		{"ls -la /", "", false},
		{"cat /proc/cpuinfo", "", false},
		{"chmod 755 /", "", false},
		{"tar -xzf x.tgz -C /", "", false},
		{"tar -C / -czf x.tgz etc", "", false},
		{"git grep foo /", "", false},
		{`echo "find /"`, "", false},
		{"# find /", "", false},
		{"cat <<EOF\nfind /\nEOF", "", false},
		{"stat /usr/lib/very/deep/path", "", false},
	} {
		dir := anchor
		if tc.cwd != "" {
			dir = filepath.Join(anchor, tc.cwd)
			if filepath.IsAbs(tc.cwd) {
				dir = tc.cwd
			}
		}
		err := checkBashWalk(tc.command, anchor, dir)
		if (err != nil) != tc.refuse {
			t.Errorf("%q (cwd %q): refused=%v, want %v (%v)", tc.command, tc.cwd, err != nil, tc.refuse, err)
		}
		if err != nil && (!strings.Contains(err.Error(), "cwd=") || !strings.Contains(err.Error(), "search/grep with path=")) {
			t.Errorf("%q: refusal must name cwd and the scoped tools: %v", tc.command, err)
		}
	}
}

// TestBashWalkInsideAnchorOnNetworkMount pins that the workspace is always
// silent, even when the workspace itself lives on a stall-prone mount.
func TestBashWalkInsideAnchorOnNetworkMount(t *testing.T) {
	fakeMounts(t, mount{"/", "ext4"}, mount{"/net", "nfs"})
	if err := checkBashWalk("grep -rn foo .", "/net/home/u/ky", "/net/home/u/ky"); err != nil {
		t.Fatal(err)
	}
	if err := checkBashWalk("find /net/home/u/other", "/net/home/u/ky", "/net/home/u/ky"); err == nil || !strings.Contains(err.Error(), "nfs mount") {
		t.Fatalf("walk outside the workspace on nfs: %v", err)
	}
}

// TestBashWalkRefusalNamesTheRightEscape pins that the stay-on-one-filesystem
// hint appears only for a mount below the root and names the verb's own flag.
func TestBashWalkRefusalNamesTheRightEscape(t *testing.T) {
	fakeMounts(t, mount{"/", "ext4"}, mount{"/usr/lib/wsl/drivers", "9p"})
	for command, want := range map[string]string{
		"find / -name x":        "(the filesystem root): pass cwd=<a narrower directory>, name a narrower path, or use search/grep with path=<root> (bounded, and they report what they skip). This",
		"find /usr/lib -name x": "or keep the walk on one filesystem (find -xdev)",
		"du -sh /usr/lib":       "or keep the walk on one filesystem (du -x)",
		"grep -rn foo /usr/lib": "9p mount at /usr/lib/wsl/drivers, where it can hang with no timeout): pass cwd=<a narrower directory>, name a narrower path, or use search/grep with path=<root> (bounded, and they report what they skip). This",
	} {
		err := checkBashWalk(command, "/home/u/ky", "/home/u/ky")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v; want %q", command, err, want)
		}
	}
	if err := checkBashWalk("find /usr/lib -xdev -name x", "/home/u/ky", "/home/u/ky"); err != nil {
		t.Errorf("-xdev walk refused: %v", err)
	}
}

// TestBashWalkRefusalDoesNotRun pins that a refused command is never started,
// so no earlier segment of it has an effect.
func TestBashWalkRefusalDoesNotRun(t *testing.T) {
	fakeMounts(t, mount{"/", "ext4"})
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	arguments, _ := json.Marshal(map[string]string{"command": "touch " + marker + "; find / -maxdepth 0"})
	var call ToolCall
	call.Function.Name, call.Function.Arguments = "bash", string(arguments)
	out, err := RunTool(context.Background(), dir, call, nil)
	if err == nil || !strings.Contains(err.Error(), "refusing walk rooted at /") {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("refused command ran: %v", statErr)
	}
}
