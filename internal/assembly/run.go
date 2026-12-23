// Package assembly owns the shared application lifecycle, not its presentation.
package assembly

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/template"

	"golang.org/x/term"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/assets"
	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/extension"
	"github.com/kybernata/ky/internal/harness"
	"github.com/kybernata/ky/internal/mcp"
)

// Frontend selects internal presentation and its invocation-specific flags.
type Frontend struct {
	// Kind is "full" or "lean": how this frontend's binary appears in the
	// application registry. Empty records no registry entry.
	Kind          string
	Run           func(context.Context, *harness.Engine, string) error
	Flags         func(*flag.FlagSet)
	RequireNative func() bool
	Client        *http.Client
	Plugins       []application.Plugin
}

// Run assembles one execution, or performs an offline help/history operation.
func Run(ctx context.Context, args []string, spec application.Spec, frontend Frontend) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if spec.Assets.Name == "" {
		spec.Assets.Name = "ky"
	}
	if spec.Assets.Embedded == nil {
		spec.Assets.Embedded = []asset.Layer{{Name: "ky", FS: assets.FS}}
	}
	name := spec.Assets.Name
	prefix := strings.ToUpper(name) + "_"
	out, stderr := spec.Stdout, spec.Stderr
	if out == nil {
		out = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	faint := styled(stderr)
	stderr = &diagnosticWriter{w: stderr}
	if len(args) > 0 && args[0] == "cleanup-runtime" {
		return cleanupRuntime(ctx, args[1:], out, stderr)
	}
	if len(args) > 0 && args[0] == "paths" {
		return describePaths(args[1:], spec.Assets, frontend.Kind, out, stderr)
	}
	if len(args) > 0 && args[0] == "retained-history" {
		return retainedHistory(ctx, args[1:], os.Stdin, out, stderr)
	}
	if len(args) > 0 && args[0] == "mcp" {
		ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		resolver, err := asset.New(spec.Assets)
		if err != nil {
			return err
		}
		cfg, err := config.Load(resolver)
		if err != nil {
			return err
		}
		integrations, err := cfg.Integrations()
		if err != nil {
			return err
		}
		return mcp.Operate(ctx, integrations.MCP, name, args[1:], out)
	}
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "Usage: %s [flags]\n       %s debug-recent-errors [flags] (offline JSON export)\n       %s cleanup-runtime --directory <absolute-dir> [--after <next>] (offline discovery maintenance)\n       %s retained-history --store <absolute-dir> [--conversation <id>] (read-only saved history)\n", name, name, name, name)
		_, _ = fmt.Fprintf(stderr, "       %s mcp status [server] | mcp login <server> | mcp logout <server> (operator OAuth lifecycle)\n", name)
		_, _ = fmt.Fprintf(stderr, "       %s paths --json (offline self-description: config, state and version)\n", name)
		flags.PrintDefaults()
	}
	root, err := stateHome()
	if err != nil {
		return err
	}
	if len(args) > 0 && args[0] == "debug-recent-errors" {
		return debugRecentErrors(ctx, args[1:], filepath.Join(root, name), out, stderr)
	}
	defaultStore := filepath.Join(root, name)
	storeDir := flags.String("store", defaultStore, "history directory")
	ephemeral := flags.Bool("ephemeral", false, "keep history and receipts only in memory")
	resume := flags.String("resume", "", "reopen a saved conversation by ID; does not submit")
	list := flags.Bool("list", false, "list saved conversations as JSON; no model call")
	history := flags.String("history", "", "read a saved conversation's records as JSON; no model call")
	listModels := flags.Bool("list-models", false, "list configured provider/model definitions as JSON; offline, no history store")
	printExample := flags.Bool("print-models-example", false, "print a commented models.yaml starting catalog and exit; offline, no keys, no history store")
	explainConfig := flags.Bool("explain-config", false, "print redacted effective file configuration with provenance; offline, no history store")
	herdr := flags.Bool("herdr", true, "legacy Herdr switch; automatic in Herdr, false disables reporting")
	terminalStatus := flags.Bool("terminal-status", true, "emit OSC 7501 program status on foreground terminal output; false disables (not headless or redirected output)")
	provider := flags.String("provider", os.Getenv(prefix+"PROVIDER"), "provider key in models.yaml; empty selects a direct connection")
	base := flags.String("base-url", os.Getenv(prefix+"BASE_URL"), "OpenAI-compatible API prefix, e.g. https://host/v1")
	model := flags.String("model", os.Getenv(prefix+"MODEL"), "gateway model ID")
	keyEnv := flags.String("key-env", "", "name of API-key environment variable; empty permits keyless local inference")
	maxOutput := flags.Int("max-output", 0, "provider max_tokens; zero uses provider default")
	port := flags.String("messaging-port", os.Getenv(prefix+"MESSAGING_PORT"), "optional generic messaging Unix socket; empty keeps native Ky peers")
	systemPrompt := flags.String("system-prompt", "", "system template asset name")
	contextWindow := flags.Int("context-window", 0, "selected model's context window in tokens; zero reports automatic sizing unavailable")
	autoCompact := flags.Bool("auto-compact", true, "compact older model input automatically when a context window is known")
	compactReserve := flags.Int("compact-reserve", 0, "reply headroom in tokens; zero reserves 20% of the window, at least max-output")
	compactRecent := flags.Int("compact-recent", 0, "recent input target in estimated tokens; zero targets 25% of a known window")
	compactOutput := flags.Int("compact-output", 0, "summary response max_tokens; zero uses min(8192, 10% of a known window)")
	if frontend.Flags != nil {
		frontend.Flags(flags)
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional argument; use --help")
	}
	if *ephemeral && (*resume != "" || *list || *history != "") {
		return errors.New("saved conversation operations cannot use --ephemeral")
	}
	if *explainConfig {
		resolver, err := asset.New(spec.Assets)
		if err != nil {
			return err
		}
		cfg, err := config.Load(resolver)
		if err != nil {
			return err
		}
		if _, err := cfg.Settings(); err != nil {
			return err
		}
		return cfg.Explain(out)
	}
	if *listModels {
		resolver, err := asset.New(spec.Assets)
		if err != nil {
			return err
		}
		models, err := config.LoadModels(resolver)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(models.List())
	}
	if *printExample {
		resolver, err := asset.New(spec.Assets)
		if err != nil {
			return err
		}
		// The example is documentation an application ships, not configuration, so it
		// resolves through the installed and embedded layers only: a brand's annotated
		// file and a deployment's share drop-in both outrank the generic one, while a
		// file in someone's configuration tree cannot change what is printed. It is
		// written out to be copied and is never loaded: the catalog itself still has no
		// merge, no alias and no preset layer, and an example that silently defined
		// something would be exactly the fallback this project declines to offer.
		a, err := resolver.ReadDefault("examples/models.yaml")
		if err != nil {
			return fmt.Errorf("%s ships no models.yaml example; see engineering/specs/provider-models.md", name)
		}
		if _, err := out.Write(a.Bytes); err != nil {
			return err
		}
		return nil
	}
	s, err := harness.OpenStore(*storeDir, *ephemeral)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, s.Close()) }()
	if *list {
		v, err := s.Sessions()
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(v)
	}
	if *history != "" {
		if _, err := s.Session(*history); err != nil {
			return err
		}
		v, err := s.History(*history)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(v)
	}
	resolver, err := asset.New(spec.Assets)
	if err != nil {
		return err
	}
	cfg, err := config.Load(resolver)
	if err != nil {
		return err
	}
	settings, err := cfg.Settings()
	if err != nil {
		return err
	}
	// Only a normal run reaches this point: every offline flag and subcommand
	// has returned above, so they stay free of registry writes.
	if frontend.Kind != "" {
		self := registryBinary{Path: invokedExecutable(), Frontend: frontend.Kind}
		if err := recordApplication(filepath.Join(root, asset.ReservedName), describeApplication(name, resolver, root), self); err != nil {
			if _, err := fmt.Fprintf(stderr, "%s: application registry: %v\n", name, err); err != nil {
				return err
			}
		}
	}
	visited := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { visited[f.Name] = true })
	if !visited["base-url"] && *base == "" {
		*base = settings.BaseURL
	}
	if !visited["model"] && *model == "" && *resume == "" {
		*model = settings.Model
	}
	if !visited["key-env"] {
		*keyEnv = settings.KeyEnv
	}
	if !visited["max-output"] {
		*maxOutput = settings.MaxOutput
	}
	if !visited["messaging-port"] && *port == "" {
		*port = settings.MessagingPort
	}
	if !visited["system-prompt"] {
		*systemPrompt = settings.SystemPrompt
	}
	var session harness.Session
	if *resume != "" {
		session, err = s.Session(*resume)
		if err != nil {
			return err
		}
		if !visited["model"] && *model == "" {
			*model = session.Model
		}
	}
	if !visited["provider"] && *provider == "" {
		if *resume != "" {
			*provider = session.Provider
		} else {
			*provider = settings.Provider
		}
	}
	budget := settings.ModelBudgets[*model]
	var outputCapacity int
	providerLabel, modelLabel := *provider, *model
	if *provider != "" {
		models, err := config.LoadModels(resolver)
		if err != nil {
			return err
		}
		p, d, err := models.Resolve(*provider, *model)
		if err != nil {
			return err
		}
		if !visited["base-url"] {
			*base = p.BaseURL
		}
		if !visited["key-env"] {
			*keyEnv = p.Auth.Env
		}
		budget = config.ModelBudget{ContextWindow: d.Limits.ContextWindow, MaxOutput: d.Defaults.MaxOutput, CompactReserve: d.Defaults.CompactReserve, CompactRecent: d.Defaults.CompactRecent, CompactOutput: d.Defaults.CompactOutput}
		outputCapacity = d.Limits.MaxOutput
		// Labels come from the definition that resolved this pair, so a renamed
		// model or gateway updates every display that reads the engine. A direct
		// route names its IDs, since it inherits nothing from a lookalike entry.
		providerLabel, modelLabel = p.DisplayName, d.DisplayName
	}
	if !visited["max-output"] && budget.MaxOutput != nil {
		*maxOutput = *budget.MaxOutput
	}
	if !visited["context-window"] {
		*contextWindow = budget.ContextWindow
	}
	if !visited["compact-reserve"] {
		*compactReserve = budget.CompactReserve
	}
	if !visited["compact-recent"] {
		*compactRecent = budget.CompactRecent
	}
	if !visited["compact-output"] {
		*compactOutput = budget.CompactOutput
	}
	compaction := harness.CompactionOptions{Disabled: !*autoCompact, Window: *contextWindow, Reserve: *compactReserve, KeepRecent: *compactRecent, SummaryOutput: *compactOutput}
	if err := compaction.Validate(); err != nil {
		return err
	}
	if outputCapacity > 0 && (*maxOutput > outputCapacity || compaction.SummaryTokens() > outputCapacity) {
		return fmt.Errorf("provider %q model %q: max-output/compact-output exceeds declared limits.max_output (%d)", *provider, *model, outputCapacity)
	}
	if *base == "" || *model == "" || *maxOutput < 0 {
		return fmt.Errorf("set %sBASE_URL and %sMODEL (or config/--base-url/--model); max-output must not be negative", prefix, prefix)
	}
	// A credential source that is named but absent is worth saying out loud before
	// the first request, because the endpoint's own authentication failure reads like
	// a problem with the model rather than with the launch. How loudly depends on who
	// named it. A catalog definition declares its source, and an operator who types
	// --key-env has stated intent, so those are errors. A source named only by a
	// configuration file may legitimately be empty on this machine — a packaged
	// default pointing at a variable the shell does not set, a local server that takes
	// no key — so the direct route keeps working keyless, after one line saying so.
	// Nothing is substituted, retried elsewhere or fallen back to in any of these.
	if *keyEnv != "" && os.Getenv(*keyEnv) == "" {
		switch {
		case *provider != "":
			return fmt.Errorf("provider %q: API-key environment variable %q is empty or unset", *provider, *keyEnv)
		case visited["key-env"]:
			return fmt.Errorf("API-key environment variable %q is empty or unset; pass --key-env '' for a keyless endpoint", *keyEnv)
		default:
			if _, err := fmt.Fprintf(stderr, "%s: %s is empty or unset; sending requests without an API key, or pass --key-env '' to say so explicitly\n", name, *keyEnv); err != nil {
				return err
			}
		}
	}
	// A direct connection can still duplicate a definition the operator already wrote,
	// and then sit outside everything that definition carries: declared capacity,
	// request defaults, the output guardrail, the credential source. The catalog is read
	// for that one sentence and for nothing else - no limit, default or key source is
	// inherited by resemblance, since a route governed by a context window nobody asked
	// for is a worse failure than an unremarked one. A file that will not load stays
	// silent here: this route never needed it, and a hint must not become a dependency.
	if *provider == "" {
		if models, err := config.LoadModels(resolver); err == nil {
			if key, ok := models.MatchedProvider(*base, *model); ok {
				if _, err := fmt.Fprintf(stderr, "%s: provider %q in %s defines this endpoint and model; pass --provider %s to inherit its declared limits and defaults\n", name, key, models.Origin.Path, key); err != nil {
					return err
				}
			}
		}
	}
	if *resume == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		session, err = s.Create(cwd, *model)
		if err != nil {
			return err
		}
	}
	// A switch re-derives its request sizes from file configuration and the
	// selected definition, never from this invocation's flags: CLI overrides
	// are launch-scoped (engineering/decisions/0003-re-derive-budgets-on-switch-keep-cli-overrides-launch-scoped.md). The
	// copy is taken before the effective values are written back into settings.
	ordinary := settings
	session.Model, session.Provider = *model, *provider
	settings.Provider, settings.BaseURL, settings.Model, settings.KeyEnv = *provider, *base, *model, *keyEnv
	settings.MaxOutput, settings.MessagingPort, settings.SystemPrompt = *maxOutput, *port, *systemPrompt
	var extensions application.Extensions
	if spec.Extend != nil {
		extensions, err = spec.Extend(application.Services{Assets: resolver, Config: cfg, Settings: settings})
		if err != nil {
			return err
		}
	}
	integrations, err := cfg.Integrations()
	if err != nil {
		return err
	}
	termination := watchTermination(ctx)
	defer termination.release()
	e, err := harness.NewEngine(s, harness.Provider{Name: *provider, BaseURL: *base, Model: *model, DisplayName: providerLabel, ModelDisplayName: modelLabel, APIKey: os.Getenv(*keyEnv), MaxTokens: *maxOutput, Client: frontend.Client, UserAgent: name + "/0.1-dev"}, session)
	if err != nil {
		return err
	}
	closeMCP := func() {}
	defer func() {
		// Work must join before its tool connections are released.
		result = errors.Join(result, e.Close())
		closeMCP()
	}()
	e.TerminalStatus = *terminalStatus
	e.Application = name
	e.Executable = invokedExecutable()
	if err := e.ConfigureCompaction(compaction); err != nil {
		return err
	}
	e.ConfigureMessagingPort(*port)
	// Switching resolves offline through the same asset layers as launch; the
	// direct route's launch-resolved connection is retained so a model-only
	// switch on it changes exactly the model.
	e.ModelSource = modelCatalog{resolver: resolver, settings: ordinary, baseURL: *base, keyEnv: *keyEnv, userAgent: name + "/0.1-dev", client: frontend.Client}
	e.Skills, err = discoverSkills(cfg, session.Directory)
	if err != nil {
		return err
	}
	if e.Skills != nil {
		extensions.Tools = append(extensions.Tools, skillTools(e.Skills)...)
		for _, diagnostic := range e.Skills.Diagnostics {
			if _, err := fmt.Fprintln(stderr, name+": skills: "+diagnostic); err != nil {
				return err
			}
		}
	}
	mcpTools, closeMCP := mcp.Connect(termination.ctx, integrations.MCP, session.Directory, stderr, name)
	extensions.Tools = append(extensions.Tools, mcpTools...)
	tools, err := toolRegistrations(extensions.Tools)
	if err != nil {
		return err
	}
	if err := e.ConfigureTools(tools); err != nil {
		return err
	}
	e.Compose = compose(resolver, settings.SystemPrompt, name, extensions.Compose)
	extensionSources := map[string]string{}
	for id := range integrations.Extensions {
		for _, origin := range cfg.Contributors("extensions", id, "hooks") {
			extensionSources[id] = origin.Path
		}
	}
	executableExtensions := extension.New(integrations.Extensions, extensionSources)
	e.Transform = executableExtensions.Transform()
	// A discovery pair can only be removed by the process that owns it, and a
	// deferred close runs only if that process is still alive to run it.
	n, err := harness.Listen(e, harness.RuntimeDirectory())
	if err != nil {
		if frontend.RequireNative != nil && frontend.RequireNative() {
			return fmt.Errorf("local native API required: %w", err)
		}
		// Native integration is optional; a socket failure must not prevent local work.
		if _, writeErr := fmt.Fprintln(stderr, name+": local native API unavailable:", err); writeErr != nil {
			return writeErr
		}
	} else {
		// Peers find the descriptor by scanning the discovery directory, so its
		// random path is not announced.
		defer func() { result = errors.Join(result, n.Close()) }()
	}
	if notice := e.AnchorNotice(); notice != "" {
		if _, err := fmt.Fprintln(stderr, name+": "+notice); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprint(stderr, dim(faint, e.StartNotice(defaultStore, *resume != ""))); err != nil {
		return err
	}
	plugins := append(append([]application.Plugin(nil), frontend.Plugins...), extensions.Plugins...)
	if !*herdr {
		kept := plugins[:0]
		for _, p := range plugins {
			if p.Name != "herdr" {
				kept = append(kept, p)
			}
		}
		plugins = kept
	}
	plugins = append(plugins, executableExtensions.Plugins...)
	stopPlugins, err := startPlugins(termination.ctx, e, application.Execution{
		Application: name,
		Target:      application.Target{Store: e.Target.Store, Conversation: e.Target.Conversation, Execution: e.Target.Execution},
		Directory:   session.Directory, Resumed: *resume != "", Resume: nativeResume(e, flags),
	}, plugins, stderr)
	if err != nil {
		return err
	}
	defer stopPlugins()
	err = frontend.Run(termination.ctx, e, name)
	if err != nil && ctx.Err() == nil && termination.wasRequested() && errors.Is(err, context.Canceled) {
		// The owner stopped because it was asked to, and it is reporting the
		// cancellation that made it stop. That is the orderly shutdown every
		// frontend already performs for a Quit key, so it is not a failure to
		// announce. A caller that cancelled the run itself keeps its error.
		err = nil
	}
	_, writeErr := fmt.Fprint(stderr, dim(faint, e.ExitNotice(defaultStore)))
	if writeErr != nil && termination.wasRequested() {
		// A closed terminal window or pane sends SIGHUP and takes the stream
		// away in the same moment, so the closing notice has nowhere to go. The
		// stop was still the orderly one that was asked for.
		writeErr = nil
	}
	return errors.Join(err, writeErr)
}

