package config

import (
	"bytes"
	"io"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

func field(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func isEntry(path []string) bool {
	return (len(path) == 2 && path[0] == "extensions") ||
		(len(path) == 3 && ((path[0] == "mcp" && path[1] == "servers") || (path[0] == "skills" && path[1] == "sources")))
}

func composedMapping(path []string) bool {
	return isEntry(path) || (len(path) == 1 && (path[0] == "mcp" || path[0] == "skills" || path[0] == "extensions")) ||
		(len(path) == 2 && ((path[0] == "mcp" && path[1] == "servers") || (path[0] == "skills" && path[1] == "sources")))
}

// pathKey uses JSON Pointer escaping so entry IDs containing dots/slashes remain
// distinguishable. Public callers use path segments, never parse display paths.
func pathKey(path []string) string {
	var b strings.Builder
	for _, key := range path {
		b.WriteByte('/')
		b.WriteString(strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1"))
	}
	return b.String()
}

func (c *Config) overlay(old, next *yaml.Node, path []string, origin Origin) *yaml.Node {
	key := pathKey(path)
	c.chains[key] = append(c.chains[key], origin)
	if !composedMapping(path) {
		return next // atomic subtree, including every legacy/private setting
	}
	if old == nil {
		old = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	}
	for i := 0; i < len(next.Content); i += 2 {
		name, value := next.Content[i], next.Content[i+1]
		value = c.overlay(field(old, name.Value), value, appendPath(path, name.Value), origin)
		replaced := false
		for j := 0; j < len(old.Content); j += 2 {
			if old.Content[j].Value == name.Value {
				old.Content[j+1] = value
				replaced = true
				break
			}
		}
		if !replaced {
			old.Content = append(old.Content, name, value)
		}
	}
	return old
}

// Contributors returns a copy of the ordered source chain, oldest first, for a
// record/field. Atomic descendants use their containing field's chain. The last
// origin wins for atomic values; record chains describe composition, not erasure.
func (c *Config) Contributors(path ...string) []Origin {
	if len(path) == 0 {
		return nil
	}
	n := c.values[path[0]]
	for _, key := range path[1:] {
		n = field(n, key)
	}
	if n == nil {
		return nil
	}
	for len(path) > 0 {
		if chain := c.chains[pathKey(path)]; len(chain) > 0 {
			return append([]Origin(nil), chain...)
		}
		path = path[:len(path)-1]
	}
	return nil
}

func (c *Config) integrationDefaults() {
	ensure := func(path []string, value string) {
		var n yaml.Node
		_ = yaml.Unmarshal([]byte(value), &n)
		var parent *yaml.Node
		for i, key := range path {
			var current *yaml.Node
			if i == 0 {
				current = c.values[key]
			} else {
				current = field(parent, key)
			}
			if current == nil {
				current = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				if i == len(path)-1 {
					current = n.Content[0]
				}
				if i == 0 {
					c.values[key] = current
					c.origins[key] = Origin{Source: "schema", Path: "integration defaults"}
				} else {
					parent.Content = append(parent.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, current)
				}
				c.chains[pathKey(path[:i+1])] = []Origin{{Source: "schema", Path: "integration defaults"}}
			}
			parent = current
		}
	}
	ensure([]string{"mcp", "enabled"}, "true")
	ensure([]string{"mcp", "servers"}, "{}")
	ensure([]string{"extensions"}, "{}")
	ensure([]string{"skills", "enabled"}, "true")
	ensure([]string{"skills", "sources"}, "{}")
	ensure([]string{"skills", "disabled"}, "[]")
	for _, path := range [][]string{{"mcp", "servers"}, {"extensions"}, {"skills", "sources"}} {
		registry := c.values[path[0]]
		if len(path) > 1 {
			registry = field(registry, path[1])
		}
		for i := 0; i < len(registry.Content); i += 2 {
			ensure(appendPath(appendPath(path, registry.Content[i].Value), "enabled"), "true")
		}
	}
}

// redactedConfigPath defines the shared presentation boundary for inspection
// values and error paths. Descendant property names inside these values are data.
func redactedConfigPath(path []string) bool {
	key := path[len(path)-1]
	_, integration := integrationTypes[path[0]]
	_, common := map[string]bool{"provider": true, "model": true, "key_env": true, "max_output": true, "messaging_port": true, "system_prompt": true, "model_budgets": true}[path[0]]
	return (!integration && !common) ||
		(len(path) == 3 && path[0] == "extensions" && key == "options") ||
		(len(path) >= 2 && path[len(path)-2] == "connection" && key == "args") ||
		(len(path) >= 2 && path[len(path)-2] == "connection" && key == "url") ||
		(len(path) >= 3 && path[len(path)-3] == "env" && key == "value")
}

// Explain writes annotated effective file configuration (not CLI/environment
// overrides). Every entry and field has its contributor chain nearby. Unknown
// private sections, options, process arguments, literal environment values and
// base_url are conservatively redacted; no credential references are resolved.
// It cannot be used as a round-trip serialization; Decode retains original data.
func (c *Config) Explain(out io.Writer) error {
	var render func(*yaml.Node, []string) *yaml.Node
	render = func(n *yaml.Node, path []string) *yaml.Node {
		result := *n
		result.HeadComment, result.LineComment, result.FootComment = "", "", ""
		result.Anchor = ""
		result.Content = nil
		if redactedConfigPath(path) || n.Kind == yaml.AliasNode {
			result.Kind, result.Tag, result.Value, result.Alias, result.Style = yaml.ScalarNode, "!!str", "[REDACTED]", nil, 0
		} else {
			for i := 0; i < len(n.Content); i++ {
				if n.Kind == yaml.MappingNode {
					name := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: n.Content[i].Value}
					result.Content = append(result.Content, name, render(n.Content[i+1], appendPath(path, name.Value)))
					i++
				} else {
					result.Content = append(result.Content, render(n.Content[i], path))
				}
			}
		}
		return &result
	}
	// Comments belong to mapping keys so they appear immediately above an entry,
	// rather than inside its value. Annotate only through composable boundaries;
	// an atomic field's comment covers its entire subtree.
	var annotate func(*yaml.Node, []string)
	annotate = func(n *yaml.Node, path []string) {
		if n.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i < len(n.Content); i += 2 {
			p := appendPath(path, n.Content[i].Value)
			chain := c.Contributors(p...)
			var sources []string
			for _, origin := range chain {
				sources = append(sources, origin.Source+" "+origin.Path)
			}
			label := "From "
			if len(chain) > 1 {
				label = "Overrides (oldest first, last wins): "
				if composedMapping(p) {
					label = "Composed from (oldest first): "
				}
			}
			if isEntry(p) {
				value := n.Content[i+1]
				for j := 0; j < len(value.Content); j += 2 {
					fieldChain := c.Contributors(appendPath(p, value.Content[j].Value)...)
					if len(fieldChain) > 0 && fieldChain[len(fieldChain)-1] != chain[len(chain)-1] {
						label = "Composed entry; file contributors (see field origins): "
						break
					}
				}
			}
			n.Content[i].HeadComment = label + strings.Join(sources, " → ")
			if composedMapping(p) {
				annotate(n.Content[i+1], p)
			}
		}
	}
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	keys := make([]string, 0, len(c.values))
	for key := range c.values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, render(c.values[key], []string{key}))
	}
	annotate(root, nil)
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(root); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	_, err := out.Write(buffer.Bytes())
	return err
}
