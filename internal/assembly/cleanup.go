package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"path/filepath"

	"github.com/kybernata/ky/internal/harness"
)

func cleanupRuntime(ctx context.Context, args []string, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("cleanup-runtime", flag.ContinueOnError)
	flags.SetOutput(stderr)
	directory := flags.String("directory", "", "absolute native discovery directory; never created")
	after := flags.String("after", "", "opaque next value from an earlier capped pass")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || !filepath.IsAbs(*directory) {
		return errors.New("cleanup-runtime requires --directory with an absolute path and no positional arguments")
	}
	result, err := harness.CleanupRuntime(ctx, *directory, *after)
	if encodeErr := json.NewEncoder(out).Encode(result); encodeErr != nil {
		return encodeErr
	}
	return err
}
