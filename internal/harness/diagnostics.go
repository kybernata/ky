package harness

import (
	"context"
	"log"
	"runtime/debug"
	"strings"
	"time"
)

// ProviderDiagnostic is bounded attempt evidence, not permission to execute a
// partial response. Frames are scrubbed SSE data, not wire-exact or share-safe.
type ProviderDiagnostic struct {
	Model         string   `json:"model"`
	MaxTokens     int      `json:"max_tokens"`
	RequestHash   string   `json:"request_sha256,omitempty"`
	HTTPStatus    int      `json:"http_status,omitempty"`
	HTTPAttempts  int      `json:"http_attempts"`
	UsageFallback bool     `json:"usage_fallback"`
	FinishReason  string   `json:"finish_reason"`
	ToolCount     int      `json:"tool_count"`
	ToolDeltas    int      `json:"tool_deltas"`
	Done          bool     `json:"done"`
	EOF           bool     `json:"eof"`
	FrameCount    int      `json:"frame_count"`
	Frames        []string `json:"frames,omitempty"`
	Dropped       int      `json:"dropped_frames"`
	Truncated     bool     `json:"frame_truncated"`
	Error         string   `json:"error,omitempty"`
	Usage         *Usage   `json:"usage,omitempty"`
}

func (d *ProviderDiagnostic) capture(frame string) {
	const frameLimit = 2048
	d.FrameCount++
	if len(frame) > frameLimit {
		frame = strings.ToValidUTF8(frame[:frameLimit], "")
		d.Truncated = true
	}
	if len(d.Frames) == 16 {
		d.Frames = d.Frames[1:]
		d.Dropped++
	}
	d.Frames = append(d.Frames, frame)
}

func (p Provider) scrubDiagnostic(text string) string {
	for _, secret := range []string{p.APIKey, p.SessionID} {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	text = diagnosticURL.ReplaceAllString(text, "[URL withheld]")
	return diagnosticCredential.ReplaceAllString(text, "[credential withheld]")
}

// complete captures every work/summary attempt independently. A diagnostic
// storage failure never authorizes retry or prevents an otherwise valid answer.
func (e *Engine) complete(ctx context.Context, p Provider, run, purpose string, messages []Message, progress func(DeltaKind, string)) (Message, error) {
	id := ID()
	build := map[string]string{}
	if info, ok := debug.ReadBuildInfo(); ok {
		build["go"], build["module"], build["version"] = info.GoVersion, info.Main.Path, info.Main.Version
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" || setting.Key == "vcs.modified" {
				build[setting.Key] = setting.Value
			}
		}
	}
	var through int64
	err := e.Store.db.QueryRow("SELECT COALESCE(MAX(sequence),0) FROM records WHERE session=?", e.Session.ID).Scan(&through)
	if err == nil {
		err = e.Store.Append(e.Session.ID, run, "provider_request", map[string]any{
			"attempt_id": id, "purpose": purpose, "source_through": through,
			"provider": p.Name, "api": "openai-chat-completions",
			"created": time.Now().UTC().Format(time.RFC3339Nano), "model": p.Model,
			"client": p.UserAgent, "message_count": len(messages),
			"max_tokens": p.MaxTokens,
			"build":      build,
		})
	}
	if err != nil {
		log.Printf("provider diagnostic request capture failed: %v", err)
	}
	answer, completeErr := p.Complete(ctx, messages, progress)
	if err := e.Store.Append(e.Session.ID, run, "provider_response", struct {
		AttemptID string `json:"attempt_id"`
		Purpose   string `json:"purpose"`
		Created   string `json:"created"`
		*ProviderDiagnostic
	}{id, purpose, time.Now().UTC().Format(time.RFC3339Nano), answer.Diagnostic}); err != nil {
		log.Printf("provider diagnostic response capture failed: %v", err)
	}
	return answer, completeErr
}
