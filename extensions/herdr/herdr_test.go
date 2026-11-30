package herdr

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/kybernata/ky/application"
)

func TestIncompleteEnvironmentReturnsNoObserver(t *testing.T) {
	for _, missing := range []string{"HERDR_ENV", "HERDR_BIN_PATH", "HERDR_SOCKET_PATH", "HERDR_PANE_ID"} {
		t.Run(missing, func(t *testing.T) {
			for _, key := range []string{"HERDR_ENV", "HERDR_BIN_PATH", "HERDR_SOCKET_PATH", "HERDR_PANE_ID"} {
				t.Setenv(key, "1")
			}
			t.Setenv(missing, "")
			o, err := Plugin().Start(context.Background(), application.Execution{ReportStatus: func(application.IntegrationStatus) { t.Fatal("detached plugin published status") }})
			if err != nil || o.Run != nil || o.Close != nil {
				t.Fatalf("incomplete environment acquired an observer: %+v, %v", o, err)
			}
		})
	}
}

type oneSnapshot struct{ snapshot *application.Snapshot }

func (f *oneSnapshot) Next(context.Context) (application.Update, error) {
	if f.snapshot == nil {
		return application.Update{}, io.EOF
	}
	s := f.snapshot
	f.snapshot = nil
	return application.Update{Snapshot: s}, nil
}

func TestCurrentStatusDistinguishesRecipeFromReport(t *testing.T) {
	for _, tc := range []struct {
		name, resume, reason       string
		reportFails, metadataFails bool
	}{
		{name: "registered", resume: "registered"},
		{name: "report failed", resume: "pending", reportFails: true},
		{name: "metadata failed", resume: "registered", metadataFails: true},
		{name: "not on PATH", resume: "omitted", reason: "not_on_path"},
		{name: "different executable", resume: "omitted", reason: "executable_mismatch"},
		{name: "ephemeral", resume: "omitted", reason: "ephemeral_history"},
		{name: "argument", resume: "omitted", reason: "unsupported_argument"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			executable := filepath.Join(dir, "kyl")
			if err := os.WriteFile(executable, []byte("fixture"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			t.Setenv("HERDR_ENV", "1")
			t.Setenv("HERDR_BIN_PATH", "/fixture/herdr")
			t.Setenv("HERDR_PANE_ID", "fixture-pane")
			t.Setenv("HERDR_SOCKET_PATH", "/fixture/socket-not-opened")
			plan := application.ResumePlan{Executable: executable, Args: []string{"--resume=fixture"}}
			switch tc.reason {
			case "not_on_path":
				t.Setenv("PATH", t.TempDir())
			case "executable_mismatch":
				other := filepath.Join(t.TempDir(), "kyl")
				if err := os.WriteFile(other, []byte("different"), 0o700); err != nil {
					t.Fatal(err)
				}
				plan.Executable = other
			case "ephemeral_history":
				plan.Unavailable = "ephemeral history"
			case "unsupported_argument":
				plan.Args = []string{"--store=apostrophe's"}
			}
			var statuses []application.IntegrationStatus
			execution := application.Execution{Target: application.Target{Execution: "fixture"}, Resume: plan, ReportStatus: func(s application.IntegrationStatus) { statuses = append(statuses, s) }}
			p := plugin(func(cmd *exec.Cmd) error {
				if cmd.Args[2] == "report-agent" && slices.Contains(cmd.Args, "--") != (tc.reason == "") {
					t.Error("recipe included despite omission, or missing despite eligibility")
				}
				if tc.reportFails || tc.metadataFails && cmd.Args[2] == "report-metadata" {
					return errors.New("fixture rejection")
				}
				return nil
			})
			o, err := p.Start(context.Background(), execution)
			if err != nil {
				t.Fatal(err)
			}
			if len(statuses) != 1 || !statuses[0].Attached || statuses[0].LastReportOK != nil {
				t.Fatalf("initial snapshot: %+v", statuses)
			}
			initialResume := "pending"
			if tc.reason != "" {
				initialResume = "omitted"
			}
			if statuses[0].Resume != initialResume {
				t.Fatalf("unattempted recipe claimed registered: %+v", statuses[0])
			}
			if err := o.Run(context.Background(), &oneSnapshot{snapshot: &application.Snapshot{Execution: execution}}); !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			last := statuses[len(statuses)-1]
			expectOK := !tc.reportFails && !tc.metadataFails
			if last.Resume != tc.resume || last.ReasonCode != tc.reason || last.LastReportOK == nil || *last.LastReportOK != expectOK {
				t.Fatalf("current status: %+v", last)
			}
			if tc.reason != "" && last.Reason == "" {
				t.Fatal("omission has no readable explanation")
			}
		})
	}
}
