// Command xy is a reference branded client, not a private company application.
package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/kybernata/ky/app"
	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/assets"
)

//go:embed config.default.yaml prompts company examples
var defaults embed.FS

func main() {
	err := app.Run(context.Background(), os.Args[1:], app.Spec{
		Assets: asset.Options{Name: "xy", Embedded: []asset.Layer{{Name: "xy", FS: defaults}, {Name: "ky", FS: assets.FS}}},
		Extend: extend,
	})
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "xy:", err)
		os.Exit(1)
	}
}

func extend(s app.Services) (app.Extensions, error) {
	var settings struct {
		Company struct {
			Context string `yaml:"context"`
		} `yaml:"company"`
	}
	if err := s.Config.Decode(&settings); err != nil {
		return app.Extensions{}, err
	}
	return app.Extensions{
		Compose: func(_ context.Context, input app.RunContext) (app.Context, error) {
			a, err := s.Assets.Read(settings.Company.Context)
			if err != nil {
				return app.Context{}, err
			}
			input.Base.Documents = append(input.Base.Documents, app.Document{Name: "company reference", Text: string(a.Bytes), Source: a.Source, Path: a.Path})
			return input.Base, nil
		},
		Tools: []app.Tool{{
			Name:        "company_part",
			Description: "Read a sample company part description by ID. This example contains fictional parts, not live inventory.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`),
			Run: func(ctx context.Context, call app.Call) (string, error) {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				var args struct{ ID string }
				decoder := json.NewDecoder(bytes.NewReader(call.Arguments))
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&args); err != nil {
					return "", err
				}
				if args.ID == "" {
					return "", errors.New("id is required")
				}
				a, err := s.Assets.Read("company/parts.json")
				if err != nil {
					return "", err
				}
				var parts map[string]string
				if err := json.Unmarshal(a.Bytes, &parts); err != nil {
					return "", err
				}
				part, found := parts[args.ID]
				if !found {
					return "", fmt.Errorf("unknown sample part %q", args.ID)
				}
				return part, nil
			},
		}},
	}, nil
}
