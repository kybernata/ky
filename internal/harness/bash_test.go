package harness_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kybernata/ky/internal/harness"
)

// runBash executes one bash tool call and returns its captured output.
func runBash(t *testing.T, command string) (string, error) {
	t.Helper()
	arguments, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatalf("encode arguments: %v", err)
	}
	return harness.RunTool(context.Background(), t.TempDir(), call("bash", string(arguments)), nil)
}

// fakeInterpreter writes an executable stand-in named after program in dir. It
// reports which program was chosen and the flag the tool passed to it.
func fakeInterpreter(t *testing.T, dir, program string) {
	t.Helper()
	path := filepath.Join(dir, program)
	body := "#!/bin/sh\necho \"picked=" + program + " flag=$1\"\n"
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake %s: %v", program, err)
	}
}

func TestBashAcceptsBashOnlySyntax(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash on PATH")
	}
	// Arrays, [[ ]] and PIPESTATUS all fail under dash.
	out, err := runBash(t, `arr=(one two); [[ "${arr[1]}" == two ]] || exit 9; true | false; printf '%s %s' "${arr[1]}" "${PIPESTATUS[1]}"`)
	if err != nil {
		t.Fatalf("bash call failed: %v (output %q)", err, out)
	}
	if out != "two 1" {
		t.Fatalf("output = %q, want %q", out, "two 1")
	}
}

func TestBashPrefersBashFromPath(t *testing.T) {
	dir := t.TempDir()
	fakeInterpreter(t, dir, "bash")
	fakeInterpreter(t, dir, "sh")
	t.Setenv("PATH", dir)
	out, err := runBash(t, `printf unused`)
	if err != nil {
		t.Fatalf("bash call failed: %v (output %q)", err, out)
	}
	if out != "picked=bash flag=-c\n" {
		t.Fatalf("output = %q, want the bash stand-in run with -c", out)
	}
}

func TestBashFallsBackToShWithoutBash(t *testing.T) {
	dir := t.TempDir()
	fakeInterpreter(t, dir, "sh")
	t.Setenv("PATH", dir)
	out, err := runBash(t, `printf unused`)
	if err != nil {
		t.Fatalf("fallback call failed: %v (output %q)", err, out)
	}
	if out != "picked=sh flag=-c\n" {
		t.Fatalf("output = %q, want the sh stand-in run with -c", out)
	}
}

func TestBashReportsMissingInterpreter(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	out, err := runBash(t, `printf unused`)
	if err == nil {
		t.Fatalf("expected an error with no interpreter on PATH, got output %q", out)
	}
	if !strings.Contains(err.Error(), "no bash or sh interpreter") {
		t.Fatalf("error = %v, want a missing-interpreter report", err)
	}
}

func TestShellToolNameIsRetired(t *testing.T) {
	for _, definition := range harness.ToolDefinitions() {
		if strings.Contains(string(definition), `"name":"shell"`) {
			t.Fatalf("the retired shell tool is still advertised: %s", definition)
		}
	}
	if _, err := harness.RunTool(context.Background(), t.TempDir(), call("shell", `{"command":"printf x"}`), nil); err == nil {
		t.Fatal("calling the retired shell tool must not run a command")
	}
}
