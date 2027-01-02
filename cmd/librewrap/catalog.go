package main

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/hzcht/librewrap/internal/catalog"
)

// runCatalog enriches docs/providers.json from a local models.dev api.json
// snapshot. It never touches the network, config or secrets.
func runCatalog(w io.Writer, opts cliOptions) error {
	if opts.catalogFrom == "" {
		return fmt.Errorf("catalog enrich requires --from <models.dev api.json path>")
	}
	feedData, err := os.ReadFile(opts.catalogFeed) // #nosec G304 -- operator-selected feed path.
	if err != nil {
		return fmt.Errorf("read provider feed %q: %w", opts.catalogFeed, err)
	}
	snapshotData, err := os.ReadFile(opts.catalogFrom) // #nosec G304 -- operator-selected snapshot path.
	if err != nil {
		return fmt.Errorf("read models.dev snapshot %q: %w", opts.catalogFrom, err)
	}
	out, stats, err := catalog.Enrich(feedData, snapshotData, time.Now())
	if err != nil {
		return err
	}
	if opts.catalogOut == "" {
		_, err = w.Write(out)
		return err
	}
	if err := os.WriteFile(opts.catalogOut, out, 0o644); err != nil { // #nosec G304 G306 G703 -- operator-selected output path; docs feed is public metadata.
		return fmt.Errorf("write enriched feed %q: %w", opts.catalogOut, err)
	}
	_, err = fmt.Fprintf(w, "catalog: enriched %d/%d models across %d providers -> %s\n",
		stats.MatchedModels, stats.Models, stats.MatchedProviders, opts.catalogOut)
	return err
}
