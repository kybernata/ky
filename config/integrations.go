package config

import (
	"fmt"
	"net/url"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

// Integrations contains configuration only. Loading it never starts processes,
// reads credential values, discovers skills, or negotiates a runtime protocol.
type Integrations struct {
	MCP        MCPConfig                  `yaml:"mcp"`
	Extensions map[string]ExtensionConfig `yaml:"extensions"`
	Skills     SkillsConfig               `yaml:"skills"`
}

// MCPConfig separates subsystem activation from named server definitions.
type MCPConfig struct {
	Enabled bool                    `yaml:"enabled"`
	Servers map[string]ServerConfig `yaml:"servers"`
}

// ServerConfig retains a definition when disabled by an operator overlay.
type ServerConfig struct {
	Enabled    bool        `yaml:"enabled"`
	Connection *Connection `yaml:"connection,omitempty"`
}

// ExtensionConfig combines a process with atomic hook and owner-option records.
type ExtensionConfig struct {
	Enabled    bool           `yaml:"enabled"`
	Connection *Connection    `yaml:"connection,omitempty"`
	Hooks      Hooks          `yaml:"hooks,omitempty"`
	Options    map[string]any `yaml:"options,omitempty"`
}

// Connection is an atomic stdio process or Streamable HTTP endpoint definition.
// Relative command paths containing a separator are relative to the defining
// file; bare commands use PATH. Consumers must not use an incidental cwd.
type Connection struct {
	Transport string                 `yaml:"transport"`
	Command   string                 `yaml:"command"`
	Args      []string               `yaml:"args,omitempty"`
	Env       map[string]Environment `yaml:"env,omitempty"`
	URL       string                 `yaml:"url,omitempty"`
	Auth      *MCPAuth               `yaml:"auth,omitempty"`
}

// MCPAuth deliberately excludes interactive OAuth, which has a separate lifecycle.
// Bearer tokens are environment references resolved only during activation.
type MCPAuth struct {
	Type  string       `yaml:"type"`
	Token *Environment `yaml:"token,omitempty"`
}

// Environment is exactly one literal or environment reference. Neither is
// expanded while loading; inspection redacts literals and all process arguments.
type Environment struct {
	Value   *string `yaml:"value,omitempty"`
	FromEnv *string `yaml:"from_env,omitempty"`
}

// Hooks reserves only the selected subscription and text-transform shapes.
// Acceptance of configuration does not advertise an implemented hook runtime.
type Hooks struct {
	Subscriptions []string                 `yaml:"subscriptions,omitempty"`
	Interceptors  map[string]TransformHook `yaml:"interceptors,omitempty"`
}

// TransformHook holds explicit settings without choosing runtime policy defaults.
type TransformHook struct {
	Order     int    `yaml:"order,omitempty"`
	TimeoutMS *int   `yaml:"timeout_ms,omitempty"`
	OnError   string `yaml:"on_error,omitempty"`
}

// SkillsConfig holds named sources and the replacement disabled-skill list.
type SkillsConfig struct {
	Enabled  bool                         `yaml:"enabled"`
	Sources  map[string]SkillSourceConfig `yaml:"sources"`
	Disabled []string                     `yaml:"disabled"`
}

// SkillSourceConfig paths remain literal: consumers expand ~/ using the account
// home and resolve relative paths against the saved conversation workspace.
// No implicit sources or filesystem discovery are added by this package.
type SkillSourceConfig struct {
	Enabled bool   `yaml:"enabled"`
	Path    string `yaml:"path"`
}

var integrationTypes = map[string]reflect.Type{
	"mcp":        reflect.TypeFor[MCPConfig](),
	"extensions": reflect.TypeFor[map[string]ExtensionConfig](),
	"skills":     reflect.TypeFor[SkillsConfig](),
}

// Integrations returns an independent typed snapshot with post-composition
// defaults. Global disables do not erase entries or rewrite their enabled flag.
func (c *Config) Integrations() (Integrations, error) {
	var result Integrations
	err := c.Decode(&result)
	return result, err
}

// validateShape checks every supplied field before overlays, including disabled
// definitions and fields later replaced. Reflection keeps the public types and
// accepted field names together, without YAML's implicit scalar coercions.
func validateShape(n *yaml.Node, typ reflect.Type, path []string, origin Origin) error {
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() == reflect.Interface {
		return nil // options belong to their owner, not Ky's typed schema
	}
	fail := func(reason string) error { return configError(path, origin, reason) }
	if n.Kind == yaml.AliasNode || n.Tag == "!!null" {
		return fail("nulls and YAML aliases are not supported in typed integration fields")
	}
	switch typ.Kind() {
	case reflect.Struct, reflect.Map:
		if n.Kind != yaml.MappingNode || n.Tag != "!!map" {
			return fail("requires a mapping")
		}
		fields := map[string]reflect.Type{}
		if typ.Kind() == reflect.Struct {
			for i := 0; i < typ.NumField(); i++ {
				field := typ.Field(i)
				name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
				fields[name] = field.Type
			}
		}
		for i := 0; i < len(n.Content); i += 2 {
			key, value := n.Content[i], n.Content[i+1]
			ownerOptions := typ.Kind() == reflect.Map && typ.Elem().Kind() == reflect.Interface
			if key.Tag != "!!str" {
				return fail("requires string keys without YAML merge keys")
			}
			if !ownerOptions && (strings.TrimSpace(key.Value) == "" || key.Value == "<<") {
				return fail("requires nonempty string keys without YAML merge keys")
			}
			childPath := appendPath(path, key.Value)
			child := fields[key.Value]
			if typ.Kind() == reflect.Map {
				child = typ.Elem()
			}
			if child == nil {
				return configError(childPath, origin, "unknown field")
			}
			if err := validateShape(value, child, childPath, origin); err != nil {
				return err
			}
		}
	case reflect.Slice:
		if n.Kind != yaml.SequenceNode || n.Tag != "!!seq" {
			return fail("requires a list")
		}
		for i, value := range n.Content {
			if err := validateShape(value, typ.Elem(), appendPath(path, fmt.Sprint(i)), origin); err != nil {
				return err
			}
		}
	case reflect.String, reflect.Bool, reflect.Int:
		tag := map[reflect.Kind]string{reflect.String: "!!str", reflect.Bool: "!!bool", reflect.Int: "!!int"}[typ.Kind()]
		if n.Kind != yaml.ScalarNode || n.Tag != tag {
			return fail("requires " + typ.Kind().String())
		}
		// Validate range/encoding without returning decoder errors containing values.
		if err := n.Decode(reflect.New(typ).Interface()); err != nil {
			return fail("invalid " + typ.Kind().String())
		}
	}
	switch typ {
	case reflect.TypeFor[Connection]():
		transport := field(n, "transport")
		if transport == nil || (transport.Value != "stdio" && (transport.Value != "streamable_http" || path[0] != "mcp")) {
			return configError(appendPath(path, "transport"), origin, "requires supported transport (extensions require stdio)")
		}
		for _, key := range []string{"command", "args", "env", "url", "auth"} {
			processField := key == "command" || key == "args" || key == "env"
			if field(n, key) != nil && processField != (transport.Value == "stdio") {
				return configError(appendPath(path, key), origin, "field is incompatible with transport")
			}
		}
		if transport.Value == "stdio" {
			if v := field(n, "command"); v == nil || strings.TrimSpace(v.Value) == "" {
				return configError(appendPath(path, "command"), origin, "requires a nonempty command in this complete connection")
			}
		} else {
			v := field(n, "url")
			var endpoint *url.URL
			if v != nil {
				endpoint, _ = url.Parse(v.Value)
			}
			if endpoint == nil || (endpoint.Scheme != "https" && endpoint.Scheme != "http") || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" || strings.Contains(v.Value, "#") {
				return configError(appendPath(path, "url"), origin, "requires an absolute HTTP(S) URL without userinfo or fragment")
			}
			if field(n, "auth") == nil {
				return configError(appendPath(path, "auth"), origin, "requires explicit auth type none or bearer")
			}
		}
	case reflect.TypeFor[MCPAuth]():
		mode, token := field(n, "type"), field(n, "token")
		if mode == nil || (mode.Value != "none" && mode.Value != "bearer") {
			return fail("requires auth type none or bearer")
		}
		if mode.Value == "none" && token != nil || mode.Value == "bearer" && (token == nil || field(token, "from_env") == nil || field(token, "value") != nil) {
			return fail("none forbids token; bearer requires token with only from_env")
		}
	case reflect.TypeFor[Environment]():
		literal, variable := field(n, "value"), field(n, "from_env")
		if (literal == nil) == (variable == nil) || (variable != nil && (strings.TrimSpace(variable.Value) == "" || strings.ContainsAny(variable.Value, "=\x00"))) {
			return fail("requires exactly one value or nonempty from_env")
		}
	case reflect.TypeFor[Hooks]():
		if subscriptions := field(n, "subscriptions"); subscriptions != nil {
			for _, value := range subscriptions.Content {
				if value.Value != "execution.state" {
					return configError(appendPath(path, "subscriptions"), origin, "only execution.state is defined")
				}
			}
		}
		if interceptors := field(n, "interceptors"); interceptors != nil {
			for i := 0; i < len(interceptors.Content); i += 2 {
				if interceptors.Content[i].Value != "input.transform" {
					return configError(appendPath(path, "interceptors"), origin, "only input.transform is defined")
				}
			}
		}
	case reflect.TypeFor[TransformHook]():
		var hook TransformHook
		_ = n.Decode(&hook)
		if hook.TimeoutMS != nil && *hook.TimeoutMS <= 0 {
			return configError(appendPath(path, "timeout_ms"), origin, "must be positive")
		}
		if v := field(n, "on_error"); v != nil && v.Value != "reject_submission" {
			return configError(appendPath(path, "on_error"), origin, "only reject_submission is defined")
		}
	}
	return nil
}