func compose(resolver *asset.Resolver, prompt, name string, extend func(context.Context, application.RunContext) (application.Context, error)) func(context.Context, string) (harness.Composition, error) {
	return func(ctx context.Context, directory string) (harness.Composition, error) {
		a, err := resolver.Read(prompt)
		if err != nil {
			return harness.Composition{}, err
		}
		t, err := template.New(prompt).Option("missingkey=error").Parse(string(a.Bytes))
		if err != nil {
			return harness.Composition{}, err
		}
		var text bytes.Buffer
		if err := t.Execute(&text, struct{ AppName, Directory string }{name, directory}); err != nil {
			return harness.Composition{}, err
		}
		value := application.Context{Instructions: application.Document{Name: prompt, Text: text.String(), Source: a.Source, Path: a.Path}}
		if extend != nil {
			value, err = extend(ctx, application.RunContext{Directory: directory, Base: value})
			if err != nil {
				return harness.Composition{}, err
			}
		}
		result := harness.Composition{Instructions: document(value.Instructions)}
		for _, d := range value.Documents {
			result.Documents = append(result.Documents, document(d))
		}
		return result, nil
	}
}

func document(d application.Document) harness.Document {
	return harness.Document{Name: d.Name, Text: d.Text, Source: d.Source, Path: d.Path}
}

func toolRegistrations(tools []application.Tool) ([]harness.ToolRegistration, error) {
	var registrations []harness.ToolRegistration
	for _, tool := range tools {
		if tool.Run == nil {
			return nil, errors.New("tool handler is required")
		}
		definition, err := json.Marshal(map[string]any{"type": "function", "function": map[string]any{"name": tool.Name, "description": tool.Description, "parameters": tool.Parameters}})
		if err != nil {
			return nil, err
		}
		registrations = append(registrations, harness.ToolRegistration{Definition: definition, Run: func(ctx context.Context, directory, run string, call harness.ToolCall) (string, error) {
			return tool.Run(ctx, application.Call{Directory: directory, RunID: run, ToolID: call.ID, Arguments: json.RawMessage(call.Function.Arguments)})
		}})
	}
	return registrations, nil
}

// styled reports whether w is a terminal that accepts styling.
func styled(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd())) && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
}

// dim formats one session notice line, faint when styling is accepted. An
// empty notice prints nothing.
func dim(faint bool, notice string) string {
	switch {
	case notice == "":
		return ""
	case faint:
		return "\x1b[2m" + notice + "\x1b[0m\n"
	default:
		return notice + "\n"
	}
}
