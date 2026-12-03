package scripts

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type installerCase struct {
	name      string
	goos      string
	goarch    string
	version   string
	platform  string
	badSum    string // asset whose SHA256SUMS entry is corrupted
	noEntry   string // asset whose SHA256SUMS entry is missing
	decoys    bool   // add near-miss lines (.bak, prefixed) for every asset
	noSums    bool   // SHA256SUMS answers 404
	preexist  bool
	wantError string // substring expected in the output when failing
}

// The installer runs under /bin/sh against a fake curl and a fake uname, so
// no network is used. the test needs /bin/sh and
// coreutils, plus sha256sum on PATH; it has no build tag and no skip. Every
// case runs twice: once with sha256sum, once with a PATH that has only a fake
// shasum, which pins the macOS verification branch.
func TestReleaseInstaller(t *testing.T) {
	const supported = "(supported: Linux amd64 and macOS arm64). To build from source"
	tests := []installerCase{
		{name: "latest linux amd64", goos: "Linux", goarch: "x86_64", platform: "linux-amd64"},
		{name: "pinned darwin arm64", goos: "Darwin", goarch: "arm64", version: "v1.2.3", platform: "darwin-arm64"},
		{name: "ky mismatch installs nothing", goos: "Linux", goarch: "x86_64", platform: "linux-amd64", badSum: "ky-linux-amd64", wantError: "checksum verification failed for ky-linux-amd64"},
		{name: "kyl mismatch installs nothing", goos: "Linux", goarch: "x86_64", platform: "linux-amd64", badSum: "kyl-linux-amd64", wantError: "checksum verification failed for kyl-linux-amd64"},
		{name: "mismatch preserves existing binaries", goos: "Linux", goarch: "x86_64", platform: "linux-amd64", badSum: "kyl-linux-amd64", preexist: true, wantError: "checksum verification failed"},
		{name: "missing entry fails closed", goos: "Darwin", goarch: "arm64", platform: "darwin-arm64", noEntry: "kyl-darwin-arm64", wantError: "SHA256SUMS has no entry for kyl-darwin-arm64"},
		{name: "decoy lines are not an entry", goos: "Linux", goarch: "x86_64", platform: "linux-amd64", noEntry: "ky-linux-amd64", decoys: true, wantError: "SHA256SUMS has no entry for ky-linux-amd64"},
		{name: "SHA256SUMS 404", goos: "Linux", goarch: "x86_64", platform: "linux-amd64", noSums: true, wantError: "download failed for SHA256SUMS"},
		{name: "version with path", goos: "Linux", goarch: "x86_64", version: "../../other/project/releases/download/v1.0.0", wantError: "KY_VERSION must be a release tag"},
		{name: "version without v", goos: "Linux", goarch: "x86_64", version: "0.0.0", wantError: "KY_VERSION must be a release tag"},
		{name: "version incomplete", goos: "Linux", goarch: "x86_64", version: "v1.2", wantError: "KY_VERSION must be a release tag"},
		{name: "aarch64 linux unsupported", goos: "Linux", goarch: "aarch64", wantError: supported},
		{name: "x86_64 macOS unsupported", goos: "Darwin", goarch: "x86_64", wantError: supported},
		{name: "unsupported platform stops before network", goos: "FreeBSD", goarch: "amd64", wantError: "To build from source"},
		{name: "windows points to source", goos: "MINGW64_NT-10.0", goarch: "x86_64", wantError: "To build from source"},
	}
	for _, mode := range []string{"sha256sum", "shasum"} {
		for _, tt := range tests {
			t.Run(mode+"/"+tt.name, func(t *testing.T) {
				runInstaller(t, tt, mode == "shasum")
			})
		}
	}
}

