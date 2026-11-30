package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"sort"
	"strings"

	"github.com/kybernata/ky/asset"
	"gopkg.in/yaml.v3"
)

// Models is one optional models.yaml file, resolved using ordinary asset
// precedence. It contains definitions, never credential values or runtime state.
type Models struct {
	Version   int                      `yaml:"version"`
	Providers map[string]ModelProvider `yaml:"providers"`
	Origin    Origin                   `yaml:"-"`
}

// ModelProvider groups exact wire model IDs under one connection and API dialect.
type ModelProvider struct {
	API     string                     `yaml:"api"`
	BaseURL string                     `yaml:"base_url"`
	Auth    ModelAuth                  `yaml:"auth"`
	Models  map[string]ModelDefinition `yaml:"models"`
	// DisplayName labels this connection; empty means the provider key, applied
	// when the file loads. It never replaces the key in a definition, lookup or
	// credential source.
	DisplayName string `yaml:"display_name"`
}

// ModelAuth names a credential source. Loading definitions never reads it.
type ModelAuth struct {
	Type string `yaml:"type"`
	Env  string `yaml:"env"`
}

// ModelDefinition separates declared capacity from preferred request settings.
type ModelDefinition struct {
	Limits   ModelLimits   `yaml:"limits"`
	Defaults ModelDefaults `yaml:"defaults"`
	// DisplayName labels this model; empty means the model ID, applied when the
	// file loads. The ID stays the exact wire name.
	DisplayName string `yaml:"display_name"`
}

// ModelLimits are operator-supplied metadata; zero means unknown, not verified.
type ModelLimits struct {
	ContextWindow int `yaml:"context_window" json:"context_window"`
	MaxOutput     int `yaml:"max_output" json:"max_output"`
}

// ModelDefaults are request options, not capacity or session quotas.
type ModelDefaults struct {
	MaxOutput      *int `yaml:"max_output" json:"max_output,omitempty"`
	CompactReserve int  `yaml:"compact_reserve" json:"compact_reserve"`
	CompactRecent  int  `yaml:"compact_recent" json:"compact_recent"`
	CompactOutput  int  `yaml:"compact_output" json:"compact_output"`
}

// ModelInfo is an offline listing entry. Supported means the protocol/auth
// combination is implemented, not that credentials or the endpoint work.
type ModelInfo struct {
	Provider            string        `json:"provider"`
	ProviderDisplayName string        `json:"provider_display_name"`
	Model               string        `json:"model"`
	ModelDisplayName    string        `json:"model_display_name"`
	API                 string        `json:"api"`
	Supported           bool          `json:"supported"`
	Limits              ModelLimits   `json:"limits"`
	Defaults            ModelDefaults `json:"defaults"`
	Origin              Origin        `json:"origin"`
}

