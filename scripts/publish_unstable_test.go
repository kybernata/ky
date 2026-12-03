package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The change gate of contrib/publish-unstable, run against a local bare
// repository for origin, so no network and no listening socket is used. A
// fake make stops the script at its first step after the gate (make check)
// and prints gatePassed, so each case shows only whether the gate let the
// build start. Needs bash and git on PATH (the nix checkPhase adds git).
const gatePassed = "GATE-PASSED"

func TestPublishUnstableGate(t *testing.T) {
	tests := []struct {
		name     string
		unstable string // "", "same", "moved", "no-source"
		force    bool
		wantExit int
		want     []string
		notWant  []string
	}{
		{name: "no branch builds", unstable: "", wantExit: 3, want: []string{"No unstable branch yet", gatePassed}},
		{name: "unchanged stops", unstable: "same", wantExit: 0, want: []string{"Unchanged since unstable-202601010000-abcdef0"}, notWant: []string{gatePassed}},
		{name: "unchanged with force builds", unstable: "same", force: true, wantExit: 3, want: []string{"building anyway", gatePassed}},
		{name: "head moved builds", unstable: "moved", wantExit: 3, want: []string{"Changed since", gatePassed}},
		{name: "foreign branch refused", unstable: "no-source", wantExit: 1, want: []string{"has no SOURCE file"}, notWant: []string{gatePassed}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			env := gitTestEnv(root)

			origin := filepath.Join(root, "origin.git")
			work := filepath.Join(root, "ky")
			git(t, env, root, "init", "-q", "--bare", "-b", "main", origin)
			git(t, env, root, "init", "-q", "-b", "main", work)
			git(t, env, work, "remote", "add", "origin", origin)
			git(t, env, work, "commit", "-q", "--allow-empty", "-m", "one")
			oldRev := git(t, env, work, "rev-parse", "HEAD")
			copyPublishUnstable(t, work)
			git(t, env, work, "add", "-A")
			git(t, env, work, "commit", "-q", "-m", "two")
			rev := git(t, env, work, "rev-parse", "HEAD")
			git(t, env, work, "push", "-q", "origin", "HEAD:refs/heads/main")

			const release = "unstable-202601010000-abcdef0"
			switch tt.unstable {
			case "same":
				pushUnstableFile(t, env, work, origin, "SOURCE", "ky "+rev+"\nversion v0.0.0\nrelease "+release+"\n")
			case "moved":
				pushUnstableFile(t, env, work, origin, "SOURCE", "ky "+oldRev+"\nversion v0.0.0\nrelease "+release+"\n")
			case "no-source":
				pushUnstableFile(t, env, work, origin, "README.md", "not ours\n")
			}

			fakeBin := filepath.Join(root, "fakebin")
			if err := os.Mkdir(fakeBin, 0o755); err != nil {
				t.Fatal(err)
			}
			writeExecutable(t, filepath.Join(fakeBin, "make"), "#!/bin/sh\necho "+gatePassed+"\nexit 3\n")
			for _, tool := range []string{"nix", "curl", "gh"} {
				writeExecutable(t, filepath.Join(fakeBin, tool), "#!/bin/sh\necho unexpected "+tool+" >&2\nexit 9\n")
			}

			args := []string{filepath.Join(work, "contrib", "publish-unstable"), "--dry-run"}
			if tt.force {
				args = append(args, "--force")
			}
			cmd := exec.Command("bash", args...)
			cmd.Dir = work
			cmd.Env = append(env, "PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			exit := 0
			if ee, ok := err.(*exec.ExitError); ok {
				exit = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if exit != tt.wantExit {
				t.Fatalf("exit %d, want %d:\n%s", exit, tt.wantExit, out)
			}
			for _, w := range tt.want {
				if !strings.Contains(string(out), w) {
					t.Errorf("output lacks %q:\n%s", w, out)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(string(out), w) {
					t.Errorf("output has %q:\n%s", w, out)
				}
			}
		})
	}
}

func gitTestEnv(root string) []string {
	return append(os.Environ(),
		"HOME="+root,
		"GIT_CONFIG_NOSYSTEM=1",
		// A forced CI run exports these; the gate cases must not inherit them.
		"KY_UNSTABLE_FORCE=", "KY_UNSTABLE_KEEP=",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
}

func git(t *testing.T, env []string, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// copyPublishUnstable puts the script and its library into the clone.
func copyPublishUnstable(t *testing.T, work string) {
	t.Helper()
	for _, rel := range []string{"publish-unstable", "lib/binary-flake.sh"} {
		body, err := os.ReadFile(filepath.Join("..", "contrib", rel))
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(work, "contrib", rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		writeExecutable(t, dst, string(body))
	}
}

// pushUnstableFile pushes a one-file root commit as origin's unstable branch.
func pushUnstableFile(t *testing.T, env []string, work, origin, name, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	blob := git(t, env, work, "hash-object", "-w", path)
	mk := exec.Command("git", "mktree")
	mk.Dir = work
	mk.Env = env
	mk.Stdin = strings.NewReader("100644 blob " + blob + "\t" + name + "\n")
	tree, err := mk.Output()
	if err != nil {
		t.Fatal(err)
	}
	commit := git(t, env, work, "commit-tree", strings.TrimSpace(string(tree)), "-m", "chore(unstable): test")
	git(t, env, work, "push", "-q", origin, commit+":refs/heads/unstable")
}
