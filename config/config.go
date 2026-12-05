// Package config loads application defaults and user YAML without reading
// credentials, applying flags/environment, or starting an execution.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/kybernata/ky/asset"
	"gopkg.in/yaml.v3"
)

// Origin identifies the source of a top-level configuration key, not its value.
type Origin struct {
	Source string `json:"source"`
	Path   string `json:"path"`
}

// Config retains unknown/private sections and provenance. Existing settings
// replace top-level values; integration registries compose by named entry.
type Config struct {
	values  map[string]*yaml.Node
	origins map[string]Origin
	chains  map[string][]Origin
}

// Load reads config.default.yaml, lexical user config.d/*.yaml, then config.yaml.
// It validates integration configuration offline, without resolving credentials
// or starting integrations. Defaults are required; no files are written.
func Load(resolver *asset.Resolver) (*Config, error) {
	defaults, err := resolver.ReadDefault("config.default.yaml")
	if err != nil {
		return nil, err
	}
	c := &Config{values: map[string]*yaml.Node{}, origins: map[string]Origin{}, chains: map[string][]Origin{}}
	if err := c.merge(defaults); err != nil {
		return nil, err
	}
	fragments, err := resolver.ReadOverrides("config.d")
	if err != nil {
		return nil, err
	}
	for _, fragment := range fragments {
		if err := c.merge(fragment); err != nil {
			return nil, err
		}
	}
	override, found, err := resolver.ReadOverride("config.yaml")
	if err != nil {
		return nil, err
	}
	if found {
		if err := c.merge(override); err != nil {
			return nil, err
		}
	}
	c.integrationDefaults()
	if err := c.validateIntegrations(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) merge(a asset.Asset) error {
	decoder := yaml.NewDecoder(bytes.NewReader(a.Bytes))
	var doc yaml.Node
	if err := decoder.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil // An empty user file changes no defaults.
		}
		// Parser errors can quote anchors, tags, or other credential-bearing input.
		return fmt.Errorf("config %s %s: invalid YAML syntax", a.Source, a.Path)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("config %s %s: expected one YAML document", a.Source, a.Path)
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("config %s %s: expected a top-level mapping", a.Source, a.Path)
	}
	// Decode once to reject duplicate keys, including those in private sections.
	var checked map[string]any
	if err := root.Decode(&checked); err != nil {
		return yamlValueError(root, nil, Origin{Source: a.Source, Path: a.Path})
	}
	for i := 0; i < len(root.Content); i += 2 {
		key, value := root.Content[i], root.Content[i+1]
		if key.Tag != "!!str" || key.Value == "<<" {
			return fmt.Errorf("config %s %s: top-level keys must be strings, without YAML merge keys", a.Source, a.Path)
		}
		origin := Origin{Source: a.Source, Path: a.Path}
		if typ, ok := integrationTypes[key.Value]; ok {
			if err := validateShape(value, typ, []string{key.Value}, origin); err != nil {
				return err
			}
		}
		c.values[key.Value] = c.overlay(c.values[key.Value], value, []string{key.Value}, origin)
		c.origins[key.Value] = origin
	}
	return nil
}

// yamlValueError locates a failed decode without forwarding value-bearing YAML
// errors. Only the failure path is inspected; successful loads decode once.
func yamlValueError(n *yaml.Node, path []string, origin Origin) error {
	for i, child := range n.Content {
		var childPath []string
		switch n.Kind {
		case yaml.MappingNode:
			if i%2 == 0 || n.Content[i-1].Tag != "!!str" {
				continue
			}
			childPath = appendPath(path, n.Content[i-1].Value)
		case yaml.SequenceNode:
			childPath = appendPath(path, fmt.Sprint(i))
		default:
			continue
		}
		var checked any
		if err := child.Decode(&checked); err != nil {
			return yamlValueError(child, childPath, origin)
		}
	}
	return configError(path, origin, fmt.Sprintf("invalid YAML value or duplicate mapping keys (line %d, column %d)", n.Line, n.Column))
}

// Origin reports whether a key came from user configuration or a default layer.
// Consumers must preserve this distinction when selecting a model on resume:
// file-configured models default new conversations only, not saved ones.
func (c *Config) Origin(key string) (Origin, bool) {
	origin, ok := c.origins[key]
	return origin, ok
}

