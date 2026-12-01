package assembly

import (
	"flag"
	"net/url"
	"path/filepath"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/internal/harness"
)

// nativeResume preserves resolved invocation settings without exporting flags,
// credentials or engine objects to plugins. Consumer-specific limits stay there.
func nativeResume(e *harness.Engine, flags *flag.FlagSet) application.ResumePlan {
	plan := application.ResumePlan{Executable: e.Executable, Directory: e.Session.Directory}
	if e.Store.Ephemeral {
		plan.Unavailable = "ephemeral history"
		return plan
	}
	endpoint, err := url.Parse(flags.Lookup("base-url").Value.String())
	if err != nil || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		plan.Unavailable = "endpoint cannot be saved as credential-free resume metadata"
		return plan
	}
	directory, err := filepath.Abs(e.Store.Directory)
	if err != nil {
		plan.Unavailable = "history directory is unavailable"
		return plan
	}
	plan.Args = []string{"--store=" + directory, "--resume=" + e.Target.Conversation}
	for _, name := range []string{"provider", "base-url", "model", "key-env", "max-output", "messaging-port", "system-prompt", "context-window", "auto-compact", "compact-reserve", "compact-recent", "compact-output", "headless", "plain", "herdr", "terminal-status"} {
		if f := flags.Lookup(name); f != nil {
			// Automatic detection needs no activation argument. Preserve explicit
			// opt-out for old callers that already used --herdr=false.
			if name == "herdr" && f.Value.String() == "true" {
				continue
			}
			if name == "terminal-status" && f.Value.String() == "true" {
				continue // Preserve only the explicit opt-out from the default.
			}
			value := f.Value.String()
			if name == "messaging-port" && value != "" {
				value, err = filepath.Abs(value)
				if err != nil {
					plan.Args = nil
					plan.Unavailable = "messaging port path is unavailable"
					return plan
				}
			}
			plan.Args = append(plan.Args, "--"+name+"="+value)
		}
	}
	return plan
}
