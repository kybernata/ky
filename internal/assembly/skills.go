package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/skills"
)

func skillTools(catalog *skills.Catalog) []application.Tool {
	return []application.Tool{{
		Name:        "load_skill",
		Description: "Load a discovered Agent Skill's full instructions and source capture on demand. Use the catalog name and an explicit source when names are duplicated. Returns instructions and the absolute base directory for skill-relative assets. Does not install programs, activate servers or change tool permissions.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"source":{"type":"string"}},"required":["name"],"additionalProperties":false}`),
		Run: func(ctx context.Context, call application.Call) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var args struct {
				Name   string `json:"name"`
				Source string `json:"source"`
			}
			decoder := json.NewDecoder(strings.NewReader(string(call.Arguments)))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&args); err != nil {
				return "", errors.New("load_skill requires a name and optional source strings")
			}
			if decoder.Decode(new(any)) != io.EOF {
				return "", errors.New("load_skill requires one JSON object")
			}
			capture, err := catalog.Load(args.Name, args.Source)
			if err != nil {
				return "", err
			}
			b, err := json.Marshal(capture)
			return string(b), err
		},
	}}
}

func discoverSkills(cfg *config.Config, workspace string) (*skills.Catalog, error) {
	integrations, err := cfg.Integrations()
	if err != nil {
		return nil, err
	}
	if !integrations.Skills.Enabled || len(integrations.Skills.Sources) == 0 {
		return nil, nil
	}
	origins := map[string][]config.Origin{}
	for source := range integrations.Skills.Sources {
		origins[source] = cfg.Contributors("skills", "sources", source)
	}
	return skills.Discover(integrations.Skills, workspace, origins), nil
}
