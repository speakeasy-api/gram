package gram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/chat"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

// transcriptProjects are the projects that keep encrypted transcripts, by
// mode.
type transcriptProjects struct {
	// shadow keeps the plaintext columns beside the transcript.
	shadow []uuid.UUID
	// encrypted keeps the protected fields only in the transcript.
	encrypted []uuid.UUID
}

func (p transcriptProjects) empty() bool {
	return len(p.shadow) == 0 && len(p.encrypted) == 0
}

func (p transcriptProjects) all() []uuid.UUID {
	return append(append(make([]uuid.UUID, 0, len(p.shadow)+len(p.encrypted)), p.shadow...), p.encrypted...)
}

// parseTranscriptProjectIDs preserves an explicit, nonempty list. Errors
// deliberately omit the supplied values.
func parseTranscriptProjectIDs(mode string, values []string) ([]uuid.UUID, error) {
	ids := make([]uuid.UUID, 0, len(values))
	seen := make(map[uuid.UUID]struct{}, len(values))
	for i, value := range values {
		id, err := uuid.Parse(strings.TrimSpace(value))
		if err != nil || id == uuid.Nil {
			return nil, fmt.Errorf("invalid chat transcript %s project UUID at position %d", mode, i+1)
		}
		if _, ok := seen[id]; !ok {
			ids = append(ids, id)
			seen[id] = struct{}{}
		}
	}
	return ids, nil
}

// readTranscriptProjectList reads one mode's list. An explicitly supplied
// blank must not silently disable the mode.
func readTranscriptProjectList(c *cli.Context, flagName, mode string) ([]uuid.UUID, error) {
	values := c.StringSlice(flagName)
	if len(values) == 0 {
		if c.IsSet(flagName) {
			return nil, fmt.Errorf("chat transcript %s mode requires explicit nonempty project UUIDs", mode)
		}
		return nil, nil
	}
	return parseTranscriptProjectIDs(mode, values)
}

// readTranscriptProjects reads both lists and refuses a project on both: a
// project has one mode.
func readTranscriptProjects(c *cli.Context) (transcriptProjects, error) {
	var none transcriptProjects
	shadow, err := readTranscriptProjectList(c, chatTranscriptShadowProjectIDsFlag, "shadow")
	if err != nil {
		return none, err
	}
	encrypted, err := readTranscriptProjectList(c, chatTranscriptEncryptedProjectIDsFlag, "encrypted")
	if err != nil {
		return none, err
	}
	inShadow := make(map[uuid.UUID]struct{}, len(shadow))
	for _, id := range shadow {
		inShadow[id] = struct{}{}
	}
	for i, id := range encrypted {
		if _, ok := inShadow[id]; ok {
			return none, fmt.Errorf("chat transcript encrypted project at position %d is also on the shadow list; a project has one mode", i+1)
		}
	}
	return transcriptProjects{shadow: shadow, encrypted: encrypted}, nil
}

