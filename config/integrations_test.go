package config_test

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/config"
	"gopkg.in/yaml.v3"
)

func integrationResolver(t *testing.T, defaults, main string, fragments map[string]string) *asset.Resolver {
	t.Helper()
	r := resolver(t, defaults, main)
	// Find the namespace through an ordinary selected asset, without depending
	// on the resolver's internal representation.
	a, _, err := r.ReadOverride("config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(filepath.Dir(a.Path), "config.d")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range fragments {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestIntegrationCompositionAndProvenance(t *testing.T) {
	r := integrationResolver(t, `model: default
company: {region: west, policy: old}
mcp: {servers: {embedded: {connection: {transport: stdio, command: embedded}}}}
`, `model: operator
company: {policy: final}
mcp: {servers: {tavily: {enabled: false}}}
skills: {sources: {}, disabled: []}
extensions: {helper: {options: {}, hooks: {subscriptions: []}}}
`, map[string]string{
		"90-package.yaml": `mcp:
  servers:
    tavily:
      connection: {transport: stdio, command: replacement}
    docs:
      connection: {transport: stdio, command: docs}
extensions:
  helper:
    connection: {transport: stdio, command: helper}
skills: {sources: {research: {path: research/skills}}}
`,
		"10-package.yaml": `model: fragment
company: {region: north, policy: fragment}
mcp:
  servers:
    tavily:
      connection:
        transport: stdio
        command: old
        args: [old-argument]
        env: {OLD_TOKEN: {value: old-credential}}
extensions:
  helper:
    enabled: false
    hooks: {subscriptions: [execution.state], interceptors: {input.transform: {order: 25}}}
    options: {profile: old, token: secret-option}
skills: {sources: {personal: {enabled: false, path: '~/skills'}}, disabled: [old-skill]}
`,
		"ignored.yml": "mcp: INVALID",
	})
	c, err := config.Load(r)
	if err != nil {
		t.Fatal(err)
	}
	i, err := c.Integrations()
	if err != nil {
		t.Fatal(err)
	}
	if !i.MCP.Enabled || !i.Skills.Enabled || len(i.MCP.Servers) != 3 || len(i.Skills.Sources) != 2 || len(i.Extensions) != 1 {
		t.Fatalf("lost independent registrations or defaults: %+v", i)
	}
	server := i.MCP.Servers["tavily"]
	if server.Enabled || server.Connection.Command != "replacement" || len(server.Connection.Args) != 0 || len(server.Connection.Env) != 0 {
		t.Fatalf("disable erased definition or connection retained stale fields: %+v", server)
	}
	if !i.MCP.Servers["docs"].Enabled || !i.MCP.Servers["embedded"].Enabled || i.Extensions["helper"].Enabled || i.Skills.Sources["personal"].Enabled {
		t.Fatalf("omission replaced an explicit false, or default not applied: %+v", i)
	}
	if len(i.Extensions["helper"].Options) != 0 || len(i.Extensions["helper"].Hooks.Interceptors) != 0 || len(i.Extensions["helper"].Hooks.Subscriptions) != 0 || len(i.Skills.Disabled) != 0 {
		t.Fatalf("atomic empty maps/lists kept stale values: %+v", i)
	}
	if i.Skills.Sources["personal"].Path != "~/skills" || i.Skills.Sources["research"].Path != "research/skills" {
		t.Fatal("resolved paths against incidental process cwd")
	}
	s, err := c.Settings()
	if err != nil || s.Model != "operator" {
		t.Fatalf("main file did not win: %+v %v", s, err)
	}
	var private struct{ Company map[string]string }
	if err := c.Decode(&private); err != nil || !reflect.DeepEqual(private.Company, map[string]string{"policy": "final"}) {
		t.Fatalf("legacy private map no longer shallow-replaces: %+v %v", private, err)
	}
	for _, tc := range []struct {
		path []string
		want []string
	}{
		{[]string{"mcp", "servers", "tavily"}, []string{"10-package.yaml", "90-package.yaml", "config.yaml"}},
		{[]string{"mcp", "servers", "tavily", "connection", "command"}, []string{"10-package.yaml", "90-package.yaml"}},
		{[]string{"mcp", "servers", "tavily", "enabled"}, []string{"config.yaml"}},
		{[]string{"skills", "sources", "research", "enabled"}, []string{"integration defaults"}},
	} {
		chain := c.Contributors(tc.path...)
		var got []string
		for _, origin := range chain {
			got = append(got, filepath.Base(origin.Path))
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Contributors(%v) = %v, want %v", tc.path, got, tc.want)
		}
	}
	var out bytes.Buffer
	if err := c.Explain(&out); err != nil {
		t.Fatal(err)
	}
	var effective struct {
		MCP config.MCPConfig `yaml:"mcp"`
	}
	if err := yaml.Unmarshal(out.Bytes(), &effective); err != nil || effective.MCP.Servers["tavily"].Enabled || effective.MCP.Servers["tavily"].Connection.Command != "replacement" {
		t.Fatalf("explanation changed effective safe values: %s (%v)", out.String(), err)
	}
	if !strings.Contains(out.String(), "Composed from") || !strings.Contains(out.String(), "Overrides (oldest first, last wins)") {
		t.Fatal("missing nearby composition/override explanations")
	}
	if got := c.Contributors("mcp", "servers", "tavily", "connection", "env"); got != nil {
		t.Fatalf("removed atomic descendant still has provenance: %v", got)
	}
	// Re-decoding after inspection must not reveal mutations from redaction.
	after, err := c.Integrations()
	if err != nil || !reflect.DeepEqual(i, after) {
		t.Fatal("inspection mutated configuration")
	}
}

func TestHTTPAtomicCompositionAndOfflineInspection(t *testing.T) {
	const stdio = `mcp: {servers: {docs: {connection: {transport: stdio, command: old, args: [old-secret], env: {TOKEN: {value: old-token}}}}}}`
	const remote = `mcp: {servers: {docs: {connection: {transport: streamable_http, url: 'https://docs.invalid/mcp?api_key=never-print', auth: {type: bearer, token: {from_env: NEVER_SET_MCP_TOKEN}}}}}}`
	for _, reverse := range []bool{false, true} {
		first, last := stdio, remote
		if reverse {
			first, last = remote, stdio
		}
		c, err := config.Load(integrationResolver(t, "", `mcp: {servers: {docs: {enabled: false}}}`, map[string]string{"10-first.yaml": first, "20-last.yaml": last}))
		if err != nil {
			t.Fatal(err)
		}
		i, err := c.Integrations()
		if err != nil {
			t.Fatal(err)
		}
		docs := i.MCP.Servers["docs"]
		if docs.Enabled || reverse && (docs.Connection.URL != "" || docs.Connection.Auth != nil) || !reverse && (docs.Connection.Command != "" || len(docs.Connection.Args) != 0 || len(docs.Connection.Env) != 0) {
			t.Fatalf("atomic replacement/disable: %+v", docs)
		}
		chain := c.Contributors("mcp", "servers", "docs", "connection")
		if len(chain) != 2 || !strings.HasSuffix(chain[0].Path, "10-first.yaml") || !strings.HasSuffix(chain[1].Path, "20-last.yaml") {
			t.Fatalf("connection provenance: %+v", chain)
		}
		var out bytes.Buffer
		if err := c.Explain(&out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "never-print") || strings.Contains(out.String(), "old-secret") || strings.Contains(out.String(), "old-token") || !strings.Contains(out.String(), "20-last.yaml") || !reverse && !strings.Contains(out.String(), "NEVER_SET_MCP_TOKEN") {
			t.Fatalf("inspection lost provenance/reference or leaked values: %s", &out)
		}
	}
}

func TestOAuthConnectionComposition(t *testing.T) {
	const oauth = `mcp: {servers: {docs: {connection: {transport: streamable_http, url: 'https://docs.invalid/mcp', auth: {type: oauth, registration: {type: dynamic, redirect_uri: 'http://127.0.0.1:49151/callback'}}}}}}`
	for _, main := range []string{`mcp: {servers: {docs: {enabled: false}}}`, `mcp: {servers: {docs: {connection: {transport: streamable_http, url: 'https://other.invalid', auth: {type: none}}}}}`} {
		c, err := config.Load(integrationResolver(t, "", main, map[string]string{"10-oauth.yaml": oauth}))
		if err != nil {
			t.Fatal(err)
		}
		i, err := c.Integrations()
		if err != nil {
			t.Fatal(err)
		}
		s := i.MCP.Servers["docs"]
		if !s.Enabled && (s.Connection.Auth.Type != "oauth" || s.Connection.Auth.Registration.Type != "dynamic") || s.Enabled && (s.Connection.Auth.Type != "none" || s.Connection.Auth.Registration != nil) {
			t.Fatal("atomic auth replacement or independent disable lost")
		}
		var out bytes.Buffer
		if err := c.Explain(&out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "docs.invalid") || !strings.Contains(out.String(), "10-oauth.yaml") {
			t.Fatal("OAuth provenance or endpoint redaction lost")
		}
	}
}

func TestHTTPSOAuthCallbackConfiguration(t *testing.T) {
	const registration = `{type: dynamic, redirect_uri: 'https://callback.invalid:49152/oauth/callback', listen_address: '0.0.0.0:49152', tls_cert_file: '/not-read/cert.pem', tls_key_file: '/not-read/key.pem'}`
	for _, candidate := range []string{
		registration,
		strings.Replace(registration, "0.0.0.0:49152", "127.0.0.1:49152", 1),
		strings.Replace(registration, "callback.invalid:49152", "callback.invalid", 1),
	} {
		c, err := config.Load(integrationResolver(t, "", "mcp: {servers: {docs: {connection: {transport: streamable_http, url: 'https://docs.invalid/mcp', auth: {type: oauth, registration: "+candidate+"}}}}}", nil))
		if err != nil {
			t.Fatal(err)
		}
		i, err := c.Integrations()
		if err != nil || i.MCP.Servers["docs"].Connection.Auth.Registration.TLSKeyFile != "/not-read/key.pem" {
			t.Fatal("offline HTTPS callback configuration lost")
		}
		var out bytes.Buffer
		if err := c.Explain(&out); err != nil || !strings.Contains(out.String(), "listen_address") {
			t.Fatal("offline callback inspection failed")
		}
	}
	for _, candidate := range []string{
		strings.Replace(registration, "https://", "http://", 1),
		strings.Replace(registration, "0.0.0.0:49152", "0.0.0.0:0", 1),
		strings.Replace(registration, "0.0.0.0:49152", "0.0.0.0:65536", 1),
		strings.Replace(registration, ", tls_key_file: '/not-read/key.pem'", "", 1),
		strings.Replace(registration, "'/not-read/key.pem'", "'relative.pem'", 1),
		strings.Replace(registration, "/oauth/callback'", "/oauth/callback?secret'", 1),
	} {
		_, err := config.Load(integrationResolver(t, "", "mcp: {servers: {docs: {connection: {transport: streamable_http, url: 'https://docs.invalid/mcp', auth: {type: oauth, registration: "+candidate+"}}}}}", nil))
		if err == nil {
			t.Fatal("incomplete or insecure callback accepted")
		}
	}
}

func TestHTTPConnectionValidationIncludesDisabledAndOverriddenFragments(t *testing.T) {
	for _, connection := range []string{
		`{transport: streamable_http, url: 'https://docs.invalid', auth: {type: none}, command: forbidden}`,
		`{transport: streamable_http, url: 'https://docs.invalid', auth: {type: none}, args: []}`,
		`{transport: streamable_http, url: 'https://docs.invalid', auth: {type: none}, env: {}}`,
		`{transport: stdio, command: ok, url: 'https://docs.invalid'}`,
		`{transport: stdio, command: ok, auth: {type: none}}`,
		`{transport: streamable_http, url: 'https://name:never-print@docs.invalid', auth: {type: none}}`,
		`{transport: streamable_http, url: 'https://docs.invalid/#never-print', auth: {type: none}}`,
		`{transport: streamable_http, url: 'file:///never-print', auth: {type: none}}`,
		`{transport: streamable_http, url: 'https://docs.invalid'}`,
		`{transport: streamable_http, url: 'https://docs.invalid', auth: {type: oauth}}`,
		`{transport: streamable_http, url: 'https://docs.invalid', auth: {type: oauth, registration: {type: dynamic, redirect_uri: 'https://never-print.invalid/callback'}}}`,
		`{transport: streamable_http, url: 'https://docs.invalid', auth: {type: oauth, registration: {type: dynamic, redirect_uri: 'http://127.0.0.1:49001/callback?never-print'}}}`,
		`{transport: streamable_http, url: 'https://docs.invalid', auth: {type: oauth, registration: {type: dynamic, client_id: never-print, redirect_uri: 'http://127.0.0.1:49001/callback'}}}`,
		`{transport: streamable_http, url: 'https://docs.invalid', auth: {type: oauth, registration: {type: preregistered, client_id: never-print, redirect_uri: 'http://127.0.0.1:49001/callback'}}}`,
		`{transport: streamable_http, url: 'http://never-print.invalid', auth: {type: oauth, registration: {type: dynamic, redirect_uri: 'http://127.0.0.1:49001/callback'}}}`,
		`{transport: streamable_http, url: 'https://docs.invalid', auth: {type: none, token: {from_env: TOKEN}}}`,
		`{transport: streamable_http, url: 'https://docs.invalid', auth: {type: bearer, token: {value: never-print}}}`,
		`{transport: streamable_http, url: 'https://docs.invalid', auth: {type: bearer}}`,
	} {
		_, err := config.Load(integrationResolver(t, "", `mcp: {enabled: false}`, map[string]string{
			"10-invalid.yaml": "mcp: {servers: {docs: {enabled: false, connection: " + connection + "}}}",
			"20-valid.yaml":   `mcp: {servers: {docs: {connection: {transport: stdio, command: ok}}}}`,
		}))
		if err == nil || !strings.Contains(err.Error(), "10-invalid.yaml") || !strings.Contains(err.Error(), "mcp.servers.docs.connection") || strings.Contains(err.Error(), "never-print") {
			t.Errorf("source-aware value-free rejection for %s: %v", connection, err)
		}
	}
	_, err := config.Load(integrationResolver(t, "", `extensions: {remote: {enabled: false, connection: {transport: streamable_http, url: 'https://docs.invalid', auth: {type: none}}}}`, nil))
	if err == nil || !strings.Contains(err.Error(), "extensions.remote.connection.transport") {
		t.Fatalf("remote executable hook accepted: %v", err)
	}
}

func TestIntegrationSuppliedFieldsAndActiveDefinitions(t *testing.T) {
	for _, tc := range []struct{ text, path string }{
		{"mcp: null", "mcp"},
		{"mcp: {servers: []}", "mcp.servers"},
		{"skills: {sources: {pack: null}}", "skills.sources.pack"},
		{"skills: {disabled: null}", "skills.disabled"},
		{"extensions: {helper: {enabled: 'false'}}", "extensions.helper.enabled"},
		{"extensions: {helper: {enabled: false, conection: {}}}", "extensions.helper.conection"},
		{"extensions: {helper: {enabled: false, options: null}}", "extensions.helper.options"},
		{"extensions: {helper: {enabled: false, options: {tokens: {key-secret: !!int invalid}}}}", "extensions.helper.options.[REDACTED]"},
		{"private: {credentials: {key-secret: !!int invalid}}", "private.[REDACTED]"},
		{"extensions: {helper: {connection: {transport: stdio}}}", "extensions.helper.connection.command"},
		{"extensions: {helper: {connection: {transport: http, command: x}}}", "extensions.helper.connection.transport"},
		{"extensions: {helper: {connection: {transport: stdio, command: x, args: [42]}}}", "extensions.helper.connection.args.[REDACTED]"},
		{"extensions: {helper: {connection: {transport: stdio, command: x, env: {TOKEN: {value: secret, from_env: TOKEN}}}}}", "extensions.helper.connection.env.TOKEN"},
		{"extensions: {helper: {hooks: {control: []}}}", "extensions.helper.hooks.control"},
		{"extensions: {helper: {hooks: {subscriptions: [misspelled]}}}", "extensions.helper.hooks.subscriptions"},
		{"extensions: {helper: {hooks: {interceptors: {input.transform: {timeout_ms: 0}}}}}", "extensions.helper.hooks.interceptors.input.transform.timeout_ms"},
		{"skills: {sources: {pack: {enabled: True}}}", "skills.sources.pack"},
		{"mcp: {servers: {leftover: {enabled: true}}}", "mcp.servers.leftover"},
		{"mcp: {enable: false}", "mcp.enable"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			r := integrationResolver(t, "model: default", "", map[string]string{"bad.yaml": tc.text})
			_, err := config.Load(r)
			if err == nil || !strings.Contains(err.Error(), "bad.yaml") || !strings.Contains(err.Error(), tc.path) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("expected source/path without secret, got %v", err)
			}
		})
	}
	for _, text := range []string{
		"mcp: {enabled: false, servers: {unconfigured: {}}}\nskills: {enabled: false, sources: {unconfigured: {}}}",
		"extensions: {connection: {enabled: false}, hooks: {enabled: false}}",
		"extensions: {helper: {enabled: false, options: {owner_nullable: null}}}",
	} {
		if _, err := config.Load(resolver(t, "model: default", text)); err != nil {
			t.Fatalf("rejected disabled definition or owner-specific options: %v", err)
		}
	}
	// Typed fields are checked even if the final file would overwrite them.
	_, err := config.Load(integrationResolver(t, "model: default", "skills: {enabled: true}", map[string]string{"bad.yaml": "skills: {enabled: 'true'}"}))
	if err == nil || !strings.Contains(err.Error(), "bad.yaml") {
		t.Fatalf("overlay hid invalid supplied type: %v", err)
	}
}

