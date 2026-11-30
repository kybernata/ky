// Package herdr reports one owned Ky execution to its inherited Herdr pane.
// It observes public application facts and has no submission or tool authority.
package herdr

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/kybernata/ky/application"
)

// Plugin automatically attaches only inside a complete inherited Herdr context.
// Outside it, Start returns no observer and the host starts no sampling timer.
func Plugin() application.Plugin {
	return plugin((*exec.Cmd).Run)
}

func plugin(run func(*exec.Cmd) error) application.Plugin {
	return application.Plugin{Name: "herdr", Start: func(_ context.Context, execution application.Execution) (application.Observer, error) {
		bin, pane, socket := os.Getenv("HERDR_BIN_PATH"), os.Getenv("HERDR_PANE_ID"), os.Getenv("HERDR_SOCKET_PATH")
		if os.Getenv("HERDR_ENV") != "1" || bin == "" || pane == "" || socket == "" {
			return application.Observer{}, nil
		}
		// An incompatible recipe is omitted without a terminal diagnostic; presence
		// and metadata still report. Herdr validates the whole report-agent call,
		// so sending a recipe it rejects would also drop presence.
		resume, code, reason := resumeArgv(execution.Resume)
		status := application.IntegrationStatus{Attached: true, Resume: "pending", ReasonCode: code, Reason: reason}
		if len(resume) == 0 {
			status.Resume = "omitted"
		}
		b := &bridge{bin: bin, pane: pane, source: "ky:" + execution.Target.Execution, agent: execution.Application, resume: resume, target: execution.Target, env: os.Environ(), status: status, publish: execution.ReportStatus, run: run}
		b.publishStatus()
		return application.Observer{Run: b.observe, Close: func(ctx context.Context) error {
			// The host joins observation before this call. Loss of the feed alone
			// never releases presence or deletes the saved restart recipe.
			b.report(ctx, "release-agent")
			return nil
		}}, nil
	}}
}

type bridge struct {
	bin, pane, source, agent string
	env                      []string
	resume                   []string
	target                   application.Target
	seq                      int64
	status                   application.IntegrationStatus
	publish                  func(application.IntegrationStatus)
	run                      func(*exec.Cmd) error
}

func (b *bridge) publishStatus() {
	if b.publish != nil {
		b.publish(b.status)
	}
}

func (b *bridge) report(parent context.Context, command string, options ...string) bool {
	b.seq++
	args := []string{"pane", command, b.pane, "--source", b.source, "--agent", b.agent}
	if command != "report-metadata" {
		args = append(args, "--seq", strconv.FormatInt(b.seq, 10))
	}
	args = append(args, options...)
	call, stop := context.WithTimeout(parent, 300*time.Millisecond)
	defer stop()
	cmd := exec.CommandContext(call, b.bin, args...)
	cmd.Env = b.env         // Pin the inherited socket context as well as binary/pane.
	ok := b.run(cmd) == nil // Never forward raw Herdr output.
	b.status.LastReportOK = &ok
	if command == "report-agent" && ok && len(b.resume) > 0 {
		b.status.Resume = "registered"
	}
	b.publishStatus()
	return ok
}

func (b *bridge) observe(ctx context.Context, feed application.Feed) error {
	var last, lastMetadata string
	var refreshed, metadataRefreshed time.Time
	for {
		update, err := feed.Next(ctx)
		if err != nil {
			return err
		}
		if update.Gap != nil {
			continue // The following fresh snapshot repairs current presentation.
		}
		if update.Snapshot == nil || update.Snapshot.Execution.Target != b.target {
			return errors.New("herdr observation target changed or snapshot missing")
		}
		snapshot := update.Snapshot.State
		state := "idle"
		if snapshot.Active || snapshot.CompactionActive {
			state = "working"
		}
		if state != last || time.Since(refreshed) >= 5*time.Second {
			options := []string{"--state", state}
			if len(b.resume) > 0 {
				options = append(options, "--")
				options = append(options, b.resume...)
			}
			if b.report(ctx, "report-agent", options...) {
				last, refreshed = state, time.Now()
			}
		}
		title := snapshot.Title
		if title == "" {
			conversation := b.target.Conversation
			title = b.agent + " · " + conversation[:min(8, len(conversation))]
		}
		activity := snapshot.Phase
		switch {
		case snapshot.CompactionActive:
			activity = "compacting"
		case snapshot.Held:
			activity = "held"
		case !snapshot.Active && snapshot.HasLastError:
			activity = "error"
		case activity == "":
			activity = state
		}
		metadata := []string{
			"--applies-to-source", b.source, "--title", title, "--ttl-ms", "10000",
			"--token", "ky_title=" + title, "--token", "ky_model=" + snapshot.Model, "--token", "ky_activity=" + activity,
		}
		if snapshot.Provider != "" {
			metadata = append(metadata, "--token", "ky_provider="+snapshot.Provider)
		}
		key := snapshot.TitleRevision + strings.Join(metadata, "\x00")
		if key != lastMetadata || time.Since(metadataRefreshed) >= 5*time.Second {
			if b.report(ctx, "report-metadata", metadata...) {
				lastMetadata, metadataRefreshed = key, time.Now()
			}
		}
	}
}

func resumeArgv(plan application.ResumePlan) ([]string, string, string) {
	if plan.Unavailable == "ephemeral history" {
		return nil, "ephemeral_history", plan.Unavailable
	}
	if plan.Unavailable != "" {
		return nil, "resume_unavailable", plan.Unavailable
	}
	command := filepath.Base(plan.Executable)
	resolved, err := exec.LookPath(command)
	if err != nil {
		return nil, "not_on_path", "invoked executable must also be available on PATH: " + plan.Executable
	}
	want, err := os.Stat(plan.Executable)
	if err != nil {
		return nil, "executable_unavailable", "invoked executable is unavailable: " + plan.Executable
	}
	got, err := os.Stat(resolved)
	if err != nil || !os.SameFile(want, got) {
		return nil, "executable_mismatch", "PATH resolves the invoked name to a different executable: " + plan.Executable
	}
	argv := append([]string{command}, plan.Args...)
	bytes := 0
	for i, arg := range argv {
		bytes += len(arg)
		if strings.ContainsRune(arg, '\'') || strings.ContainsFunc(arg, unicode.IsControl) {
			return nil, "unsupported_argument", "resume arguments cannot contain apostrophes or control characters (Herdr limitation)"
		}
		if i == 0 && (strings.HasPrefix(arg, "-") || strings.ContainsFunc(arg, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' && r != '.'
		})) {
			return nil, "unsupported_executable", "resume executable name is not plain (Herdr limitation)"
		}
	}
	if len(argv) > 64 || bytes > 8192 {
		return nil, "argument_limits", "resume command exceeds Herdr's argument limits"
	}
	return argv, "", ""
}
