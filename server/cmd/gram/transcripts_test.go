package gram

import (
	"context"
	"flag"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func newTranscriptShadowCLIContext(t *testing.T, values map[string]string) *cli.Context {
	t.Helper()
	return newTranscriptCLIContextIn(t, "", values)
}

func newTranscriptCLIContextIn(t *testing.T, environment string, values map[string]string) *cli.Context {
	t.Helper()
	c := newOrgEncryptionCLIContext(t, map[string]string{"environment": environment})
	set := flag.NewFlagSet("transcript-shadow", flag.ContinueOnError)
	// Apply the flags without their environment variables, so a developer's
	// shell cannot change what these tests see. Parallel tests cannot use
	// t.Setenv, so the isolation lives here.
	for _, f := range transcriptFlags() {
		sliceFlag, ok := f.(*cli.StringSliceFlag)
		require.True(t, ok)
		withoutEnv := *sliceFlag
		withoutEnv.EnvVars = nil
		require.NoError(t, withoutEnv.Apply(set))
	}
	for key, value := range values {
		require.NoError(t, set.Set(key, value))
	}
	return cli.NewContext(c.App, set, c)
}

func TestTranscriptShadowDisabled(t *testing.T) {
	t.Setenv("GRAM_CHAT_TRANSCRIPT_SHADOW_PROJECT_IDS", "")
	require.NoError(t, os.Unsetenv("GRAM_CHAT_TRANSCRIPT_SHADOW_PROJECT_IDS"))
	t.Setenv("GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS", "")
	require.NoError(t, os.Unsetenv("GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS"))
	c := newTranscriptShadowCLIContext(t, nil)
	require.Empty(t, c.StringSlice(chatTranscriptShadowProjectIDsFlag))
	require.Empty(t, c.StringSlice(chatTranscriptEncryptedProjectIDsFlag))
	shadow, _, err := configureTranscripts(t.Context(), c, nil, nil, orgEncryptionDeps{}, nil, testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t))
	require.NoError(t, err)
	require.Nil(t, shadow)
	require.False(t, shadow.KeepsTranscripts(t.Context(), uuid.New()))
}

func TestTranscriptProjectIDs(t *testing.T) {
	t.Parallel()
	first := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	second := uuid.MustParse("10000000-0000-4000-8000-000000000002")
	ids, err := parseTranscriptProjectIDs("shadow", []string{first.String(), " " + second.String() + " ", first.String()})
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{first, second}, ids)
	ids, err = parseTranscriptProjectIDs("encrypted", []string{first.String()})
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{first}, ids)
	for _, value := range []string{"", " ", "not-a-uuid", uuid.Nil.String()} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			_, err := parseTranscriptProjectIDs("shadow", []string{first.String(), value})
			require.Error(t, err)
			require.NotContains(t, err.Error(), first.String())
		})
	}
}

func TestTranscriptShadowRejectsInvalidConfiguration(t *testing.T) {
	for _, name := range []string{chatTranscriptShadowProjectIDsFlag, chatTranscriptEncryptedProjectIDsFlag} {
		for _, value := range []string{"", " ", "not-a-uuid", uuid.Nil.String(), "10000000-0000-4000-8000-000000000001,"} {
			t.Run(name+"/"+value, func(t *testing.T) {
				t.Setenv("GRAM_CHAT_TRANSCRIPT_SHADOW_PROJECT_IDS", "")
				require.NoError(t, os.Unsetenv("GRAM_CHAT_TRANSCRIPT_SHADOW_PROJECT_IDS"))
				t.Setenv("GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS", "")
				require.NoError(t, os.Unsetenv("GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS"))
				c := newTranscriptShadowCLIContext(t, map[string]string{name: value})
				_, _, err := configureTranscripts(t.Context(), c, nil, nil, orgEncryptionDeps{}, nil, testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t))
				require.Error(t, err)
			})
		}
	}
}

func TestTranscriptProjectsRefuseAProjectOnBothLists(t *testing.T) {
	t.Parallel()
	both := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	other := uuid.MustParse("10000000-0000-4000-8000-000000000002")
	c := newTranscriptShadowCLIContext(t, map[string]string{
		chatTranscriptShadowProjectIDsFlag:    both.String(),
		chatTranscriptEncryptedProjectIDsFlag: other.String() + "," + both.String(),
	})
	_, err := readTranscriptProjects(c)
	require.ErrorContains(t, err, "also on the shadow list")
	require.NotContains(t, err.Error(), both.String())
	_, _, err = configureTranscripts(t.Context(), c, nil, nil, orgEncryptionDeps{}, nil, testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t))
	require.Error(t, err, "startup fails")

	c = newTranscriptShadowCLIContext(t, map[string]string{
		chatTranscriptShadowProjectIDsFlag:    both.String(),
		chatTranscriptEncryptedProjectIDsFlag: other.String(),
	})
	projects, err := readTranscriptProjects(c)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{both}, projects.shadow)
	require.Equal(t, []uuid.UUID{other}, projects.encrypted)
}

func TestEncryptedTranscriptsNeedOrganizationEncryption(t *testing.T) {
	t.Parallel()
	c := newTranscriptShadowCLIContext(t, map[string]string{chatTranscriptEncryptedProjectIDsFlag: "10000000-0000-4000-8000-000000000001"})
	_, _, err := configureTranscripts(t.Context(), c, nil, nil, orgEncryptionDeps{}, nil, testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t))
	require.ErrorContains(t, err, "organization encryption")
}