// configureTranscripts puts projects in shadow or encrypted mode, from the
// lists and, when features is set, the PostHog rollout flags, and wires the
// writer to seal them. Every other project stays plaintext. Startup never
// backfills or migrates old messages, and it refuses a listed encrypted
// project whose messages are not all sealed; a flag that asks for encrypted
// mode waits for that at runtime (see transcriptstore.Transcripts.Mode). A
// nil writer is a process that only reads chat messages: it opens transcripts
// that a writing process sealed, so it provisions no keys. Without
// organization encryption a flagged project cannot be sealed or opened here,
// so its reads go through the plaintext guard and its writes fail. It returns
// nil when no list or flag can put a project in a transcript mode. With
// flags, it waits for their first definitions, up to 30 seconds, before it
// returns, so requests do not wait for them.
//
// The returned stop ends the transcript key refresh and waits for a refresh
// in progress. Run it after the process drains, so requests still in flight
// keep a warm key, and before the database pool closes. It is never nil.
func configureTranscripts(ctx context.Context, c *cli.Context, db *pgxpool.Pool, writer *chat.ChatMessageWriter, orgEncryption orgEncryptionDeps, features feature.Provider, logger *slog.Logger, tracerProvider trace.TracerProvider, meterProvider metric.MeterProvider) (*transcriptstore.Transcripts, func(context.Context) error, error) {
	var none *transcriptstore.Transcripts
	noStop := func(context.Context) error { return nil }
	projects, err := readTranscriptProjects(c)
	if err != nil {
		return none, noStop, err
	}
	if projects.empty() && features == nil {
		return none, noStop, nil
	}
	if orgEncryption.Service == nil && projects.empty() {
		transcripts, err := configureReadOnlyTranscripts(ctx, c, features, logger, meterProvider)
		if err != nil {
			return none, noStop, err
		}
		if writer != nil {
			writer.WithTranscripts(transcripts)
		}
		return transcripts, noStop, nil
	}
	if orgEncryption.Service == nil || (writer != nil && orgEncryption.Provisioner == nil) {
		return none, noStop, errors.New("encrypted chat transcripts require organization encryption service and provisioner")
	}
	if db == nil {
		return none, noStop, errors.New("encrypted chat transcripts require a database")
	}
	queries := chatrepo.New(db)
	all := projects.all()
	organizations := make([]string, 0, len(all))
	seen := make(map[string]struct{}, len(all))
	// Resolve every target before provisioning even the first organization's keys.
	for _, projectID := range all {
		org, err := queries.GetProjectOrganizationID(ctx, projectID)
		if err != nil {
			return none, noStop, fmt.Errorf("resolve chat transcript project: %w", err)
		}
		if strings.TrimSpace(org) == "" {
			return none, noStop, errors.New("chat transcript project has no organization")
		}
		if _, ok := seen[org]; !ok {
			organizations = append(organizations, org)
			seen[org] = struct{}{}
		}
	}
	// Build the store first: it can fail, and provisioning mints keys.
	store, err := transcriptstore.New(db, orgEncryption.Service, logger, tracerProvider, meterProvider)
	if err != nil {
		return none, noStop, fmt.Errorf("create chat transcript store: %w", err)
	}
	// Encrypted mode refuses every message without a current transcript, so
	// a project with one would fail its existing chats while still taking
	// writes. Refuse the configuration instead; backfill in shadow mode first.
	for i, projectID := range projects.encrypted {
		unsealed, err := store.HasUnsealedMessages(ctx, projectID)
		if err != nil {
			return none, noStop, fmt.Errorf("check chat transcript encrypted project at position %d: %w", i+1, err)
		}
		if unsealed {
			return none, noStop, fmt.Errorf("chat transcript encrypted project at position %d has messages without a current transcript; before its first encrypted activation, backfill it in shadow mode until every message is sealed; after cutover, repair the unsealed messages instead of moving it back", i+1)
		}
	}
	transcripts := transcriptstore.NewTranscripts(store, projects.shadow...).WithEncryptedProjects(projects.encrypted...).WithModeFlags(logger, features)
	// Wait for the rollout flags here, before the process serves, so no
	// request spends its deadline on it.
	transcripts.WaitForModeFlags(ctx)
	if writer == nil {
		return transcripts, noStop, nil
	}
	provision := func(ctx context.Context, organizationID string) error {
		return orgEncryption.Provisioner.EnsureUseCase(ctx, organizationID, orgencryption.UseCaseChatTranscripts, orgencryption.SystemActor())
	}
	for _, org := range organizations {
		if err := provision(ctx, org); err != nil {
			return none, noStop, fmt.Errorf("provision chat transcript encryption: %w", err)
		}
	}
	// A flag can turn on a project of an organization not provisioned above:
	// its first seal provisions it.
	writer.WithTranscripts(transcripts.WithProvisioner(provision))
	// Sealing runs inside write transactions: keep the transcript key warm so
	// a request does not wait for KMS each time the cached key expires. It
	// refreshes only keys a seal used recently, so it costs nothing while no
	// project keeps transcripts. It outlives ctx, which some processes cancel
	// before they drain, and stops when stop runs.
	warmCtx, stopWarm := context.WithCancel(context.WithoutCancel(ctx))
	warmDone := make(chan struct{})
	go func() {
		defer close(warmDone)
		orgEncryption.Service.KeepWarm(warmCtx, orgencryption.UseCaseChatTranscripts)
	}()
	return transcripts, stopKeepWarm(stopWarm, warmDone), nil
}