func TestOwnerOptionPropertyNames(t *testing.T) {
	c, err := config.Load(resolver(t, "model: default", `extensions: {x: {enabled: false, options: {"": default-profile, " ": whitespace-profile, "<<": literal-property}}}`))
	if err != nil {
		t.Fatal(err)
	}
	integrations, err := c.Integrations()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"": "default-profile", " ": "whitespace-profile", "<<": "literal-property"}
	if !reflect.DeepEqual(integrations.Extensions["x"].Options, want) {
		t.Fatalf("owner option names changed: %#v", integrations.Extensions["x"].Options)
	}
}

func TestIntegrationInspectionRedaction(t *testing.T) {
	c, err := config.Load(resolver(t, "model: safe-model", `base_url: https://user:url-secret@example.invalid/?key=query-secret
private: {api_key: private-secret}
extensions:
  options:
    enabled: false
    options: {password: option-secret}
    connection:
      transport: stdio
      command: not-installed
      args: [argument-secret]
      env:
        KEY: {value: literal-secret}
        OTHER: {from_env: MISSING_VARIABLE}
`))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := c.Explain(&out); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"url-secret", "query-secret", "private-secret", "option-secret", "argument-secret", "literal-secret"} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("inspection leaked %s", secret)
		}
	}
	for _, want := range []string{"options:", "MISSING_VARIABLE", "not-installed", "safe-model", "schema integration defaults", "[REDACTED]"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("inspection missing %s: %s", want, out.String())
		}
	}
	// Redacting the diagnostic must not erase values for the eventual owner.
	i, err := c.Integrations()
	if err != nil || *i.Extensions["options"].Connection.Env["KEY"].Value != "literal-secret" || i.Extensions["options"].Options["password"] != "option-secret" {
		t.Fatal("inspection changed underlying values")
	}
}

