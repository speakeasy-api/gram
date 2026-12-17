package slackdirectoryconnections_test

import (
	"context"
	"log"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	gen "github.com/speakeasy-api/gram/server/gen/slack_directory_connections"
	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/slackcredentials"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	var cleanup func() error
	var err error
	infra, cleanup, err = testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true})
	if err != nil {
		log.Fatal(err)
	}
	code := m.Run()
	if err := cleanup(); err != nil {
		log.Fatal(err)
	}
	os.Exit(code)
}

type mockProvider struct{ mock.Mock }

func (p *mockProvider) AuthorizationURL(state, workspace string) string {
	return "https://slack.example/authorize?" + url.Values{"state": {state}, "team": {workspace}}.Encode()
}
func (p *mockProvider) Exchange(ctx context.Context, code string) (*slackdirectoryconnections.Authorization, error) {
	args := p.Called(ctx, code)
	result, _ := args.Get(0).(*slackdirectoryconnections.Authorization)
	return result, args.Error(1)
}

type fixture struct {
	build     func(slackdirectoryconnections.Provider) *slackdirectoryconnections.Service
	service   *slackdirectoryconnections.Service
	db        *pgxpool.Pool
	provider  *mockProvider
	enc       *encryption.Client
	creds     *slackcredentials.Credentials
	cache     cache.Cache
	auth      *contextvalues.AuthContext
	scheduler *testSyncScheduler
}

func newService(t *testing.T) (context.Context, *fixture) {
	t.Helper()
	db, err := infra.CloneTestDatabase(t, "slackdirectory")
	require.NoError(t, err)
	redis, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	logger := testenv.NewLogger(t)
	tp := testenv.NewTracerProvider(t)
	sessions := testenv.NewTestManager(t, logger, tp, db, redis, cache.Suffix("slack-directory-test"), billing.NewStubClient(logger, tp))
	ctx := authztest.InitAuthContext(t, t.Context(), db, sessions)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ctx = contextvalues.SetAuthContext(ctx, ac)
	enc, err := encryption.NewWithBytes(make([]byte, 32))
	require.NoError(t, err)
	provider := &mockProvider{}
	engine := authz.NewEngine(logger, db, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	store := cache.NewRedisCacheAdapter(redis)
	site, err := url.Parse("https://dashboard.example")
	require.NoError(t, err)
	scheduler := &testSyncScheduler{}
	f := &fixture{build: nil, service: nil, scheduler: scheduler, db: db, provider: provider, enc: enc, creds: slackcredentials.WithoutOrganizationEncryption(logger, db, enc), cache: store, auth: ac}
	// build reads f.creds when called, so a test that swaps the seam gets a
	// service over the new one.
	f.build = func(oauth slackdirectoryconnections.Provider) *slackdirectoryconnections.Service {
		return slackdirectoryconnections.NewService(logger, tp, db, sessions, engine, audit.NewLogger(), store, f.creds, oauth, site, scheduler, assistantidentity.New("https://issuer.example.invalid", audit.NewLogger()))
	}
	f.service = f.build(provider)
	return ctx, f
}

// useOrganizationEncryption enrolls the test organization's Slack workspace
// tokens in dual_write over real organization encryption, and rebuilds the
// service over that seam.
func useOrganizationEncryption(t *testing.T, ctx context.Context, f *fixture) *orgencryptiontest.Fixture {
	t.Helper()
	keys := orgencryptiontest.New(t, f.db)
	transitions := orgencryption.NewTransitions(testenv.NewLogger(t), f.db, audit.NewLogger(), keys.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: time.Millisecond})
	_, err := transitions.Enroll(ctx, f.auth.ActiveOrganizationID, slackcredentials.UseCase, orgencryption.SystemActor())
	require.NoError(t, err)
	f.creds = slackcredentials.New(testenv.NewLogger(t), orgencryption.NewCipher(testenv.NewLogger(t), f.enc, keys.Service, transitions))
	f.service = f.build(f.provider)
	return keys
}
func begin(t *testing.T, ctx context.Context, f *fixture, id *string) string {
	t.Helper()
	result, err := f.service.Begin(ctx, &gen.BeginPayload{SessionToken: nil, ConnectionID: id})
	require.NoError(t, err)
	u, err := url.Parse(result.AuthorizationURL)
	require.NoError(t, err)
	return u.Query().Get("state")
}
func authorize(t *testing.T, ctx context.Context, f *fixture, state, team string) *gen.SlackDirectoryConnection {
	t.Helper()
	f.provider.On("Exchange", mock.Anything, "synthetic-code").Return(&slackdirectoryconnections.Authorization{WorkspaceID: team, WorkspaceName: "Example workspace", Scopes: []string{"users:read", "users:read.email"}, Tokens: slackdirectoryconnections.TokenBundle{Version: 1, AccessToken: "synthetic-access-token", RefreshToken: "synthetic-refresh-token", ExpiresAt: nil, TokenType: "bot"}}, nil).Once()
	result, err := f.service.Callback(ctx, &slackdirectoryconnections.CallbackPayload{SessionToken: nil, State: state, Code: conv.PtrEmpty("synthetic-code"), Error: nil})
	require.NoError(t, err)
	require.Contains(t, result.Location, "slack_result=connected")
	rows, err := f.service.List(ctx, &gen.ListPayload{SessionToken: nil})
	require.NoError(t, err)
	for _, row := range rows.Connections {
		if row.WorkspaceID == team {
			return row
		}
	}
	t.Fatal("authorized workspace missing")
	return nil
}

type testSyncScheduler struct {
	inputs []slackdirectoryconnections.SyncInput
	err    error
	state  slackdirectoryconnections.SyncState
}

func (s *testSyncScheduler) Start(_ context.Context, input slackdirectoryconnections.SyncInput) error {
	s.inputs = append(s.inputs, input)
	return s.err
}
func (s *testSyncScheduler) State(_ context.Context, _, _ uuid.UUID) (slackdirectoryconnections.SyncState, error) {
	state := s.state
	if state.Status == "" {
		state.Status = "idle"
	}
	return state, s.err
}
