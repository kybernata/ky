package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/kybernata/ky/internal/harness"
)

func debugRecentErrors(ctx context.Context, args []string, directory string, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("debug-recent-errors", flag.ContinueOnError)
	flags.SetOutput(stderr)
	store := flags.String("store", directory, "existing history directory (read-only)")
	session := flags.String("session", "", "restrict to one conversation ID")
	limit := flags.Int("limit", 10, "maximum error records, newest first (not distinct incidents)")
	neighbors := flags.Int("context", 2, "records before and after each error, plus input/attempt evidence")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional argument; use debug-recent-errors --help")
	}
	export, err := harness.ExportRecentErrors(ctx, *store, *session, *limit, *neighbors)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(stderr, export.Warning); err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(export)
}