// Decode decodes the merged mapping into an application-owned type. Unrecognized
// fields remain in Config, so another typed decode can read private sections.
func (c *Config) Decode(target any) error {
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for key, value := range c.values {
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
	}
	return root.Decode(target)
}

// ModelBudget supplies request/context defaults for an exact provider model ID.
// MaxOutput is optional so explicit zero can override the common output setting.
// These are invocation defaults, not persisted conversation or account quotas.
type ModelBudget struct {
	ContextWindow  int  `yaml:"context_window"`
	MaxOutput      *int `yaml:"max_output"`
	CompactReserve int  `yaml:"compact_reserve"`
	CompactRecent  int  `yaml:"compact_recent"`
	CompactOutput  int  `yaml:"compact_output"`
}

// Settings is the common Ky configuration. Credentials are referenced by
// variable name only; model budgets are applied after model selection.
type Settings struct {
	Provider      string                 `yaml:"provider"`
	BaseURL       string                 `yaml:"base_url"`
	Model         string                 `yaml:"model"`
	KeyEnv        string                 `yaml:"key_env"`
	MaxOutput     int                    `yaml:"max_output"`
	MessagingPort string                 `yaml:"messaging_port"`
	SystemPrompt  string                 `yaml:"system_prompt"`
	ModelBudgets  map[string]ModelBudget `yaml:"model_budgets"`
}

// Settings validates common key types without rejecting private sections. Empty
// strings and zero remain explicit values, not requests to fall back. A null
// where a mapping belongs, as in `model_budgets: ~` or `Roc: ~`, declares the
// empty mapping exactly as models.yaml does; a null scalar stays an error.
func (c *Config) Settings() (Settings, error) {
	for _, key := range []string{"provider", "base_url", "model", "key_env", "max_output", "messaging_port", "system_prompt"} {
		node, ok := c.values[key]
		if !ok {
			continue
		}
		tag := "!!str"
		if key == "max_output" {
			tag = "!!int"
		}
		if node.Kind != yaml.ScalarNode || node.Tag != tag {
			return Settings{}, fmt.Errorf("config key %s requires %s (%s %s)", key, tag, c.origins[key].Source, c.origins[key].Path)
		}
	}
	if budgets, ok := c.values["model_budgets"]; ok && !isEmptyNode(budgets) {
		if budgets.Kind != yaml.MappingNode {
			return Settings{}, errors.New("model_budgets requires a mapping of exact model IDs to budgets")
		}
		for i := 0; i < len(budgets.Content); i += 2 {
			model, budget := budgets.Content[i], budgets.Content[i+1]
			if model.Tag != "!!str" {
				return Settings{}, errors.New("model_budgets requires string model IDs")
			}
			if isEmptyNode(budget) {
				continue // this model declares no sizes, like `limits: ~` in models.yaml
			}
			if budget.Kind != yaml.MappingNode {
				return Settings{}, errors.New("model_budgets requires a mapping of sizes for each model ID")
			}
			for j := 0; j < len(budget.Content); j += 2 {
				key, value := budget.Content[j], budget.Content[j+1]
				switch key.Value {
				case "context_window", "max_output", "compact_reserve", "compact_recent", "compact_output":
				default:
					return Settings{}, fmt.Errorf("model_budgets[%s]: unknown budget %s", model.Value, key.Value)
				}
				if value.Kind != yaml.ScalarNode || value.Tag != "!!int" {
					return Settings{}, fmt.Errorf("model_budgets[%s].%s requires a nonnegative integer", model.Value, key.Value)
				}
				var size int
				if err := value.Decode(&size); err != nil || size < 0 {
					return Settings{}, fmt.Errorf("model_budgets[%s].%s requires a nonnegative integer", model.Value, key.Value)
				}
			}
		}
	}
	var settings Settings
	if err := c.Decode(&settings); err != nil {
		return Settings{}, err
	}
	if settings.MaxOutput < 0 {
		return Settings{}, errors.New("max_output must not be negative")
	}
	return settings, nil
}
