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

func retainedHistory(ctx context.Context, args []string, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("retained-history", flag.ContinueOnError)
	flags.SetOutput(stderr)
	store := flags.String("store", "", "absolute existing history directory; never created or migrated")
	conversation := flags.String("conversation", "", "native conversation ID; omitted lists saved metadata")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || !filepath.IsAbs(*store) {
		return errors.New("retained-history requires an absolute --store and no positional arguments")
	}
	v, err := harness.ReadRetained(ctx, *store, *conversation)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(v)
}
