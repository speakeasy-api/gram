// Package demoseed provisions the shared demo organization
// (constants.DemoOrganizationID). The seed is Go code compiled into the server
// binary, so the daily `gram demo-seed` run always applies the seed that
// shipped with the current deploy — no migrations, no runtime file fetches.
// Authoring docs live in seed/demo/.
package demoseed

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/demoseed/fixture/fixtureauth"
	"github.com/speakeasy-api/gram/server/internal/demoseed/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

//go:embed openapi.yaml
var openapiDocTemplate []byte

// openapiFixturePlaceholder stands for the hosted MCP fixture in openapi.yaml.
const openapiFixturePlaceholder = "https://speakeasy.example.com/rpc/demoseed"

const (
	clickHouseDeleteVisibilityTimeout = 30 * time.Second
	clickHouseDeleteVisibilityPoll    = 250 * time.Millisecond
	demoSeedLockCleanupTimeout        = 5 * time.Second
)

// Run replaces the data for spec's tenant while holding the shared advisory
// lock. The Postgres seed runs in one transaction, so a failed run leaves the
// previous data in place; each statement in it gets its own statement
// timeout. Committed before it (prepareEncryption), and kept when it fails:
// the tenant's organization row and, where the process starts transitions,
// the first transitions of its OAuth use cases with the organization's
// encryption configuration, data keys and audit events. The
// tenant's typed auth fixtures and grants are written in that transaction,
// and checked after it commits. The ClickHouse seed then deletes both source
// rows and materialized-view targets before its inserts incrementally
// repopulate the summaries.
//
// enc stores the seeded client secrets and session tokens the way the
// product does, so they follow the tenant's organization encryption state.
//
// Pass DefaultSpec() for the shared production demo org.
func Run(ctx context.Context, logger *slog.Logger, db *pgxpool.Pool, ch driver.Conn, blob assets.BlobStore, enc Encryption, assistantIssuerURL, serverURL string, spec Spec) error {
	return runAt(ctx, logger, db, ch, blob, enc, assistantIssuerURL, serverURL, spec, time.Time{})
}

// runAt is Run with the seed clock pinned to now; the zero time means the
// Postgres transaction time. The generated rows, and how many there are, are
// a function of that clock, so two runs at the same clock produce the same
// row set.
func runAt(ctx context.Context, logger *slog.Logger, db *pgxpool.Pool, ch driver.Conn, blob assets.BlobStore, enc Encryption, assistantIssuerURL, serverURL string, spec Spec, now time.Time) error {
	logger = logger.With(attr.SlogComponent("demoseed"), attr.SlogOrganizationID(spec.OrgID))

	if err := spec.Validate(); err != nil {
		return err
	}

	// The advisory lock holds one connection for the whole run, and the
	// typed upstream auth diagnostics acquire another while it is held.
	if db.Config().MaxConns < 2 {
		return fmt.Errorf("demo seed needs a postgres pool of at least 2 connections, got %d", db.Config().MaxConns)
	}

	// Reference data only; the decision backfill would touch other organizations.
	if err := catalogseed.EnsureCatalog(ctx, db); err != nil {
		return fmt.Errorf("ensure AI catalog before demo seed: %w", err)
	}
	catalog, err := aivendors.Load(ctx, db, logger, aitargets.ValidateCatalog)
	if err != nil {
		return fmt.Errorf("load AI catalog before demo seed: %w", err)
	}

	return withSeedLock(ctx, logger, db, func(conn *pgxpool.Conn) error {
		s, err := seedPostgres(ctx, logger, conn, blob, enc, assistantIssuerURL, serverURL, spec, catalog, now)
		if err != nil {
			return err
		}
		logger.InfoContext(ctx, "demo seed applied to postgres")

		if err := upstreamAuthReadiness(ctx, logger, db, spec.OrgID); err != nil {
			return fmt.Errorf("check demo seed upstream auth: %w", err)
		}
		logger.InfoContext(ctx, "demo seed typed upstream auth ready")

		if err := s.runClickHouse(ctx, ch); err != nil {
			return fmt.Errorf("apply demo seed to clickhouse: %w", err)
		}
		logger.InfoContext(ctx, "demo seed applied to clickhouse")
		return nil
	})
}