// LoadModels reads one optional file. User files replace embedded/share files;
// there is no catalog merge, discovery, authentication or installation step.
func LoadModels(resolver *asset.Resolver) (*Models, error) {
	m := &Models{Version: 1, Providers: map[string]ModelProvider{}}
	a, err := resolver.Read("models.yaml")
	if errors.Is(err, fs.ErrNotExist) && a.Source == "" {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	m.Origin = Origin{Source: a.Source, Path: a.Path}
	if len(bytes.TrimSpace(a.Bytes)) == 0 {
		return m, nil
	}
	// YAML's decoder permits nulls and coerces numeric values to strings.
	// modelMapping checks the shape first: known names, mappings, and string or
	// integer scalars, with a null allowed only where a mapping belongs.
	var document yaml.Node
	err = yaml.Unmarshal(a.Bytes, &document)
	if err == nil && len(document.Content) == 0 {
		return m, nil // Comments, like whitespace, do not define a catalog.
	}
	if err != nil || len(document.Content) != 1 || !modelMapping(document.Content[0], shapeDocument) {
		return nil, fmt.Errorf("models %s: expected known mappings with string names and typed string/integer values", a.Path)
	}
	m.Version = 0
	decoder := yaml.NewDecoder(bytes.NewReader(a.Bytes))
	decoder.KnownFields(true)
	if err := decoder.Decode(m); errors.Is(err, io.EOF) {
		return m, nil
	} else if err != nil {
		// Decoder type errors can quote supplied values. Do not echo a secret
		// accidentally placed in a field of the wrong type.
		return nil, fmt.Errorf("models %s %s: invalid schema; check field names, duplicate keys and types", a.Source, a.Path)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("models %s: expected one YAML document", a.Path)
	}
	if m.Version != 1 {
		return nil, fmt.Errorf("models %s: version must be 1", a.Path)
	}
	for name, p := range m.Providers {
		if strings.TrimSpace(name) == "" || p.API == "" || p.BaseURL == "" || p.Auth.Type == "" {
			return nil, fmt.Errorf("models %s: providers[%s] requires api, base_url and auth.type", a.Path, name)
		}
		if p.Auth.Type == "api_key" && p.Auth.Env == "" || p.Auth.Type == "none" && p.Auth.Env != "" {
			return nil, fmt.Errorf("models %s: providers[%s] requires api_key with env, or none without env", a.Path, name)
		}
		for id, model := range p.Models {
			if strings.TrimSpace(id) == "" || model.Limits.ContextWindow < 0 || model.Limits.MaxOutput < 0 || model.Defaults.CompactReserve < 0 || model.Defaults.CompactRecent < 0 || model.Defaults.CompactOutput < 0 || model.Defaults.MaxOutput != nil && *model.Defaults.MaxOutput < 0 {
				return nil, fmt.Errorf("models %s: providers[%s].models[%s] requires a nonempty ID and nonnegative sizes", a.Path, name, id)
			}
		}
	}
	// A resolved definition names itself: the display name is the operator's label
	// when declared and the ID otherwise, so listing and frontends never compare
	// against an empty string to decide what to print. An explicit empty label is
	// the same as none, because nothing can display it.
	for name, p := range m.Providers {
		if p.DisplayName == "" {
			p.DisplayName = name
		}
		for id, d := range p.Models {
			if d.DisplayName == "" {
				d.DisplayName = id
				p.Models[id] = d
			}
		}
		m.Providers[name] = p
	}
	return m, nil
}

// modelShape names one mapping in the models file. The walker below checks the
// whole document against these shapes before the decoder reads it, so the file
// carries only known names and typed values.
type modelShape int

const (
	shapeDocument    modelShape = iota // the file itself
	shapeProviders                     // the provider catalog, one entry per connection
	shapeProvider                      // one connection and its API dialect
	shapeAuth                          // a credential source, never a credential
	shapeDefinitions                   // one provider's exact model IDs
	shapeDefinition                    // declared capacity and request settings
	shapeLimits                        // operator-declared sizes
	shapeDefaults                      // preferred request settings
)

// modelField is what one name accepts: a scalar of exactly this tag, or a
// mapping of this shape. An empty tag means the value is a mapping.
type modelField struct {
	tag   string
	shape modelShape
}

var (
	// modelFields holds each shape's fixed names.
	modelFields = map[modelShape]map[string]modelField{
		shapeDocument: {
			"version":   {tag: "!!int"},
			"providers": {shape: shapeProviders},
		},
		shapeProvider: {
			"api":          {tag: "!!str"},
			"base_url":     {tag: "!!str"},
			"auth":         {shape: shapeAuth},
			"models":       {shape: shapeDefinitions},
			"display_name": {tag: "!!str"},
		},
		shapeAuth: {
			"type": {tag: "!!str"},
			"env":  {tag: "!!str"},
		},
		shapeDefinition: {
			"limits":       {shape: shapeLimits},
			"defaults":     {shape: shapeDefaults},
			"display_name": {tag: "!!str"},
		},
		shapeLimits: {
			"context_window": {tag: "!!int"},
			"max_output":     {tag: "!!int"},
		},
		shapeDefaults: {
			"max_output":      {tag: "!!int"},
			"compact_reserve": {tag: "!!int"},
			"compact_recent":  {tag: "!!int"},
			"compact_output":  {tag: "!!int"},
		},
	}
	// modelAnyKey holds the shapes whose names the operator chooses: the provider
	// catalog and one provider's exact model IDs. Every name below them reaches
	// the same shape, so no fixed field table applies.
	modelAnyKey = map[modelShape]modelField{
		shapeProviders:   {shape: shapeProvider},
		shapeDefinitions: {shape: shapeDefinition},
	}
)

// isEmptyNode reports whether node is the empty node YAML spells `~`, `null`, or
// nothing at all after a name. Both loaders accept it where a mapping belongs,
// where it declares the empty mapping; a scalar position keeps rejecting it, so
// "not declared" never looks like the explicit empty string or zero that a
// resolved setting stores.
func isEmptyNode(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && node.Tag == "!!null"
}

// modelMapping reports whether node is the mapping the schema describes. A lone
// null is accepted only where a mapping belongs, where it declares the empty
// mapping: `Aboleth: ~`, `limits: ~` and `defaults: ~` all say "nothing here",
// so naming a model needs no braces. A null scalar stays an error, because zero
// already means unknown for sizes and a null would hide a typo behind it.
func modelMapping(node *yaml.Node, shape modelShape) bool {
	if node.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if key.Tag != "!!str" || key.Value == "<<" {
			return false // names are strings, and merge keys would import unchecked fields
		}
		field, ok := modelFields[shape][key.Value]
		if !ok {
			field, ok = modelAnyKey[shape]
		}
		if !ok {
			return false // unknown name
		}
		switch {
		case field.tag != "":
			if value.Kind != yaml.ScalarNode || value.Tag != field.tag {
				return false
			}
		case isEmptyNode(value):
		case value.Kind == yaml.MappingNode && modelMapping(value, field.shape):
		default:
			return false
		}
	}
	return true
}

