package config_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/assets"
	"github.com/kybernata/ky/config"
)

func TestModelsFileResolutionAndExactPairs(t *testing.T) {
	home, share := t.TempDir(), t.TempDir()
	base := "version: 1\nproviders:\n  local:\n    api: openai-chat-completions\n    base_url: http://local.invalid/v1\n    auth: {type: none}\n    models:\n      org/model: {limits: {context_window: 123456, max_output: 32000}, defaults: {max_output: 0, compact_output: 9000}}\n"
	r, err := asset.New(asset.Options{Name: "xy", ConfigHome: home, ShareDir: share, Embedded: []asset.Layer{{Name: "xy", FS: fstest.MapFS{"models.yaml": {Data: []byte(base)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"embedded:xy", "share", "user"} {
		models, err := config.LoadModels(r)
		if err != nil {
			t.Fatal(err)
		}
		p, d, err := models.Resolve("local", "org/model")
		if err != nil || p.Auth.Type != "none" || d.Limits.ContextWindow != 123456 || d.Limits.MaxOutput != 32000 || d.Defaults.MaxOutput == nil || *d.Defaults.MaxOutput != 0 || d.Defaults.CompactOutput != 9000 || models.Origin.Source != source {
			t.Fatalf("lost exact pair, metadata/default distinction or origin: %+v %+v %v", models, d, err)
		}
		switch source {
		case "embedded:xy":
			if err := os.WriteFile(filepath.Join(share, "models.yaml"), []byte(base), 0o600); err != nil {
				t.Fatal(err)
			}
		case "share":
			if err := os.Mkdir(filepath.Join(home, "xy"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "xy/models.yaml"), []byte(base), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	// One file replaces the file, not individual entries. Unsupported API/auth
	// combinations remain listable without a key but cannot be selected.
	if err := os.WriteFile(filepath.Join(home, "xy/models.yaml"), []byte("version: 1\nproviders:\n  future:\n    api: openai-responses\n    base_url: https://future.invalid\n    auth: {type: oauth}\n    models: {org/model: {}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	models, err := config.LoadModels(r)
	if err != nil {
		t.Fatal(err)
	}
	if items := models.List(); len(items) != 1 || items[0].Provider != "future" || items[0].Supported || items[0].Defaults.MaxOutput != nil {
		t.Fatalf("catalog merged files, required credentials, or claimed unsupported transport: %+v", items)
	}
	if _, _, err := models.Resolve("future", "org/model"); err == nil {
		t.Fatal("selected an unimplemented protocol")
	}
	if _, _, err := models.Resolve("local", "org/model"); err == nil {
		t.Fatal("silently retained lower-priority provider")
	}
}

func TestModelsEmptyFilesAndBrokenSelections(t *testing.T) {
	home, share := t.TempDir(), t.TempDir()
	user := filepath.Join(home, "xy")
	if err := os.Mkdir(user, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := asset.New(asset.Options{Name: "xy", ConfigHome: home, ShareDir: share, Embedded: []asset.Layer{{Name: "test", FS: fstest.MapFS{}}}})
	if err != nil {
		t.Fatal(err)
	}
	models, err := config.LoadModels(r)
	if err != nil || len(models.List()) != 0 {
		t.Fatalf("missing optional catalog: %+v, %v", models, err)
	}
	for _, text := range []string{"", " \n\t", "# cleared model definitions\n", "# first comment\n\n# second comment\n"} {
		if err := os.WriteFile(filepath.Join(user, "models.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		models, err := config.LoadModels(r)
		if err != nil || len(models.List()) != 0 || models.Origin.Source != "user" {
			t.Fatalf("empty catalog %q: %+v, %v", text, models, err)
		}
	}
	if err := os.Remove(filepath.Join(user, "models.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{user, share} {
		path := filepath.Join(dir, "models.yaml")
		if err := os.Symlink("missing-models.yaml", path); err != nil {
			t.Fatal(err)
		}
		if _, err := config.LoadModels(r); err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("broken selected catalog %s hidden: %v", path, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestModelsSchemaErrorsDoNotEchoValues(t *testing.T) {
	base := "version: 1\nproviders: {p: {api: openai-chat-completions, base_url: https://host.invalid/v1, auth: {type: none}, models: {M: {}}}}"
	for _, value := range []string{
		"null", "[]", "{}", "version: 2", "version: '1'", "version: ~",
		"version: 1\nversion: 1", base + "\n---\nversion: 1",
		strings.Replace(base, "M: {}", "M: {limits: {context_window: '123'}}", 1),
		strings.Replace(base, "M: {}", "M: {display_name: 5}", 1),
		strings.Replace(base, "auth: {type: none}", "auth: {type: none}, display_name: ~", 1),
		strings.Replace(base, "M: {}", "M: {limits: {context_window: ~}}", 1),
		strings.Replace(base, "M: {}", "M: {limits: {max_output: ~}}", 1),
		strings.Replace(base, "M: {}", "M: {defaults: {max_output: null}}", 1),
		strings.Replace(base, "M: {}", "M: {defaults: {compact_reserve: ~}}", 1),
		strings.Replace(base, "M: {}", "M: [~]", 1),
		strings.Replace(base, "api: openai-chat-completions", "api: ~", 1),
		strings.Replace(base, "auth: {type: none}", "auth: ~", 1),
		strings.Replace(base, "type: none", "type: ~", 1),
		strings.Replace(base, "M: {}", "M: {defaults: {compact_output: -1}}", 1),
		strings.Replace(base, "M: {}", "M: {defaults: {compact_output: secret-test-value}}", 1),
		strings.Replace(base, "M: {}", "M: {defaults: {compact_ouput: 10}}", 1),
		strings.Replace(base, "M: {}", "M: {}, M: {}", 1),
		strings.Replace(base, "M: {}", "12: {}", 1),
		strings.Replace(base, "type: none", "type: api_key", 1),
	} {
		t.Run(value, func(t *testing.T) {
			r, err := asset.New(asset.Options{Name: "ky", ConfigHome: t.TempDir(), Embedded: []asset.Layer{{Name: "test", FS: fstest.MapFS{"models.yaml": {Data: []byte(value)}}}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := config.LoadModels(r); err == nil || strings.Contains(err.Error(), "secret-test-value") {
				t.Fatalf("accepted invalid schema or echoed a value: %v", err)
			}
		})
	}
}

// A null where a mapping belongs declares the empty mapping, so an exact wire ID
// alone is a complete definition: `Aboleth: ~` and `Aboleth: {}` are the same,
// and a catalog that only names models loads without braces or placeholder sizes.
// Null scalars stay errors (see above), because zero already means unknown there.
func TestModelsNullIsTheEmptyMapping(t *testing.T) {
	head := "version: 1\nproviders:\n  local:\n    api: openai-chat-completions\n    base_url: http://local.invalid/v1\n    auth: {type: none}\n"
	catalog := head + "    models:\n      bare: ~\n      braced: {}\n      sized: {limits: ~, defaults: {compact_output: 2048}}\n      unsized: {defaults: ~}\n"
	r, err := asset.New(asset.Options{Name: "ky", ConfigHome: t.TempDir(), Embedded: []asset.Layer{{Name: "test", FS: fstest.MapFS{"models.yaml": {Data: []byte(catalog)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	models, err := config.LoadModels(r)
	if err != nil {
		t.Fatalf("a null mapping is a schema error: %v", err)
	}
	for _, id := range []string{"bare", "braced", "unsized"} {
		// The definition is empty except for the display name every resolution adds.
		if _, d, err := models.Resolve("local", id); err != nil || d.Limits != (config.ModelLimits{}) || d.Defaults != (config.ModelDefaults{}) || d.DisplayName != id {
			t.Errorf("%q did not declare an empty definition: %+v, %v", id, d, err)
		}
	}
	_, d, err := models.Resolve("local", "sized")
	if err != nil || d.Limits != (config.ModelLimits{}) || d.Defaults.CompactOutput != 2048 || d.Defaults.CompactReserve != 0 {
		t.Errorf("a null limits block lost the defaults beside it: %+v, %v", d, err)
	}
	// An empty node in a catalog position is an empty catalog, not a missing file.
	for name, empty := range map[string]string{"models": head + "    models: ~\n", "providers": "version: 1\nproviders: ~\n"} {
		r, err := asset.New(asset.Options{Name: "ky", ConfigHome: t.TempDir(), Embedded: []asset.Layer{{Name: "test", FS: fstest.MapFS{"models.yaml": {Data: []byte(empty)}}}}})
		if err != nil {
			t.Fatal(err)
		}
		if models, err := config.LoadModels(r); err != nil || len(models.List()) != 0 {
			t.Errorf("%s: ~ did not declare an empty catalog: %v", name, err)
		}
	}
}

// A display name is the operator's label when declared and the ID otherwise, so a
// listing or footer can print the resolved shape without deciding what a missing
// label means. An explicit empty label is the same as none: nothing can display it.
func TestModelsDisplayNameDefaultsToID(t *testing.T) {
	const catalog = `version: 1
providers:
  opencodego:
    api: openai-chat-completions
    base_url: https://opencode.invalid/v1
    auth: {type: none}
    display_name: OpenCode Go
    models:
      big: {display_name: Big Model, limits: {context_window: 1000}}
      plain: {}
      blank: {display_name: ''}
  bare:
    api: openai-chat-completions
    base_url: https://bare.invalid/v1
    auth: {type: none}
    models: {m: {}}
`
	r, err := asset.New(asset.Options{Name: "ky", ConfigHome: t.TempDir(), Embedded: []asset.Layer{{Name: "test", FS: fstest.MapFS{"models.yaml": {Data: []byte(catalog)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	models, err := config.LoadModels(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ provider, model, providerName, modelName string }{
		{"opencodego", "big", "OpenCode Go", "Big Model"},
		{"opencodego", "plain", "OpenCode Go", "plain"},
		{"opencodego", "blank", "OpenCode Go", "blank"},
		{"bare", "m", "bare", "m"},
	} {
		p, d, err := models.Resolve(want.provider, want.model)
		if err != nil {
			t.Fatal(err)
		}
		if p.DisplayName != want.providerName || d.DisplayName != want.modelName {
			t.Errorf("%s/%s resolved to %q/%q, want %q/%q", want.provider, want.model, p.DisplayName, d.DisplayName, want.providerName, want.modelName)
		}
	}
	for _, item := range models.List() {
		if item.ProviderDisplayName == "" || item.ModelDisplayName == "" {
			t.Errorf("listing entry %s/%s carries no display name: %+v", item.Provider, item.Model, item)
		}
	}
}

// MatchedProvider may speak only where it cannot be wrong: one definition owning the
// exact connection and model pair, resolving cleanly on its own. Every ambiguity is
// silence, because a suggestion that has to guess is how a route ends up inherited by
// resemblance rather than chosen.
func TestMatchedProviderAnswersOnlyUnambiguousPairs(t *testing.T) {
	const catalog = `version: 1
providers:
  local:
    api: openai-chat-completions
    base_url: http://local.invalid/v1
    auth: {type: api_key, env: LOCAL_KEY}
    models:
      org/model: {limits: {context_window: 1000}}
  twin:
    api: openai-chat-completions
    base_url: http://local.invalid/v1
    auth: {type: none}
    models:
      other: {limits: {context_window: 1000}}
  alias:
    api: openai-chat-completions
    base_url: http://local.invalid/v1/
    auth: {type: none}
    models:
      org/model: {limits: {context_window: 1000}}
  elsewhere:
    api: openai-chat-completions
    base_url: http://elsewhere.invalid/v1
    auth: {type: none}
    models:
      org/model: {limits: {context_window: 1000}}
  broken:
    api: anthropic-messages
    base_url: http://broken.invalid/v1
    auth: {type: none}
    models:
      org/model: {limits: {context_window: 1000}}
`
	r, err := asset.New(asset.Options{Name: "xy", ConfigHome: t.TempDir(), ShareDir: t.TempDir(), Embedded: []asset.Layer{{Name: "xy", FS: fstest.MapFS{"models.yaml": {Data: []byte(catalog)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	models, err := config.LoadModels(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name              string
		base, model, want string
	}{
		{name: "one definition owns the pair", base: "http://local.invalid/v1", model: "other", want: "twin"},
		{name: "a trailing slash is the same connection", base: "http://local.invalid/v1/", model: "other", want: "twin"},
		{name: "two definitions share the pair", base: "http://local.invalid/v1", model: "org/model"},
		{name: "the model is not listed there", base: "http://elsewhere.invalid/v1", model: "missing"},
		{name: "another host defines the model", base: "http://unlisted.invalid/v1", model: "org/model"},
		{name: "an unusable definition is no recommendation", base: "http://broken.invalid/v1", model: "org/model"},
		{name: "an empty connection asks nothing", base: "", model: "org/model"},
		{name: "an empty model asks nothing", base: "http://local.invalid/v1", model: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, ok := models.MatchedProvider(tc.base, tc.model)
			if ok != (tc.want != "") {
				t.Fatalf("match = %v (%q), want %v", ok, key, tc.want != "")
			}
			if ok && key != tc.want {
				t.Fatalf("matched %q, want %q", key, tc.want)
			}
		})
	}
}

// Every catalog example an application ships is documentation people are told to copy,
// so it must load as a real definition file and resolve every pair it advertises.
// Comments are no excuse for a schema error, an entry with no declared capacity teaches
// nothing about sizing, and an example nobody can save is worse than none.
func TestEveryShippedExampleCatalogLoadsAndResolves(t *testing.T) {
	for brand, tree := range map[string]fs.FS{"ky": assets.FS, "xy brand": os.DirFS(filepath.Join("..", "examples", "xy"))} {
		t.Run(brand, func(t *testing.T) {
			data, err := fs.ReadFile(tree, "examples/models.yaml")
			if err != nil {
				t.Fatalf("no example catalog is shipped: %v", err)
			}
			r, err := asset.New(asset.Options{Name: "example", ConfigHome: t.TempDir(), Embedded: []asset.Layer{{Name: brand, FS: fstest.MapFS{"models.yaml": {Data: data}}}}})
			if err != nil {
				t.Fatal(err)
			}
			models, err := config.LoadModels(r)
			if err != nil {
				t.Fatalf("the example does not load as a catalog: %v", err)
			}
			keyed, keyless := 0, 0
			for provider, p := range models.Providers {
				switch p.Auth.Type {
				case "api_key":
					keyed++
					if p.Auth.Env == "" {
						t.Errorf("provider %q names a credential source with no variable to read", provider)
					}
				case "none":
					keyless++
				}
				if p.BaseURL == "" {
					t.Errorf("provider %q has no connection to copy", provider)
				}
				for model, d := range p.Models {
					if _, _, err := models.Resolve(provider, model); err != nil {
						t.Fatalf("the advertised pair %q/%q does not resolve: %v", provider, model, err)
					}
					if d.Limits.ContextWindow <= 0 || d.Limits.MaxOutput <= 0 {
						t.Errorf("%s/%s declares no capacity: %+v", provider, model, d.Limits)
					}
					if d.Defaults.MaxOutput != nil && *d.Defaults.MaxOutput > d.Limits.MaxOutput {
						t.Errorf("%s/%s defaults to %d output tokens above its declared %d", provider, model, *d.Defaults.MaxOutput, d.Limits.MaxOutput)
					}
					if d.Defaults.CompactOutput > d.Limits.MaxOutput {
						t.Errorf("%s/%s summarizes with %d tokens above its declared output capacity %d", provider, model, d.Defaults.CompactOutput, d.Limits.MaxOutput)
					}
				}
			}
			if len(models.Providers) < 2 {
				t.Fatalf("an example with one provider teaches nothing: %+v", models.Providers)
			}
			if keyed == 0 || keyless == 0 {
				t.Fatalf("the example shows only keyed or only keyless entries: %d keyed, %d keyless", keyed, keyless)
			}
		})
	}
}
