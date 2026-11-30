package assembly

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/internal/harness"
)

func TestPluginStatusIsCurrentNativeStateNotHistory(t *testing.T) {
	store, err := harness.OpenStore(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	session, err := store.Create(t.TempDir(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	e, err := harness.NewEngine(store, harness.Provider{}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	var publish func(application.IntegrationStatus)
	stop, err := startPlugins(context.Background(), e, application.Execution{}, []application.Plugin{{Name: "fixture", Start: func(_ context.Context, execution application.Execution) (application.Observer, error) {
		publish = execution.ReportStatus
		return application.Observer{}, nil
	}}}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ok := false
	publish(application.IntegrationStatus{Name: "spoofed", Attached: true, Resume: "omitted", ReasonCode: "not_on_path", LastReportOK: &ok})
	ok = true // The plugin cannot mutate a published snapshot through its pointer.
	for _, path := range []string{"/v1/state", "/v2/state"} {
		w := httptest.NewRecorder()
		harness.NativeHandler(e).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		var state harness.State
		if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || len(state.Integrations) != 1 {
			t.Fatalf("%s: %s", path, w.Body.String())
		}
		s := state.Integrations[0]
		if s.Name != "fixture" || s.Resume != "omitted" || s.ReasonCode != "not_on_path" || s.LastReportOK == nil || *s.LastReportOK {
			t.Fatalf("status changed: %+v", s)
		}
	}
	snapshot := e.State()
	*snapshot.Integrations[0].LastReportOK = true
	if *e.State().Integrations[0].LastReportOK {
		t.Fatal("reader mutated current state")
	}
	publish(application.IntegrationStatus{Attached: true, Resume: "registered", LastReportOK: &ok})
	if s := e.State().Integrations; len(s) != 1 || s[0].Resume != "registered" || s[0].ReasonCode != "" {
		t.Fatalf("update accumulated stale facts: %+v", s)
	}
	history, err := store.History(session.ID)
	if err != nil || len(history) != 0 {
		t.Fatalf("status wrote history: %v, %v", history, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := harness.NewEngine(store, harness.Provider{}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	if resumed.Target.Execution == e.Target.Execution || len(resumed.State().Integrations) != 0 {
		t.Fatal("resume inherited old execution status")
	}
}

func TestPluginIsolationGapRecoveryAndOwnerCleanup(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	ready, resume, recovered, sampled := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	joined, cleaned := make(chan struct{}), make(chan struct{})
	await := func(ch <-chan struct{}) error {
		select {
		case <-ch:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var diagnostics bytes.Buffer
	// An empty config home keeps the developer's own config.yaml and
	// models.yaml (a default provider, say) out of the fixture launch.
	spec := application.Spec{Assets: asset.Options{ConfigHome: t.TempDir()}, Stdout: io.Discard, Stderr: &diagnostics, Extend: func(application.Services) (application.Extensions, error) {
		return application.Extensions{Plugins: []application.Plugin{
			{Name: "unavailable", Start: func(context.Context, application.Execution) (application.Observer, error) {
				return application.Observer{}, errors.New("fixture setup failure")
			}},
			{Name: "failed", Start: func(context.Context, application.Execution) (application.Observer, error) {
				return application.Observer{Run: func(context.Context, application.Feed) error {
					return errors.New("fixture observation failure")
				}}, nil
			}},
			{Name: "slow", Start: func(_ context.Context, execution application.Execution) (application.Observer, error) {
				return application.Observer{Run: func(ctx context.Context, feed application.Feed) error {
					defer close(joined)
					first, err := feed.Next(ctx)
					if err != nil {
						return err
					}
					if first.Snapshot == nil || first.Snapshot.Execution.Target != execution.Target {
						return errors.New("missing initial owner snapshot")
					}
					first.Snapshot.Execution.Resume.Args[0] = "mutated by observer"
					close(ready)
					select {
					case <-resume:
					case <-ctx.Done():
						return ctx.Err()
					}
					gap, err := feed.Next(ctx)
					if err != nil || gap.Gap == nil || gap.Gap.After != first.Snapshot.Through {
						return errors.New("missing gap after slow consumption")
					}
					fresh, err := feed.Next(ctx)
					if err != nil || fresh.Snapshot == nil || fresh.Snapshot.State.Title != "Fresh title" || fresh.Snapshot.Execution.Resume.Args[0] == "mutated by observer" || fresh.Snapshot.Execution.Target != execution.Target {
						return errors.New("gap did not recover detached current state")
					}
					close(recovered)
					<-ctx.Done()
					return ctx.Err()
				}, Close: func(cleanup context.Context) error {
					if cleanup.Err() != nil {
						return errors.New("cleanup inherited canceled context")
					}
					select {
					case <-joined:
						close(cleaned)
						return nil
					default:
						return errors.New("cleanup preceded observation join")
					}
				}}, nil
			}},
			{Name: "healthy", Start: func(context.Context, application.Execution) (application.Observer, error) {
				return application.Observer{Run: func(ctx context.Context, feed application.Feed) error {
					count := 0
					for {
						u, err := feed.Next(ctx)
						if err != nil {
							return err
						}
						if u.Snapshot != nil {
							count++
							if count == 4 {
								close(sampled)
							}
						}
					}
				}}, nil
			}},
		}}, nil
	}}
	client := &http.Client{Transport: herdrProvider(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")), Header: http.Header{"Content-Type": {"text/event-stream"}}}, nil
	})}
	err := Run(ctx, []string{"--store", filepath.Join(t.TempDir(), "history"), "--base-url=https://fixture.invalid/v1", "--model=fixture", "--key-env="}, spec, Frontend{Client: client, Run: func(_ context.Context, e *harness.Engine, _ string) error {
		if err := await(ready); err != nil {
			return err
		}
		if _, err := e.SetTitle(harness.TitleCommand{Caller: "test", ID: "title", Target: e.Target, Title: "Fresh title", ExpectedRevision: e.State().Session.Title.Revision}); err != nil {
			return err
		}
		if _, err := e.Execute(harness.Command{Caller: "test", ID: "message", Target: e.Target, Kind: "message", Text: "hello"}); err != nil {
			return err
		}
		if err := await(sampled); err != nil {
			return err
		}
		close(resume)
		return await(recovered)
	}})
	if err != nil {
		t.Fatalf("native work or observer recovery blocked: %v; diagnostics: %s", err, &diagnostics)
	}
	if err := await(cleaned); err != nil {
		t.Fatalf("owner cleanup failed: %v; diagnostics: %s", err, &diagnostics)
	}
	for _, want := range []string{"fixture setup failure", "fixture observation failure"} {
		if !strings.Contains(diagnostics.String(), want) {
			t.Fatalf("missing optional failure diagnostic %q: %s", want, &diagnostics)
		}
	}
}