// A truncated `curl | sh` download must run nothing.
func TestReleaseInstallerTruncated(t *testing.T) {
	root := t.TempDir()
	full, err := os.ReadFile(installerPath())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(full), "\n")
	for _, keep := range []int{len(lines) / 4, len(lines) / 2, len(lines) - 3} {
		script := filepath.Join(root, "truncated.sh")
		if err := os.WriteFile(script, []byte(strings.Join(lines[:keep], "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		installDir := filepath.Join(root, fmt.Sprintf("install%d", keep))
		cmd := exec.Command("/bin/sh", script)
		cmd.Env = append(os.Environ(), "KY_INSTALL_DIR="+installDir, "KY_BASE_URL=https://github.example.invalid/example/ky")
		out, err := cmd.CombinedOutput()
		if err == nil && keep != len(lines)-3 {
			t.Fatalf("keep=%d: truncated script succeeded: %s", keep, out)
		}
		if strings.Contains(string(out), "Downloading") {
			t.Fatalf("keep=%d: truncated script began work: %s", keep, out)
		}
		if _, statErr := os.Stat(installDir); !os.IsNotExist(statErr) {
			t.Fatalf("keep=%d: truncated script touched the install dir", keep)
		}
	}
}

func installerPath() string {
	// go test runs in the package directory. runtime.Caller would return a
	// module path, not a file path, under -trimpath (the nix checkPhase).
	path, err := filepath.Abs("install.sh")
	if err != nil {
		panic(err)
	}
	return path
}

func runInstaller(t *testing.T, tt installerCase, useShasum bool) {
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	fixtureDir := filepath.Join(root, "fixtures")
	tmpDir := filepath.Join(root, "tmp")
	installDir := filepath.Join(root, "install")
	for _, dir := range []string{binDir, fixtureDir, tmpDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var assets []string
	contents := map[string][]byte{}
	if tt.platform != "" {
		assets = []string{"ky-" + tt.platform, "kyl-" + tt.platform}
		var checksums strings.Builder
		for _, a := range assets {
			// A runnable stand-in, so the installer's version line is observable.
			contents[a] = []byte("#!/bin/sh\necho 'ky dev (commit fixture " + a + ")'\n")
			if err := os.WriteFile(filepath.Join(fixtureDir, a), contents[a], 0o644); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(contents[a])
			good := fmt.Sprintf("%x", sum)
			if tt.decoys {
				fmt.Fprintf(&checksums, "%s  %s.bak\n%s  x-%s\n", good, a, good, a)
			}
			if a == tt.badSum {
				sum[0] ^= 0xff
			}
			if a != tt.noEntry {
				fmt.Fprintf(&checksums, "%x  %s\n", sum, a)
			}
		}
		if !tt.noSums {
			if err := os.WriteFile(filepath.Join(fixtureDir, "SHA256SUMS"), []byte(checksums.String()), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	logPath := filepath.Join(root, "curl.log")
	writeExecutable(t, filepath.Join(binDir, "curl"), `#!/bin/sh
set -eu
url=$2
out=$4
printf '%s\n' "$url" >> "$CURL_LOG"
name=${url##*/}
[ -f "$FIXTURE_DIR/$name" ] || exit 22
cp "$FIXTURE_DIR/$name" "$out"
`)
	writeExecutable(t, filepath.Join(binDir, "uname"), `#!/bin/sh
case "${1:-}" in
-s) printf '%s\n' "$FAKE_UNAME_S" ;;
-m) printf '%s\n' "$FAKE_UNAME_M" ;;
*) exit 2 ;;
esac
`)

	path := binDir + ":" + os.Getenv("PATH")
	if useShasum {
		// A PATH with only the tools the installer uses, and no sha256sum.
		toolDir := filepath.Join(root, "tools")
		if err := os.MkdirAll(toolDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{"sh", "mktemp", "cp", "mv", "chmod", "rm", "mkdir", "grep", "sed", "cat", "dirname", "basename"} {
			found, err := exec.LookPath(tool)
			if err != nil {
				continue
			}
			if err := os.Symlink(found, filepath.Join(toolDir, tool)); err != nil {
				t.Fatal(err)
			}
		}
		sha256sum, err := exec.LookPath("sha256sum")
		if err != nil {
			t.Skip("sha256sum not available to back the fake shasum")
		}
		writeExecutable(t, filepath.Join(binDir, "shasum"), `#!/bin/sh
[ "$*" = "-a 256 -c -" ] || { echo "fake shasum: unexpected arguments: $*" >&2; exit 2; }
exec `+sha256sum+` -c -
`)
		path = binDir + ":" + toolDir
	}

	if tt.preexist {
		if err := os.MkdirAll(installDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, n := range []string{"ky", "kyl"} {
			if err := os.WriteFile(filepath.Join(installDir, n), []byte("old "+n), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}

	cmd := exec.Command("/bin/sh", installerPath())
	cmd.Env = append(os.Environ(),
		"PATH="+path,
		"CURL_LOG="+logPath,
		"FIXTURE_DIR="+fixtureDir,
		"TMPDIR="+tmpDir,
		"KY_INSTALL_DIR="+installDir,
		"KY_BASE_URL=https://github.com/example/ky/",
		"KY_VERSION="+tt.version,
		"FAKE_UNAME_S="+tt.goos,
		"FAKE_UNAME_M="+tt.goarch,
	)
	output, err := cmd.CombinedOutput()
	if tt.wantError != "" {
		if err == nil {
			t.Fatalf("expected failure, got success: %s", output)
		}
		if !strings.Contains(string(output), tt.wantError) {
			t.Fatalf("output lacks %q: %s", tt.wantError, output)
		}
	} else if err != nil {
		t.Fatalf("installer failed: %v\n%s", err, output)
	}

	// Downloads: both binaries then SHA256SUMS, on the right path shape;
	// nothing at all for an unsupported platform or a bad version.
	base := "https://github.com/example/ky"
	var wantURLs []string
	if tt.platform != "" {
		prefix := base + "/releases/latest/download"
		if tt.version != "" {
			prefix = base + "/releases/download/" + tt.version
		}
		for _, a := range assets {
			wantURLs = append(wantURLs, prefix+"/"+a)
		}
		wantURLs = append(wantURLs, prefix+"/SHA256SUMS")
	}
	gotLog, err := os.ReadFile(logPath)
	if err != nil && len(wantURLs) > 0 {
		t.Fatal(err)
	}
	if got := strings.Fields(string(gotLog)); strings.Join(got, "\n") != strings.Join(wantURLs, "\n") {
		t.Fatalf("curl URLs = %v, want ordered %v", got, wantURLs)
	}

	for i, name := range []string{"ky", "kyl"} {
		destination := filepath.Join(installDir, name)
		installed, readErr := os.ReadFile(destination)
		switch {
		case tt.wantError != "" && tt.preexist:
			if readErr != nil || string(installed) != "old "+name {
				t.Fatalf("failure changed existing %s: bytes=%q err=%v", name, installed, readErr)
			}
		case tt.wantError != "":
			if !os.IsNotExist(readErr) {
				t.Fatalf("failure created %s: bytes=%q err=%v", name, installed, readErr)
			}
		default:
			if readErr != nil || string(installed) != string(contents[assets[i]]) {
				t.Fatalf("installed %s bytes=%q err=%v", name, installed, readErr)
			}
			info, err := os.Stat(destination)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o755 {
				t.Fatalf("%s mode = %v, want 0755", name, info.Mode().Perm())
			}
		}
	}
	if tt.wantError == "" {
		out := string(output)
		if !strings.Contains(out, "ky dev (commit fixture ky-"+tt.platform+")") {
			t.Fatalf("output lacks the installed version line: %s", out)
		}
		if !strings.Contains(out, "Installed ky and kyl to "+installDir) {
			t.Fatalf("output lacks the absolute install dir: %s", out)
		}
		if !strings.Contains(out, installDir+" is not on your PATH") {
			t.Fatalf("output lacks the PATH note: %s", out)
		}
	}

	for _, dir := range []string{tmpDir, installDir} {
		entries, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "ky-install.") || strings.HasPrefix(entry.Name(), ".ky.") || strings.HasPrefix(entry.Name(), ".kyl.") {
				t.Errorf("temporary installer file remains: %s/%s", dir, entry.Name())
			}
		}
	}
}

func writeExecutable(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o755); err != nil {
		t.Fatal(err)
	}
}
