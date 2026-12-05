// Package skills discovers explicitly configured Agent Skills instruction sources.
// Discovery never starts executables or grants tool permissions.
package skills

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/kybernata/ky/config"
	"gopkg.in/yaml.v3"
)

// Entry is discovery metadata, without the instruction body or bundled assets.
type Entry struct {
	Name          string            `yaml:"name" json:"name"`
	Description   string            `yaml:"description" json:"description"`
	License       string            `yaml:"license" json:"license,omitempty"`
	Compatibility string            `yaml:"compatibility" json:"compatibility,omitempty"`
	Metadata      map[string]string `yaml:"metadata" json:"metadata,omitempty"`
	AllowedTools  string            `yaml:"allowed-tools" json:"allowed_tools,omitempty"`
	Source        string            `yaml:"-" json:"source"`
	Path          string            `yaml:"-" json:"path"`
	Origins       []config.Origin   `yaml:"-" json:"config_origins,omitempty"`
}

// Capture freezes the selected instructions and the digest of SKILL.md bytes.
type Capture struct {
	Entry
	Directory string `json:"directory"`
	Text      string `json:"text"`
	SHA256    string `json:"sha256"`
}

// Catalog is fixed for an execution. Full instructions are read only on Load.
type Catalog struct {
	Entries     []Entry  `json:"entries"`
	Diagnostics []string `json:"diagnostics,omitempty"`
}

// Discover accepts either a skill directory or a directory of immediate skill
// directories. Relative sources use the saved workspace, never process cwd.
func Discover(settings config.SkillsConfig, workspace string, origins map[string][]config.Origin) *Catalog {
	c := &Catalog{}
	if !settings.Enabled {
		return c
	}
	names := make([]string, 0, len(settings.Sources))
	for name := range settings.Sources {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, source := range names {
		s := settings.Sources[source]
		if !s.Enabled {
			continue
		}
		path := s.Path
		if path == "~" || strings.HasPrefix(path, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				c.Diagnostics = append(c.Diagnostics, fmt.Sprintf("source %q: home directory unavailable", source))
				continue
			}
			path = filepath.Join(home, strings.TrimPrefix(path, "~/"))
			if s.Path == "~" {
				path = home
			}
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(workspace, path)
		}
		path = filepath.Clean(path)
		paths := []string{path}
		if _, err := os.Stat(filepath.Join(path, "SKILL.md")); errors.Is(err, os.ErrNotExist) {
			children, err := os.ReadDir(path)
			if err != nil {
				c.Diagnostics = append(c.Diagnostics, fmt.Sprintf("source %q (%s): %v", source, path, err))
				continue
			}
			paths = nil
			for _, child := range children {
				candidate := filepath.Join(path, child.Name())
				if info, err := os.Stat(candidate); err == nil && info.IsDir() {
					paths = append(paths, candidate)
				}
			}
		}
		for _, directory := range paths {
			file := filepath.Join(directory, "SKILL.md")
			if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
				continue
			}
			e, err := readMetadata(file)
			if err != nil {
				c.Diagnostics = append(c.Diagnostics, fmt.Sprintf("source %q (%s): %v", source, file, err))
				continue
			}
			if contains(settings.Disabled, e.Name) {
				continue
			}
			e.Source, e.Path, e.Origins = source, file, origins[source]
			c.Entries = append(c.Entries, e)
		}
	}
	for _, e := range c.Entries {
		count := 0
		for _, other := range c.Entries {
			if other.Name == e.Name {
				count++
			}
		}
		if count > 1 {
			c.Diagnostics = append(c.Diagnostics, fmt.Sprintf("duplicate skill %q at source %q (%s); select an explicit source", e.Name, e.Source, e.Path))
		}
	}
	return c
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

var skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func readMetadata(path string) (Entry, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return Entry{}, errors.New("SKILL.md must be a readable regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return Entry{}, err
	}
	defer func() { _ = f.Close() }()
	return parseMetadata(path, bufio.NewReader(f))
}