// withSeedLock runs fn while this session holds the shared demo seed advisory
// lock, on the connection that holds it. It refuses to run when another
// session holds the lock.
func withSeedLock(ctx context.Context, logger *slog.Logger, db *pgxpool.Pool, fn func(conn *pgxpool.Conn) error) (retErr error) {
	conn, err := db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire postgres connection: %w", err)
	}

	const lockName = "gram-demo-seed"
	lockQueries := repo.New(conn)
	locked, err := lockQueries.TryAcquireSeedLock(ctx, lockName)
	if err != nil {
		// Cancellation can surface after PostgreSQL acquired the session lock.
		// Destroy the uncertain session instead of returning it to the pool.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), demoSeedLockCleanupTimeout)
		defer cancel()
		if closeErr := conn.Hijack().Close(cleanupCtx); closeErr != nil {
			logger.ErrorContext(cleanupCtx, "close uncertain demo seed lock session", attr.SlogError(closeErr))
		}
		return fmt.Errorf("acquire demo seed advisory lock: %w", err)
	}
	if !locked {
		conn.Release()
		return errors.New("another demo seed run holds the advisory lock; refusing to run concurrently")
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), demoSeedLockCleanupTimeout)
		defer cancel()

		unlocked, unlockErr := lockQueries.ReleaseSeedLock(unlockCtx, lockName)
		if unlockErr == nil && unlocked {
			conn.Release()
			return
		}
		if unlockErr == nil {
			unlockErr = errors.New("demo seed advisory lock was not held by this session")
		}
		logger.ErrorContext(unlockCtx, "release demo seed advisory lock", attr.SlogError(unlockErr))
		if closeErr := conn.Hijack().Close(unlockCtx); closeErr != nil {
			logger.ErrorContext(unlockCtx, "close demo seed lock session", attr.SlogError(closeErr))
		}
		retErr = errors.Join(retErr, fmt.Errorf("release demo seed advisory lock: %w", unlockErr))
	}()

	return fn(conn)
}

// txBeginner starts a transaction. Run passes the *pgxpool.Conn that holds the
// advisory lock, so the seed runs inside the locked session; tests pass the
// *pgxpool.Pool.
type txBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// seedPostgres runs the Postgres seed for spec in one transaction on db, so a
// failed run leaves the previous data in place. It returns the seeder, whose
// clock the ClickHouse seed reuses. A zero now takes the clock from the
// transaction time.
func seedPostgres(ctx context.Context, logger *slog.Logger, db txBeginner, blob assets.BlobStore, enc Encryption, assistantIssuerURL, serverURL string, spec Spec, catalog *aivendors.Snapshot, now time.Time) (*seeder, error) {
	if err := enc.validate(); err != nil {
		return nil, err
	}
	assistantIssuer := strings.TrimRight(assistantIssuerURL, "/")
	if assistantIssuer == "" {
		return nil, errors.New("demo seed needs the deployment's assistant trigger issuer origin")
	}
	server, err := parseServerURL(serverURL)
	if err != nil {
		return nil, err
	}
	if err := prepareEncryption(ctx, db, enc, spec); err != nil {
		return nil, err
	}
	s := &seeder{spec: spec, catalog: catalog, enc: enc, assistantIssuer: assistantIssuer, serverURL: server, tx: nil, q: nil, logger: logger, now: now, signalSequences: nil}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		s.tx = tx
		s.q = repo.New(tx)
		if err := s.runPostgres(ctx); err != nil {
			return err
		}
		if err := seedUpstreamAuthGrants(ctx, tx, spec.OrgID); err != nil {
			return fmt.Errorf("seed typed upstream grants: %w", err)
		}
		return s.uploadOpenAPIDoc(ctx, blob)
	}); err != nil {
		return nil, fmt.Errorf("apply demo seed to postgres: %w", err)
	}
	return s, nil
}