func TestInvalidFragmentNeverFallsBack(t *testing.T) {
	for _, text := range []string{"mcp: {servers: {one: {enabled: false}, one: {enabled: false}}}", "private: {a: 1, a: 2}", "skills: [", "model: a\n---\nmodel: b"} {
		_, err := config.Load(integrationResolver(t, "model: default", "model: operator", map[string]string{"broken.yaml": text}))
		if err == nil || !strings.Contains(err.Error(), "broken.yaml") {
			t.Fatalf("selected fragment error hidden: %v", err)
		}
	}
}

func TestGlobalDisablesSurviveRegistryContributions(t *testing.T) {
	c, err := config.Load(integrationResolver(t, "mcp: {enabled: false}\nskills: {enabled: false}", "mcp: {servers: {}}\nskills: {sources: {}}", map[string]string{
		"package.yaml": "mcp: {servers: {unconfigured: {enabled: true}}}\nskills: {sources: {unconfigured: {}}}",
	}))
	if err != nil {
		t.Fatal(err)
	}
	i, err := c.Integrations()
	if err != nil || i.MCP.Enabled || i.Skills.Enabled || !i.MCP.Servers["unconfigured"].Enabled || !i.Skills.Sources["unconfigured"].Enabled {
		t.Fatalf("global disable lost, or rewrote entries: %+v %v", i, err)
	}
}
