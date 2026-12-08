package assembly

import (
	"encoding/json"
	"errors"
	"flag"
	"io"

	"github.com/kybernata/ky/asset"
)

// selfDescription is the registry entry's schema for the one binary that
// answers: the shared facts plus `executable` in place of `binaries`.
type selfDescription struct {
	applicationFacts
	Executable registryBinary `json:"executable"`
}

// describePaths answers `<name> paths --json` before configuration is loaded,
// so a broken config cannot hide where the config lives. It resolves paths
// from the asset options alone and opens no store, registry, runtime
// directory, provider or MCP connection.
func describePaths(args []string, options asset.Options, kind string, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("paths", flag.ContinueOnError)
	flags.SetOutput(stderr)
	asJSON := flags.Bool("json", false, "print the self-description as one JSON document (required)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || !*asJSON {
		return errors.New("paths requires --json and no positional arguments")
	}
	resolver, err := asset.New(options)
	if err != nil {
		return err
	}
	root, err := stateHome()
	if err != nil {
		return err
	}
	description := selfDescription{
		applicationFacts: describeApplication(options.Name, resolver, root),
		Executable:       registryBinary{Path: invokedExecutable(), Frontend: kind},
	}
	return json.NewEncoder(out).Encode(description)
}