// uploadOpenAPIDoc places the Sources page's "OpenAPI Specification" blob,
// which SQL alone cannot: it writes the embedded spec through the asset store
// (fs locally, GCS in prod) and points the seeded assets row at it.
func (s *seeder) uploadOpenAPIDoc(ctx context.Context, blob assets.BlobStore) error {
	objURL, openapiDoc, docSHA, err := writeOpenAPIDoc(ctx, blob, s.spec.OrgSlug, s.serverURL)
	if err != nil {
		return err
	}
	if err := s.q.PointAssetAtUpload(ctx, repo.PointAssetAtUploadParams{
		Url:           objURL.String(),
		Sha256:        conv.ToPGText(hex.EncodeToString(docSHA[:])),
		ContentLength: int64(len(openapiDoc)),
		ID:            s.assetID(),
		ProjectID:     s.projectID(),
	}); err != nil {
		return fmt.Errorf("point demo assets row at the uploaded spec: %w", err)
	}
	s.logger.InfoContext(ctx, "demo openapi asset uploaded")
	return nil
}

// writeOpenAPIDoc writes the organization's copy of the embedded spec and
// returns its object URL, bytes and sha256. The object path includes the
// sha256 because BlobStore.Write only creates: on GCS it keeps an existing
// object and reports success, so a fixed path would keep the first document
// ever written while the assets row records the new one's hash and length.
func writeOpenAPIDoc(ctx context.Context, blob assets.BlobStore, orgSlug string, serverURL *url.URL) (*url.URL, []byte, [sha256.Size]byte, error) {
	// The document's OAuth flow names the MCP fixture this deployment hosts.
	doc := bytes.ReplaceAll(openapiDocTemplate, []byte(openapiFixturePlaceholder), []byte(fixtureauth.BaseURL(serverURL)))
	docSHA := sha256.Sum256(doc)
	objectPath := fmt.Sprintf("demoseed/%s-%s-openapi.yaml", orgSlug, hex.EncodeToString(docSHA[:]))
	w, objURL, err := blob.Write(ctx, objectPath, "application/x-yaml", int64(len(doc)))
	if err != nil {
		return nil, nil, docSHA, fmt.Errorf("open demo openapi asset for writing: %w", err)
	}
	if _, err := w.Write(doc); err != nil {
		defer o11y.NoLogDefer(w.Close)
		return nil, nil, docSHA, fmt.Errorf("write demo openapi asset: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, nil, docSHA, fmt.Errorf("finalize demo openapi asset: %w", err)
	}
	return objURL, doc, docSHA, nil
}

func waitForClickHouseDelete(
	ctx context.Context,
	timeout time.Duration,
	pollInterval time.Duration,
	countRows func(context.Context) (uint64, error),
) error {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		remaining, err := countRows(waitCtx)
		if err != nil {
			return fmt.Errorf("check demo delete visibility: %w", err)
		}
		if remaining == 0 {
			return nil
		}

		select {
		case <-waitCtx.Done():
			return fmt.Errorf("wait for demo delete visibility with %d rows remaining: %w", remaining, context.Cause(waitCtx))
		case <-ticker.C:
		}
	}
}

// parseServerURL reads the deployment's own URL. It hosts the MCP fixture the
// seeded servers reach and serves the seeded clients' metadata documents, so
// it must be an absolute HTTPS origin, or plain HTTP on a loopback host for
// local development.
func parseServerURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.Hostname() == "" {
		return nil, fmt.Errorf("demo seed needs the deployment's server URL (GRAM_SERVER_URL), got %q", raw)
	}
	if u.User != nil {
		return nil, fmt.Errorf("demo seed server URL %q must not carry credentials", u.Redacted())
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopbackHost(u.Hostname())) {
		return nil, fmt.Errorf("demo seed server URL %q must be HTTPS", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("demo seed server URL %q must be an origin", raw)
	}
	return u, nil
}
