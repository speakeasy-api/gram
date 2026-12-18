package gram

import (
	"context"
	"flag"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/fixturerepo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func newTranscriptCLIContextIn(t *testing.T, environment string) *cli.Context {
	t.Helper()
	return newOrgEncryptionCLIContext(t, map[string]string{"environment": environment})
}

func transcriptDatabase(t *testing.T, name string) *pgxpool.Pool {
	t.Helper()
	infra, cleanup, err := testenv.Launch(t.Context(), testenv.LaunchOptions{Postgres: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	db, err := infra.CloneTestDatabase(t, name)
	require.NoError(t, err)
	return db
}

// transcriptProject creates a project and stores its mode; "" is plaintext.
func transcriptProject(t *testing.T, db *pgxpool.Pool, mode string) uuid.UUID {
	t.Helper()
	org, id := "org_"+uuid.NewString(), uuid.New()
	q := fixturerepo.New(db)
	_, err := q.CreateOrganization(t.Context(), org)
	require.NoError(t, err)
	_, err = q.CreateProject(t.Context(), id, org)
	require.NoError(t, err)
	if mode == "" {
		return id
	}
	_, err = q.SetTranscriptMode(t.Context(), mode, id)
	require.NoError(t, err)
	return id
}

func TestSeedTranscriptShadowProjects(t *testing.T) {
	t.Parallel()
	db := transcriptDatabase(t, "transcript_seed")
	listed, encrypted, unlisted := transcriptProject(t, db, ""), transcriptProject(t, db, "encrypted"), transcriptProject(t, db, "")
	c := newTranscriptSeedContext(t, " "+listed.String(), encrypted.String())
	require.NoError(t, seedTranscriptShadowProjects(t.Context(), c, db))
	require.NoError(t, seedTranscriptShadowProjects(t.Context(), c, db), "every process seeds at startup")

	transcripts := transcriptstore.NewReadOnlyTranscripts()
	for id, want := range map[uuid.UUID]transcriptstore.Mode{listed: transcriptstore.ModeShadow, encrypted: transcriptstore.ModeEncrypted, unlisted: transcriptstore.ModePlaintext} {
		mode, err := transcripts.CurrentMode(t.Context(), db, id)
		require.NoError(t, err)
		require.Equal(t, want, mode)
	}
}

func TestSeedTranscriptShadowProjectsRejectsABadList(t *testing.T) {
	t.Parallel()
	err := seedTranscriptShadowProjects(t.Context(), newTranscriptSeedContext(t, uuid.NewString(), "not-a-project"), nil)
	require.ErrorContains(t, err, "position 2")
	require.NotContains(t, err.Error(), "not-a-project")
	require.NoError(t, seedTranscriptShadowProjects(t.Context(), newTranscriptSeedContext(t), nil), "an empty list seeds nothing")
}

func newTranscriptSeedContext(t *testing.T, values ...string) *cli.Context {
	t.Helper()
	set := flag.NewFlagSet("test", flag.ContinueOnError)
	list := transcriptShadowSeedFlag()
	list.EnvVars = nil // A list in the developer's environment must not leak in.
	require.NoError(t, list.Apply(set))
	for _, value := range values {
		require.NoError(t, set.Set(chatTranscriptShadowProjectIDsFlag, value))
	}
	return cli.NewContext(cli.NewApp(), set, nil)
}

// oneRowDB answers every query but the mode lookup with one row of zero
// values, so a store read reaches the step that opens transcripts without a
// message.
type oneRowDB struct{ *pgxpool.Pool }

func (db oneRowDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &oneRow{next: true}, nil
}

type oneRow struct{ next bool }

func (r *oneRow) Close()                                       {}
func (r *oneRow) Err() error                                   { return nil }
func (r *oneRow) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *oneRow) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *oneRow) Scan(...any) error                            { return nil }
func (r *oneRow) Values() ([]any, error)                       { return nil, nil }
func (r *oneRow) RawValues() [][]byte                          { return nil }
func (r *oneRow) Conn() *pgx.Conn                              { return nil }
func (r *oneRow) Next() bool {
	next := r.next
	r.next = false
	return next
}

// openOne reads one message of a project through a store read that opens
// transcripts.
func openOne(t *testing.T, db *pgxpool.Pool, transcripts *transcriptstore.Transcripts, projectID uuid.UUID) error {
	t.Helper()
	_, err := transcripts.ListChatMessagesForMatch(t.Context(), oneRowDB{db}, projectID, uuid.New(), 0)
	return err //nolint:wrapcheck // the test checks the store's own error.
}

func TestReadOnlyTranscriptsStrictInLocalDevelopment(t *testing.T) {
	t.Parallel()
	db := transcriptDatabase(t, "transcript_guard")
	plaintext, shadow, encrypted := transcriptProject(t, db, ""), transcriptProject(t, db, "shadow"), transcriptProject(t, db, "encrypted")

	local, err := configureReadOnlyTranscripts(newTranscriptCLIContextIn(t, "local"), testenv.NewLogger(t), testenv.NewMeterProvider(t))
	require.NoError(t, err)
	require.ErrorIs(t, openOne(t, db, local, shadow), transcriptstore.ErrPlaintextRead, "local development rejects the plaintext read")
	require.NoError(t, openOne(t, db, local, plaintext))
	require.False(t, local.KeepsTranscripts(t.Context(), db, shadow), "a read-only process cannot open transcripts")

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	prod, err := configureReadOnlyTranscripts(newTranscriptCLIContextIn(t, "prod"), testenv.NewLogger(t), provider)
	require.NoError(t, err)
	require.NoError(t, openOne(t, db, prod, shadow), "production serves the shadow read, logged and counted")
	require.ErrorIs(t, openOne(t, db, prod, encrypted), transcriptstore.ErrPlaintextRead, "an encrypted project has no plaintext to serve")

	var collected metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &collected))
	var points []metricdata.DataPoint[int64]
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "chat.transcript_shadow.plaintext_reads" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			points = sum.DataPoints
		}
	}
	require.Len(t, points, 2)
	for _, point := range points {
		require.Equal(t, int64(1), point.Value)
	}
	require.ElementsMatch(t, []attribute.Set{
		attribute.NewSet(attr.ProjectID(shadow.String()), attr.TranscriptShadowReader("ListChatMessagesForMatch"), attr.Outcome("unopened")),
		attribute.NewSet(attr.ProjectID(encrypted.String()), attr.TranscriptShadowReader("ListChatMessagesForMatch"), attr.Outcome("unopened")),
	}, []attribute.Set{points[0].Attributes, points[1].Attributes})
}