// stopKeepWarm returns a stop that cancels the key refresh and waits, until
// its ctx ends, for a refresh in progress to finish, so the refresh does not
// use the database pool after the caller closes it.
func stopKeepWarm(cancel context.CancelFunc, done <-chan struct{}) func(context.Context) error {
	return func(ctx context.Context) error {
		cancel()
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return fmt.Errorf("stop chat transcript key refresh: %w", ctx.Err())
		}
	}
}

// newReaderTranscripts builds Transcripts for a process that reads chat
// messages but never writes them. It builds organization encryption only when
// a list or a flag can put a project in a transcript mode, so a process
// without either needs no encryption settings.
func newReaderTranscripts(ctx context.Context, c *cli.Context, db *pgxpool.Pool, features feature.Provider, logger *slog.Logger, tracerProvider trace.TracerProvider, meterProvider metric.MeterProvider) (*transcriptstore.Transcripts, error) {
	projects, err := readTranscriptProjects(c)
	if err != nil {
		return nil, err
	}
	if projects.empty() && features == nil {
		return nil, nil
	}
	orgEncryption, err := newOrgEncryption(ctx, logger, c, db, newGCPIdentity(ctx, logger, c), newAuditLogger(), meterProvider)
	if err != nil {
		return nil, err
	}
	return configureReaderTranscripts(ctx, c, db, orgEncryption, features, logger, tracerProvider, meterProvider)
}

// configureReaderTranscripts is for a process that reads chat messages but
// never writes them (streams). With organization encryption it opens
// transcripts like any other reader, without provisioning keys. Without it,
// it falls back to read-only Transcripts, which report every read for a
// project in a transcript mode.
func configureReaderTranscripts(ctx context.Context, c *cli.Context, db *pgxpool.Pool, orgEncryption orgEncryptionDeps, features feature.Provider, logger *slog.Logger, tracerProvider trace.TracerProvider, meterProvider metric.MeterProvider) (*transcriptstore.Transcripts, error) {
	if orgEncryption.Service == nil {
		return configureReadOnlyTranscripts(ctx, c, features, logger, meterProvider)
	}
	// A reader seals nothing, so it keeps no key warm and has nothing to stop.
	transcripts, _, err := configureTranscripts(ctx, c, db, nil, orgEncryption, features, logger, tracerProvider, meterProvider)
	return transcripts, err
}

// configureReadOnlyTranscripts is for a process that reads chat messages but
// has no transcript store. It knows which projects keep transcripts, from the
// lists and the flags, so a read for one of them is reported (an error log and
// chat.transcript_shadow.plaintext_reads) instead of silently serving
// plaintext. A shadow read fails in local development and is served elsewhere;
// an encrypted read always fails, since its plaintext is empty. It returns nil
// when no list or flag can put a project in a transcript mode.
func configureReadOnlyTranscripts(ctx context.Context, c *cli.Context, features feature.Provider, logger *slog.Logger, meterProvider metric.MeterProvider) (*transcriptstore.Transcripts, error) {
	projects, err := readTranscriptProjects(c)
	if err != nil {
		return nil, err
	}
	if projects.empty() && features == nil {
		return nil, nil
	}
	strict := c.String("environment") == "local"
	transcripts, err := transcriptstore.NewReadOnlyTranscripts(projects.shadow, projects.encrypted).WithModeFlags(logger, features).WithPlaintextGuard(logger, meterProvider, strict)
	if err != nil {
		return nil, fmt.Errorf("configure read-only chat transcripts: %w", err)
	}
	transcripts.WaitForModeFlags(ctx)
	return transcripts, nil
}
