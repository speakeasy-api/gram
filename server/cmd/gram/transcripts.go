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
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

// configureTranscripts wires the writer and the readers of chat messages to
// the transcript mode each project has in the database, which staff set on the
// admin page. Startup never backfills or migrates old messages. A nil writer is
// a process that only reads chat messages: it opens transcripts that a writing
// process sealed, so it provisions no keys. Without organization encryption a
// project that keeps transcripts cannot be sealed or opened here, so its reads
// go through the plaintext guard and its writes fail.
//
// The returned stop ends the transcript key refresh and waits for a refresh
// in progress. Run it after the process drains, so requests still in flight
// keep a warm key, and before the database pool closes. It is never nil.
func configureTranscripts(ctx context.Context, c *cli.Context, db *pgxpool.Pool, writer *chat.ChatMessageWriter, orgEncryption orgEncryptionDeps, logger *slog.Logger, tracerProvider trace.TracerProvider, meterProvider metric.MeterProvider) (*transcriptstore.Transcripts, func(context.Context) error, error) {
	var none *transcriptstore.Transcripts
	noStop := func(context.Context) error { return nil }
	if orgEncryption.Service == nil {
		// The old startup path refused this too: the listed projects would get
		// no mode row here and keep writing plaintext.
		if writer != nil && len(c.StringSlice(chatTranscriptShadowProjectIDsFlag)) > 0 {
			return none, noStop, errors.New("chat transcript shadow projects are configured, but organization encryption is not")
		}
		transcripts, err := configureReadOnlyTranscripts(c, logger, meterProvider)
		if err != nil {
			return none, noStop, err
		}
		if writer != nil {
			writer.WithTranscripts(transcripts)
		}
		return transcripts, noStop, nil
	}
	if writer != nil && orgEncryption.Provisioner == nil {
		return none, noStop, errors.New("encrypted chat transcripts require organization encryption service and provisioner")
	}
	if db == nil {
		return none, noStop, errors.New("encrypted chat transcripts require a database")
	}
	store, err := transcriptstore.New(db, orgEncryption.Service, logger, tracerProvider, meterProvider)
	if err != nil {
		return none, noStop, fmt.Errorf("create chat transcript store: %w", err)
	}
	transcripts := transcriptstore.NewTranscripts(store)
	if writer == nil {
		return transcripts, noStop, nil
	}
	// Seed before the process writes, so no listed project writes a message
	// without a transcript.
	if err := seedTranscriptShadowProjects(ctx, c, db); err != nil {
		return none, noStop, err
	}
	// The first seal for a project provisions its organization's key.
	writer.WithTranscripts(transcripts.WithProvisioner(func(ctx context.Context, organizationID string) error {
		return orgEncryption.Provisioner.EnsureUseCase(ctx, organizationID, orgencryption.UseCaseChatTranscripts, orgencryption.SystemActor())
	}))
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

// seedTranscriptShadowProjects stores shadow mode for the projects of
// transcriptShadowSeedFlag. Its errors leave out the configured values.
func seedTranscriptShadowProjects(ctx context.Context, c *cli.Context, db *pgxpool.Pool) error {
	values := c.StringSlice(chatTranscriptShadowProjectIDsFlag)
	projectIDs := make([]uuid.UUID, 0, len(values))
	for i, value := range values {
		id, err := uuid.Parse(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("invalid chat transcript shadow project UUID at position %d", i+1)
		}
		projectIDs = append(projectIDs, id)
	}
	if err := transcriptstore.SeedShadow(ctx, db, projectIDs); err != nil {
		return fmt.Errorf("configure encrypted chat transcripts: %w", err)
	}
	return nil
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

// newReaderTranscripts builds Transcripts, and the organization encryption
// they need, for a process that reads chat messages but never writes them.
func newReaderTranscripts(ctx context.Context, c *cli.Context, db *pgxpool.Pool, logger *slog.Logger, tracerProvider trace.TracerProvider, meterProvider metric.MeterProvider) (*transcriptstore.Transcripts, error) {
	orgEncryption, err := newOrgEncryption(ctx, logger, c, db, newGCPIdentity(ctx, logger, c), newAuditLogger(), meterProvider)
	if err != nil {
		return nil, err
	}
	// A reader seals nothing, so it keeps no key warm and has nothing to stop.
	transcripts, _, err := configureTranscripts(ctx, c, db, nil, orgEncryption, logger, tracerProvider, meterProvider)
	return transcripts, err
}

// configureReadOnlyTranscripts is for a process that reads chat messages but
// has no transcript store. It knows which projects keep transcripts, so a read
// for one of them is reported (an error log and
// chat.transcript_shadow.plaintext_reads) instead of silently serving
// plaintext. A shadow read fails in local development and is served elsewhere;
// an encrypted read always fails, since its plaintext is empty.
func configureReadOnlyTranscripts(c *cli.Context, logger *slog.Logger, meterProvider metric.MeterProvider) (*transcriptstore.Transcripts, error) {
	strict := c.String("environment") == "local"
	transcripts, err := transcriptstore.NewReadOnlyTranscripts().WithPlaintextGuard(logger, meterProvider, strict)
	if err != nil {
		return nil, fmt.Errorf("configure read-only chat transcripts: %w", err)
	}
	return transcripts, nil
}