func TestTranscriptsFallBackWithoutOrgEncryption(t *testing.T) {
	t.Parallel()
	db := transcriptDatabase(t, "transcript_fallback")
	encrypted := transcriptProject(t, db, "encrypted")
	transcripts, stop, err := configureTranscripts(t.Context(), newTranscriptCLIContextIn(t, "local"), db, nil, orgEncryptionDeps{}, testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t))
	require.NoError(t, err)
	require.NoError(t, stop(t.Context()))
	require.False(t, transcripts.KeepsTranscripts(t.Context(), db, encrypted), "without organization encryption it cannot open transcripts")
	require.ErrorIs(t, openOne(t, db, transcripts, encrypted), transcriptstore.ErrPlaintextRead, "so its reads go through the guard")
}

// A writer without organization encryption cannot honor a shadow list, so it
// refuses to start rather than write plaintext for the listed projects.
func TestTranscriptsRejectAShadowListWithoutOrgEncryption(t *testing.T) {
	t.Parallel()
	writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), nil, nil)
	t.Cleanup(func() { require.NoError(t, shutdown(context.Background())) })
	c := newTranscriptSeedContext(t, uuid.NewString())
	_, _, err := configureTranscripts(t.Context(), c, nil, writer, orgEncryptionDeps{}, testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t))
	require.ErrorContains(t, err, "organization encryption is not")

	_, stop, err := configureTranscripts(t.Context(), newTranscriptSeedContext(t), nil, writer, orgEncryptionDeps{}, testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t))
	require.NoError(t, err, "without a list it starts")
	require.NoError(t, stop(t.Context()))
}

// stop cancels the key refresh and waits for it to return, so the refresh
// does not use the pool after the caller closes it.
func TestStopKeepWarmWaitsForTheRefresh(t *testing.T) {
	t.Parallel()
	warmCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	release := make(chan struct{})
	go func() {
		defer close(done)
		<-warmCtx.Done()
		<-release
	}()
	stop := stopKeepWarm(cancel, done)

	short, cancelShort := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancelShort()
	require.ErrorIs(t, stop(short), context.DeadlineExceeded)

	close(release)
	require.NoError(t, stop(t.Context()))
}
