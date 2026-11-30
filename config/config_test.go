package config_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"text/template"

	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/assets"
	"github.com/kybernata/ky/config"
)

func resolver(t *testing.T, defaults, user string) *asset.Resolver {
	t.Helper()
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "xy"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "xy/config.yaml"), []byte(user), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := asset.New(asset.Options{Name: "xy", ConfigHome: home, Embedded: []asset.Layer{{Name: "xy", FS: fstest.MapFS{"config.default.yaml": {Data: []byte(defaults)}}}, {Name: "ky", FS: assets.FS}}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestConfigurationMergePresenceAndPrivateSections(t *testing.T) {
	r := resolver(t, "base_url: https://default.invalid/v1\nmodel: new-default\nkey_env: XY_API_KEY\nmax_output: 900\nmessaging_port: /default.sock\ncompany:\n  policy: old\n  region: west\n", "key_env: ''\nmax_output: 0\nmessaging_port: ''\ncompany:\n  policy: current\n")
	c, err := config.Load(r)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings()
	if err != nil || s.BaseURL != "https://default.invalid/v1" || s.Model != "new-default" || s.KeyEnv != "" || s.MaxOutput != 0 || s.MessagingPort != "" {
		t.Fatalf("settings = %+v, %v", s, err)
	}
	var private struct {
		Company map[string]string `yaml:"company"`
	}
	if err := c.Decode(&private); err != nil {
		t.Fatal(err)
	}
	if private.Company["policy"] != "current" || len(private.Company) != 1 {
		t.Fatalf("private section was discarded or deep merged: %+v", private)
	}
	for key, source := range map[string]string{"model": "embedded:xy", "key_env": "user", "company": "user"} {
		origin, ok := c.Origin(key)
		if !ok || origin.Source != source || origin.Path == "" {
			t.Fatalf("Origin(%s) = %+v, %v", key, origin, ok)
		}
	}
	if _, ok := c.Origin("absent"); ok {
		t.Fatal("absent key has origin")
	}
}

func TestModelBudgets(t *testing.T) {
	c, err := config.Load(resolver(t, "max_output: 99\nmodel_budgets:\n  old: {context_window: 10000}\n", "model_budgets:\n  Aboleth: {context_window: 262144, max_output: 0, compact_output: 12288, compact_recent: 5000, compact_reserve: 16000}\n  Roc: {compact_output: 4096}\n"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings()
	if err != nil {
		t.Fatal(err)
	}
	b := s.ModelBudgets["Aboleth"]
	if len(s.ModelBudgets) != 2 || b.ContextWindow != 262144 || b.MaxOutput == nil || *b.MaxOutput != 0 || b.CompactOutput != 12288 || b.CompactRecent != 5000 || b.CompactReserve != 16000 || s.ModelBudgets["Roc"].MaxOutput != nil {
		t.Fatalf("lost model budgets, explicit zero, or shallow merge: %+v", s.ModelBudgets)
	}
	for _, invalid := range []string{"[]", "{~: {}}", "{12: {}}", "{Aboleth: []}", "{Aboleth: {compact_output: -1}}", "{Aboleth: {context_window: '1000'}}", "{Aboleth: {max_output: null}}", "{Aboleth: {compact_ouput: 8192}}"} {
		t.Run(invalid, func(t *testing.T) {
			c, err := config.Load(resolver(t, "model: default", "model_budgets: "+invalid))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Settings(); err == nil {
				t.Fatal("accepted invalid model budget")
			}
		})
	}
	// A null where a mapping belongs declares the empty mapping, matching
	// models.yaml: the whole table, or one model's sizes, with no placeholder zeros.
	for name, override := range map[string]string{
		"table": "model_budgets: ~",
		"entry": "model_budgets:\n  Aboleth: ~\n  Roc: {compact_output: 4096}\n",
	} {
		t.Run("null "+name, func(t *testing.T) {
			c, err := config.Load(resolver(t, "model: default\nmodel_budgets:\n  old: {context_window: 10000}\n", override))
			if err != nil {
				t.Fatal(err)
			}
			s, err := c.Settings()
			if err != nil {
				t.Fatalf("a null mapping is a setting error: %v", err)
			}
			switch name {
			case "table":
				if len(s.ModelBudgets) != 0 {
					t.Fatalf("a null table kept budgets: %+v", s.ModelBudgets)
				}
			case "entry":
				b, ok := s.ModelBudgets["Aboleth"]
				if !ok || b != (config.ModelBudget{}) || s.ModelBudgets["Roc"].CompactOutput != 4096 || len(s.ModelBudgets) != 2 {
					t.Fatalf("a null entry is not an empty budget: %+v", s.ModelBudgets)
				}
			}
		})
	}
}

func TestKyDefaultsAndTemplateAreReusable(t *testing.T) {
	r, err := asset.New(asset.Options{Name: "xy", ConfigHome: t.TempDir(), Embedded: []asset.Layer{{Name: "ky", FS: assets.FS}}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(r)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings()
	if err != nil || s.KeyEnv != "KY_API_KEY" || s.MaxOutput != 0 || s.SystemPrompt != "prompts/system.md" {
		t.Fatalf("Ky defaults = %+v, %v", s, err)
	}
	a, err := r.Read(s.SystemPrompt)
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := template.New(s.SystemPrompt).Option("missingkey=error").Parse(string(a.Bytes))
	if err != nil {
		t.Fatal(err)
	}
	var rendered bytes.Buffer
	if err := tmpl.Execute(&rendered, struct{ AppName, Directory string }{"xy", "/company/project"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rendered.String(), "You are xy, a coding agent.") || !strings.Contains(rendered.String(), "Working directory: /company/project") || !strings.Contains(rendered.String(), "When a previous tool result is unknown, inspect current state") {
		t.Fatalf("wrong branded template: %q", rendered.String())
	}
}

func TestInvalidSelectedConfigDoesNotFallBack(t *testing.T) {
	for _, user := range []string{"model: [", "null", "[]", "model: a\nmodel: b", "model: a\n---\nmodel: b", "company: {a: 1, a: 2}", "1: value", "<<: {model: hidden}"} {
		t.Run(user, func(t *testing.T) {
			if _, err := config.Load(resolver(t, "model: default", user)); err == nil || !strings.Contains(err.Error(), "user") {
				t.Fatalf("invalid user config = %v", err)
			}
		})
	}
	for _, user := range []string{"max_output: -1", "max_output: null", "max_output: '4'", "model: 123", "model: null", "key_env: false"} {
		t.Run(user, func(t *testing.T) {
			c, err := config.Load(resolver(t, "model: default", user))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Settings(); err == nil {
				t.Fatal("accepted invalid common setting")
			}
		})
	}
	c, err := config.Load(resolver(t, "model: default", "# intentionally empty\n"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Settings()
	if err != nil || s.Model != "default" {
		t.Fatalf("empty override = %+v, %v", s, err)
	}
}
