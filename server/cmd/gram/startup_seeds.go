package gram

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/otel"

	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed"
	"github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/risk/policylifecycle"
)

// startupSeeds lists the reference data every worker keeps applied. To ship
// new data, change the seed's source in code: its Version moves and the next
// deploy applies it. To add a kind of seed, append one here.
//
// catalogueIcons stores MCP catalogue server icons; nil seeds entries
// without them. outboundOrigin is the origin admission treats as first party
// for assistant documents; nil when the caller does not configure one.
func startupSeeds(logger *slog.Logger, db *pgxpool.Pool, assetBaseURL *url.URL, catalogueIcons catalogue.IconStore, outboundOrigin *url.URL) []activities.StartupSeed {
	// The build's commit time orders catalogues, so a seed run from an
	// older build that runs late can't revert a newer build's catalogue.
	generation, stamped := catalogueGeneration(BuildCommitTime)
	return []activities.StartupSeed{
		{
			Name:    "ai-client-catalog",
			Version: catalogseed.Version(),
			Apply: func(ctx context.Context) error {
				return catalogseed.Apply(ctx, logger, db)
			},
			Timeout: 0,
		},
		{
			// Replaces the "registry-okta" seed, whose entries moved into
			// the catalogue files unchanged.
			Name:    "mcp-catalogue",
			Version: catalogueSeedVersion(catalogue.Version(), generation),
			Apply: func(ctx context.Context) error {
				validator, err := mcpregistry.LoadValidator()
				if err != nil {
					return fmt.Errorf("load registry validator: %w", err)
				}
				if !stamped {
					logger.WarnContext(ctx, "build has no commit time; its mcp catalogue syncs only over unstamped builds")
				}
				slots, err := catalogue.CodeSecretSlots()
				if err != nil {
					return fmt.Errorf("load code catalogue secret slots: %w", err)
				}
				registry := mcpregistry.New(db, validator).WithAssetBaseURL(assetBaseURL).WithSecretSlots(slots)
				if _, err := catalogue.Apply(ctx, logger, registry, catalogueIcons, generation); err != nil {
					return fmt.Errorf("apply mcp catalogue seed: %w", err)
				}
				return nil
			},
			Timeout: 0,
		},
		{
			Name:    cimdcandidates.BackfillSeedName,
			Version: cimdcandidates.BackfillSeedVersion,
			Apply: func(ctx context.Context) error {
				catalog, err := aivendors.Load(ctx, db, logger, aitargets.ValidateCatalog)
				if err != nil {
					return fmt.Errorf("load AI catalog for cimd candidate backfill: %w", err)
				}
				if _, err := cimdcandidates.Backfill(ctx, logger, db, catalog, outboundOrigin); err != nil {
					return fmt.Errorf("backfill cimd client candidates: %w", err)
				}
				return nil
			},
			Timeout: cimdcandidates.BackfillSeedTimeout,
		},
		{
			Name:    policylifecycle.OrphanRepairSeedName,
			Version: policylifecycle.OrphanRepairSeedVersion,
			Apply: func(ctx context.Context) error {
				if _, err := policylifecycle.NewCleaner(otel.GetTracerProvider(), audit.NewLogger()).RepairOrphans(ctx, db); err != nil {
					return fmt.Errorf("repair orphaned MCP risk policies: %w", err)
				}
				return nil
			},
			Timeout: 0,
		},
	}
}

