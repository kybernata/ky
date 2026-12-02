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

func retainedHistory(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("retained-history", flag.ContinueOnError)
	flags.SetOutput(stderr)
	store := flags.String("store", "", "absolute existing history directory; never created or migrated")
	conversation := flags.String("conversation", "", "native conversation ID; omitted lists saved metadata")
	summaries := flags.Bool("summaries", false, "read qualified conversation targets as JSON from stdin; return exact discovery summaries")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || !filepath.IsAbs(*store) {
		return errors.New("retained-history requires an absolute --store and no positional arguments")
	}
	if *summaries {
		if *conversation != "" {
			return errors.New("summaries and conversation are mutually exclusive")
		}
		// Match the existing reader transport bound, not a conversation quota.
		b, err := io.ReadAll(io.LimitReader(in, (64<<20)+1))
		if err != nil {
			return err
		}
		var request harness.RetainedSummaryRequest
		if len(b) > 64<<20 || json.Unmarshal(b, &request) != nil {
			return errors.New("invalid or oversized retained summary request")
		}
		v, err := harness.ReadRetainedSummaries(ctx, *store, request)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(v)
	}
	v, err := harness.ReadRetained(ctx, *store, *conversation)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(v)
}
