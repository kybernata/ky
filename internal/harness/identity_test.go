package harness_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kybernata/ky/internal/harness"
)

func TestResumeCommandAddressesHistoryWithoutInvocationSecrets(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		t.Run(map[bool]string{false: "saved", true: "ephemeral"}[ephemeral], func(t *testing.T) {
			directory := filepath.Join(t.TempDir(), "history ' ; $HOME")
			s, err := harness.OpenStore(directory, ephemeral)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			session, err := s.Create(t.TempDir(), "saved-model")
			if err != nil {
				t.Fatal(err)
			}
			e, err := harness.NewEngine(s, harness.Provider{APIKey: "private-key", BaseURL: "https://private.invalid"}, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = e.Close() }()
			for _, name := range []string{"ky", "kyl", "xy", "xyl", "custom ' ; $HOME"} {
				e.Executable = "/opt/custom bin/" + name
				command := e.ResumeCommand()
				if ephemeral {
					if command != "" || e.ExitNotice(directory) != "" || e.StartNotice(directory, false) != "Session: "+session.ID+" · ephemeral; cannot resume after exit" {
						t.Fatal("ephemeral session offered a saved resume", e.StartNotice(directory, false), e.ExitNotice(directory))
					}
					continue
				}
				// Parse using the target shell, without running the executable.
				b, err := exec.Command("sh", "-c", "set -- "+command+"; printf '%s\\000' \"$@\"").Output()
				want := []string{e.Executable, "--store", directory, "--resume", session.ID}
				if err != nil || !reflect.DeepEqual(strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00"), want) {
					t.Fatalf("unsafe/wrong resume command %q: %q, %v", command, b, err)
				}
				// The notices parse to the same history under either store default.
				for _, notice := range []struct {
					defaultStore string
					want         []string
				}{
					{directory, []string{e.Executable, "--resume", session.ID}},
					{t.TempDir(), want},
				} {
					text, ok := strings.CutPrefix(e.ExitNotice(notice.defaultStore), "Resume: ")
					b, err := exec.Command("sh", "-c", "set -- "+text+"; printf '%s\\000' \"$@\"").Output()
					if !ok || err != nil || !reflect.DeepEqual(strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00"), notice.want) {
						t.Fatalf("unsafe/wrong exit notice %q: %q, %v", e.ExitNotice(notice.defaultStore), b, err)
					}
				}
			}
			records, err := s.History(session.ID)
			if err != nil || len(records) != 0 || e.State().Active {
				t.Fatal("identity display mutated history or started work", err)
			}
		})
	}
}

func TestSessionNoticesStayShortForPeople(t *testing.T) {
	directory := t.TempDir()
	s, err := harness.OpenStore(directory, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	session, err := s.Create(t.TempDir(), "saved-model")
	if err != nil {
		t.Fatal(err)
	}
	e, err := harness.NewEngine(s, harness.Provider{}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	id := session.ID

	if got := e.ExitNotice(directory); got != "Session: "+id+" · resume command unavailable" {
		t.Fatalf("missing executable: %q", got)
	}
	bin, elsewhere := t.TempDir(), t.TempDir()
	executable := filepath.Join(bin, "xyl")
	for _, path := range []string{executable, filepath.Join(elsewhere, "xyl")} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e.Executable = executable
	other := filepath.Join(t.TempDir(), "default")
	for _, c := range []struct {
		name, path, defaultStore string
		resumed                  bool
		start, exit              string
	}{
		{"on PATH", bin, directory, false, "Session: " + id, "Resume: xyl --resume " + id},
		{"resumed", bin, directory, true, "Session: " + id + " · resumed", "Resume: xyl --resume " + id},
		{"other store", bin, other, true, "Session: " + id + " · resumed · " + directory, "Resume: xyl --store " + directory + " --resume " + id},
		{"not on PATH", t.TempDir(), directory, false, "Session: " + id, "Resume: " + executable + " --resume " + id},
		{"PATH names another file", elsewhere, directory, false, "Session: " + id, "Resume: " + executable + " --resume " + id},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("PATH", c.path)
			if got := e.StartNotice(c.defaultStore, c.resumed); got != c.start {
				t.Errorf("start notice %q, want %q", got, c.start)
			}
			if got := e.ExitNotice(c.defaultStore); got != c.exit {
				t.Errorf("exit notice %q, want %q", got, c.exit)
			}
		})
	}
}