// newAppSeedCommand applies the startup seeds directly, for a database
// no worker has seeded: a fresh local stack, or one restored from a backup.
func newAppSeedCommand() *cli.Command {
	return &cli.Command{
		Name:  "app-seed",
		Usage: "Apply the reference data that workers keep applied when they start (idempotent)",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "site-url", EnvVars: []string{"GRAM_SITE_URL"}, Required: true},
			&cli.StringFlag{
				Name:     "database-url",
				Usage:    "Database URL",
				EnvVars:  []string{"GRAM_DATABASE_URL"},
				Required: true,
			},
			&cli.StringSliceFlag{
				Name:  "name",
				Usage: "Apply only the named seed; repeat for several. Applies every seed when omitted",
			},
			&cli.StringFlag{
				Name:    "assets-backend",
				Usage:   "Asset storage backend (fs or gcs) for MCP catalogue server icons. When omitted, catalogue entries are seeded without them",
				EnvVars: []string{"GRAM_ASSETS_BACKEND"},
			},
			&cli.StringFlag{
				Name:    "assets-uri",
				Usage:   "Asset storage location for --assets-backend",
				EnvVars: []string{"GRAM_ASSETS_URI"},
			},
			&cli.StringFlag{
				Name:    outboundCallbackURLFlag,
				Usage:   "The deployment's outbound callback origin, so the CIMD candidate backfill excludes assistant documents only on that origin. When omitted, it excludes them on any origin",
				EnvVars: []string{"GRAM_OUTBOUND_CALLBACK_URL"},
			},
		},
		Action: func(c *cli.Context) error {
			assetBaseURL, err := parseSiteURL(c.String("site-url"))
			if err != nil {
				return fmt.Errorf("parse asset base URL: %w", err)
			}
			outboundOrigin, err := parseAppSeedOutboundOrigin(c.String(outboundCallbackURLFlag))
			if err != nil {
				return err
			}
			ctx := c.Context
			logger := PullLogger(ctx)

			db, err := newDBClient(ctx, logger, otel.GetMeterProvider(), c.String("database-url"), dbClientOptions{
				enableUnsafeLogging: false,
			})
			if err != nil {
				return fmt.Errorf("connect to postgres: %w", err)
			}
			defer db.Close()

			var catalogueIcons catalogue.IconStore
			if backend := c.String("assets-backend"); backend != "" {
				// An empty location would resolve to the working directory,
				// publishing icon URLs the API cannot read.
				if strings.TrimSpace(c.String("assets-uri")) == "" {
					return fmt.Errorf("--assets-uri is required with --assets-backend")
				}
				storage, shutdown, err := newAssetStorage(ctx, logger, assetStorageOptions{assetsBackend: backend, assetsURI: c.String("assets-uri")})
				if err != nil {
					return fmt.Errorf("initialize asset storage: %w", err)
				}
				defer o11y.LogDefer(ctx, logger, "shut down asset storage", func() error { return shutdown(ctx) })
				catalogueIcons = catalogue.NewPlatformIconStore(assets.NewPlatformService(logger, otel.GetTracerProvider(), nil, db, storage), assetBaseURL, logger)
			}

			seeds, err := selectStartupSeeds(startupSeeds(logger, db, assetBaseURL, catalogueIcons, outboundOrigin), c.StringSlice("name"))
			if err != nil {
				return err
			}
			for _, seed := range seeds {
				if err := seed.Apply(ctx); err != nil {
					return fmt.Errorf("apply startup seed %s: %w", seed.Name, err)
				}
			}
			return nil
		},
	}
}

// parseAppSeedOutboundOrigin returns nil for an empty value, and otherwise the
// origin of an absolute http(s) URL without a path.
func parseAppSeedOutboundOrigin(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse --%s: %w", outboundCallbackURLFlag, err)
	}
	if (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || (parsed.Path != "" && parsed.Path != "/") {
		return nil, fmt.Errorf("invalid --%s: must be an http(s) origin without a path", outboundCallbackURLFlag)
	}
	return &url.URL{Scheme: parsed.Scheme, Host: parsed.Host}, nil
}

// selectStartupSeeds returns every seed when names is empty, and otherwise
// the named ones in the order names gives them.
func selectStartupSeeds(seeds []activities.StartupSeed, names []string) ([]activities.StartupSeed, error) {
	if len(names) == 0 {
		return seeds, nil
	}
	known := make([]string, 0, len(seeds))
	for _, seed := range seeds {
		known = append(known, seed.Name)
	}
	selected := make([]activities.StartupSeed, 0, len(names))
	for _, name := range names {
		i := slices.Index(known, name)
		if i < 0 {
			return nil, fmt.Errorf("unknown startup seed %q; known seeds: %s", name, strings.Join(known, ", "))
		}
		selected = append(selected, seeds[i])
	}
	return selected, nil
}