func (p ModelProvider) supported() bool {
	return p.API == "openai-chat-completions" && (p.Auth.Type == "api_key" || p.Auth.Type == "none")
}

// Resolve selects an exact pair and checks only the local connection definition.
// Credential lookup and request defaults remain application responsibilities.
func (m *Models) Resolve(provider, model string) (ModelProvider, ModelDefinition, error) {
	p, ok := m.Providers[provider]
	if !ok {
		return p, ModelDefinition{}, fmt.Errorf("models %s: provider %q is not defined", m.Origin.Path, provider)
	}
	d, ok := p.Models[model]
	if !ok {
		return p, d, fmt.Errorf("models %s: model %q is not defined under provider %q", m.Origin.Path, model, provider)
	}
	if !p.supported() {
		return p, d, fmt.Errorf("provider %q uses unsupported API/auth combination %q/%q", provider, p.API, p.Auth.Type)
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return p, d, fmt.Errorf("provider %q requires an http(s) API prefix without credentials, query or fragment", provider)
	}
	return p, d, nil
}

// MatchedProvider names the one definition whose connection and model ID are exactly
// the pair already resolved. It exists so the direct route can point at work the
// operator has already declared: a host and model ID that their own catalog describes
// can be named instead of retyped, and then inherits the limits and defaults around it.
//
// Nothing selects a route this way, which is why an answer requires an unambiguous
// match: one definition owning that connection, that model defined inside it, and the
// pair resolving cleanly on its own. Two definitions sharing a host, a model the entry
// does not list, an entry that would not resolve, and an empty connection or model all
// answer no match, because a suggestion that has to guess is worse than silence.
func (m *Models) MatchedProvider(baseURL, model string) (string, bool) {
	if baseURL == "" || model == "" {
		return "", false
	}
	want := strings.TrimRight(baseURL, "/")
	found := ""
	for key, p := range m.Providers {
		if _, defined := p.Models[model]; !defined || strings.TrimRight(p.BaseURL, "/") != want {
			continue
		}
		if found != "" {
			return "", false // one connection behind two definitions: naming either is a guess
		}
		found = key
	}
	if found == "" {
		return "", false
	}
	if _, _, err := m.Resolve(found, model); err != nil {
		return "", false // a definition that would not work is not worth recommending
	}
	return found, true
}

// List returns sorted definitions without reading keys or contacting providers.
func (m *Models) List() []ModelInfo {
	result := []ModelInfo{}
	for provider, p := range m.Providers {
		for model, d := range p.Models {
			result = append(result, ModelInfo{Provider: provider, ProviderDisplayName: p.DisplayName, Model: model, ModelDisplayName: d.DisplayName, API: p.API, Supported: p.supported(), Limits: d.Limits, Defaults: d.Defaults, Origin: m.Origin})
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Provider != result[j].Provider {
			return result[i].Provider < result[j].Provider
		}
		return result[i].Model < result[j].Model
	})
	return result
}