func configError(path []string, origin Origin, reason string) error {
	for i := range path {
		if redactedConfigPath(path[:i+1]) {
			if i+1 < len(path) {
				path = appendPath(path[:i+1], "[REDACTED]")
			}
			break
		}
	}
	return fmt.Errorf("config %s %s key %s: %s", origin.Source, origin.Path, strings.Join(path, "."), reason)
}

func appendPath(path []string, key string) []string {
	return append(append([]string(nil), path...), key)
}

func (c *Config) validateIntegrations() error {
	var visit func(*yaml.Node, []string) error
	visit = func(n *yaml.Node, path []string) error {
		if isEntry(path) {
			var enabled bool
			_ = field(n, "enabled").Decode(&enabled)
			if path[0] == "mcp" {
				var global bool
				_ = field(c.values["mcp"], "enabled").Decode(&global)
				enabled = enabled && global
			}
			if path[0] == "skills" {
				var global bool
				_ = field(c.values["skills"], "enabled").Decode(&global)
				enabled = enabled && global
			}
			if enabled {
				required := "connection"
				if path[0] == "skills" {
					required = "path"
				}
				v := field(n, required)
				if v == nil || (required == "path" && strings.TrimSpace(v.Value) == "") {
					p := appendPath(path, required)
					chain := c.Contributors(p...)
					if len(chain) == 0 {
						chain = c.Contributors(path...)
					}
					return configError(p, chain[len(chain)-1], "active entry requires "+required)
				}
			}
		}
		if composedMapping(path) {
			for i := 0; i < len(n.Content); i += 2 {
				if err := visit(n.Content[i+1], appendPath(path, n.Content[i].Value)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, key := range []string{"mcp", "extensions", "skills"} {
		if err := visit(c.values[key], []string{key}); err != nil {
			return err
		}
	}
	return nil
}