func parseMetadata(path string, r *bufio.Reader) (Entry, error) {
	header, err := frontmatter(r)
	if err != nil {
		return Entry{}, err
	}
	var node yaml.Node
	if yaml.Unmarshal([]byte(header), &node) != nil || len(node.Content) != 1 || node.Content[0].Kind != yaml.MappingNode {
		return Entry{}, errors.New("invalid Agent Skills YAML metadata")
	}
	fields := node.Content[0].Content
	for i := 0; i < len(fields); i += 2 {
		key, value := fields[i].Value, fields[i+1]
		switch key {
		case "name", "description", "license", "compatibility", "allowed-tools":
			if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
				return Entry{}, fmt.Errorf("metadata %s must be a string", key)
			}
			if key == "compatibility" && strings.TrimSpace(value.Value) == "" {
				return Entry{}, errors.New("compatibility must not be empty when supplied")
			}
		case "metadata":
			if value.Kind != yaml.MappingNode {
				return Entry{}, errors.New("metadata must map string keys to string values")
			}
			for _, item := range value.Content {
				if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
					return Entry{}, errors.New("metadata must map string keys to string values")
				}
			}
		}
	}
	var e Entry
	if err := node.Decode(&e); err != nil {
		return e, errors.New("invalid Agent Skills YAML metadata")
	}
	if !skillName.MatchString(e.Name) || len(e.Name) > 64 || e.Name != filepath.Base(filepath.Dir(path)) {
		return e, errors.New("name must match its directory and use 1..64 lowercase letters, digits and single hyphens")
	}
	if strings.TrimSpace(e.Description) == "" || utf8.RuneCountInString(e.Description) > 1024 || !utf8.ValidString(e.Description) {
		return e, errors.New("description must contain 1..1024 characters")
	}
	if utf8.RuneCountInString(e.Compatibility) > 500 {
		return e, errors.New("compatibility must contain at most 500 characters")
	}
	return e, nil
}

func frontmatter(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "---" {
		return "", errors.New("SKILL.md requires YAML frontmatter")
	}
	var header strings.Builder
	for {
		line, err = r.ReadString('\n')
		if strings.TrimSpace(line) == "---" {
			return header.String(), nil
		}
		if err != nil {
			return "", errors.New("SKILL.md frontmatter has no closing delimiter")
		}
		header.WriteString(line)
	}
}

// Load requires disambiguation rather than applying source precedence. Unknown
// metadata is portable data, not an executable registration or permission grant.
func (c *Catalog) Load(name, source string) (Capture, error) {
	var matches []Entry
	for _, e := range c.Entries {
		if e.Name == name && (source == "" || e.Source == source) {
			matches = append(matches, e)
		}
	}
	if len(matches) != 1 {
		return Capture{}, fmt.Errorf("skill %q source %q: found %d matches; select a discovered name and explicit source for duplicates", name, source, len(matches))
	}
	e := matches[0]
	info, err := os.Stat(e.Path)
	if err != nil || !info.Mode().IsRegular() {
		return Capture{}, errors.New("SKILL.md must be a readable regular file")
	}
	data, err := os.ReadFile(e.Path)
	if err != nil {
		return Capture{}, err
	}
	r := bufio.NewReader(bytes.NewReader(data))
	current, err := parseMetadata(e.Path, r)
	if err != nil {
		return Capture{}, err
	}
	current.Source, current.Path, current.Origins = e.Source, e.Path, e.Origins
	body, err := io.ReadAll(r)
	if err != nil {
		return Capture{}, err
	}
	if !utf8.Valid(body) {
		return Capture{}, errors.New("skill instructions must be UTF-8")
	}
	hash := sha256.Sum256(data)
	return Capture{Entry: current, Directory: filepath.Dir(e.Path), Text: string(body), SHA256: hex.EncodeToString(hash[:])}, nil
}

// Instructions identifies the asset base without changing the conversation cwd.
func (c Capture) Instructions() string {
	return fmt.Sprintf("Skill %s (source %q, SKILL.md %q). Resolve skill-relative files from %q; use absolute paths or an explicit bash cwd. Tool permissions are unchanged. Missing tools or programs must be reported, not installed or activated automatically.\n\n%s", c.Name, c.Source, c.Path, c.Directory, c.Text)
}