func TestTranscriptFlags(t *testing.T) {
	t.Parallel()
	names := []string{chatTranscriptShadowProjectIDsFlag, chatTranscriptEncryptedProjectIDsFlag}
	for _, item := range append(orgEncryptionFlags(), orgEncryptionServiceFlags()...) {
		for _, name := range names {
			require.NotContains(t, item.Names(), name)
		}
	}
	for _, command := range []*cli.Command{newAdminCommand(), newNetworkIngressWorkerCommand()} {
		for _, item := range command.Flags {
			for _, name := range names {
				require.NotContains(t, item.Names(), name, command.Name)
			}
		}
	}
	for _, command := range []*cli.Command{newStartCommand(), newWorkerCommand(), newMCPCommand(), newNetworkIngressServerCommand(), newStreamsCommand()} {
		for _, name := range names {
			requireFlag(t, command.Flags, name)
		}
	}
}

// oneRowDB answers every query with one row of zero values, so a store read
// reaches the step that opens transcripts without a database.
type oneRowDB struct{}

func (oneRowDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (oneRowDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &oneRow{next: true}, nil
}

func (oneRowDB) QueryRow(context.Context, string, ...any) pgx.Row { return &oneRow{next: true} }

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

// openOne reads one message of a listed project through a store read that
// opens transcripts.
func openOne(t *testing.T, transcripts *transcriptstore.Transcripts, projectID uuid.UUID) error {
	t.Helper()
	_, err := transcripts.ListChatMessagesForMatch(t.Context(), oneRowDB{}, projectID, uuid.New(), 0)
	return err //nolint:wrapcheck // the test checks the store's own error.
}

func TestReadOnlyTranscripts(t *testing.T) {
	t.Parallel()
	none, err := configureReadOnlyTranscripts(t.Context(), newTranscriptShadowCLIContext(t, nil), nil, testenv.NewLogger(t), testenv.NewMeterProvider(t))
	require.NoError(t, err)
	require.Nil(t, none, "no project keeps transcripts")

	listed := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	c := newTranscriptShadowCLIContext(t, map[string]string{chatTranscriptShadowProjectIDsFlag: listed.String()})
	transcripts, err := configureReadOnlyTranscripts(t.Context(), c, nil, testenv.NewLogger(t), testenv.NewMeterProvider(t))
	require.NoError(t, err)
	require.NotNil(t, transcripts)
	require.False(t, transcripts.KeepsTranscripts(t.Context(), listed), "a read-only process cannot open transcripts")

	_, err = configureReadOnlyTranscripts(t.Context(), newTranscriptShadowCLIContext(t, map[string]string{chatTranscriptShadowProjectIDsFlag: "not-a-uuid"}), nil, testenv.NewLogger(t), testenv.NewMeterProvider(t))
	require.Error(t, err)
}

func TestReadOnlyTranscriptsStrictInLocalDevelopment(t *testing.T) {
	t.Parallel()
	listed := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	encrypted := uuid.MustParse("10000000-0000-4000-8000-000000000002")
	values := map[string]string{chatTranscriptShadowProjectIDsFlag: listed.String(), chatTranscriptEncryptedProjectIDsFlag: encrypted.String()}

	local, err := configureReadOnlyTranscripts(t.Context(), newTranscriptCLIContextIn(t, "local", values), nil, testenv.NewLogger(t), testenv.NewMeterProvider(t))
	require.NoError(t, err)
	require.ErrorIs(t, openOne(t, local, listed), transcriptstore.ErrPlaintextRead, "local development rejects the plaintext read")

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	prod, err := configureReadOnlyTranscripts(t.Context(), newTranscriptCLIContextIn(t, "prod", values), nil, testenv.NewLogger(t), provider)
	require.NoError(t, err)
	require.NoError(t, openOne(t, prod, listed), "production serves the shadow read, logged and counted")
	require.ErrorIs(t, openOne(t, prod, encrypted), transcriptstore.ErrPlaintextRead, "an encrypted project has no plaintext to serve")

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
		attribute.NewSet(attr.ProjectID(listed.String()), attr.TranscriptShadowReader("ListChatMessagesForMatch"), attr.Outcome("unopened")),
		attribute.NewSet(attr.ProjectID(encrypted.String()), attr.TranscriptShadowReader("ListChatMessagesForMatch"), attr.Outcome("unopened")),
	}, []attribute.Set{points[0].Attributes, points[1].Attributes})

	blank := newTranscriptCLIContextIn(t, "prod", map[string]string{chatTranscriptShadowProjectIDsFlag: ""})
	_, err = configureReadOnlyTranscripts(t.Context(), blank, nil, testenv.NewLogger(t), testenv.NewMeterProvider(t))
	require.Error(t, err, "an explicitly blank list must not disable reporting")
}

func TestReaderTranscriptsFallBackWithoutOrgEncryption(t *testing.T) {
	t.Parallel()
	listed := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	c := newTranscriptCLIContextIn(t, "local", map[string]string{chatTranscriptEncryptedProjectIDsFlag: listed.String()})
	transcripts, err := configureReaderTranscripts(t.Context(), c, nil, orgEncryptionDeps{}, nil, testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t))
	require.NoError(t, err)
	require.NotNil(t, transcripts)
	require.False(t, transcripts.KeepsTranscripts(t.Context(), listed), "without organization encryption streams cannot open transcripts")
	require.ErrorIs(t, openOne(t, transcripts, listed), transcriptstore.ErrPlaintextRead, "so its reads go through the guard")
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
