package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

func TestRegistrationServiceRegistersReviewedCandidateWithServerComputedHash(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Name: "Project", Slug: "project"}
	registrationID := uuid.New()
	store := &recordingRegistrationStore{
		project: project,
		begin: OperationReceipt{
			ID: uuid.New(),
		},
		completed: OperationReceipt{
			ID:          uuid.New(),
			McpServerID: uuid.NullUUID{UUID: registrationID, Valid: true},
			Status:      receiptStatusSucceeded,
		},
	}
	service := newRegistrationService(
		testCatalog{details: CatalogDetails{CatalogCandidate: CatalogCandidate{Name: "Reviewed MCP", ProviderKey: "provider", CatalogRef: "reviewed/mcp", SetupIntent: "authorize"}, Transport: "streamable-http", remoteURL: "https://provider.test/mcp"}},
		&testRegistrationGate{enabled: true},
		store,
	)
	service.now = func() time.Time { return time.Date(2026, 8, 6, 12, 0, 0, 0, time.UTC) }

	result, err := service.RegisterCatalogMCP(t.Context(), registrationServicePrincipal(), RegisterCatalogMCPInput{
		ProjectSlug:    project.Slug,
		ProviderKey:    "provider",
		CatalogRef:     "reviewed/mcp",
		IdempotencyKey: "request-key",
	})

	require.NoError(t, err)
	require.Equal(t, project, result.Project)
	require.Equal(t, "provider", result.ProviderKey)
	require.Equal(t, "reviewed/mcp", result.CatalogRef)
	require.Equal(t, "authorize", result.SetupIntent)
	require.Equal(t, registrationID.String(), result.MCPID)
	require.Equal(t, "73d3fd5eb2797fecdc9e976e1567f48587eb4920f384eb0fca7d4e5fbe99f29b", store.request.InputHash)
	require.NotEqual(t, catalogRegistrationInputHash(project.Slug, "catalog", "other-provider", "other/reference"), store.request.InputHash)
	require.Equal(t, "catalog", store.request.SourceKind)
	require.Equal(t, "Reviewed MCP", store.configuration.displayName)
	require.Equal(t, 1, store.beginCalls)
	require.Equal(t, 1, store.completeCalls)
}

type testDirectRemoteInspector struct {
	inspection DirectRemoteInspection
	err        error
	calls      int
	rawURL     string
}

func (i *testDirectRemoteInspector) Inspect(_ context.Context, rawURL string) (DirectRemoteInspection, error) {
	i.calls++
	i.rawURL = rawURL
	return i.inspection, i.err
}

func TestRegistrationServiceRegistersDirectRemoteWithFreshInspection(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Name: "Project", Slug: "project"}
	registrationID := uuid.New()
	store := &recordingRegistrationStore{
		project:   project,
		begin:     OperationReceipt{ID: uuid.New()},
		completed: OperationReceipt{ID: uuid.New(), McpServerID: uuid.NullUUID{UUID: registrationID, Valid: true}, Status: receiptStatusSucceeded},
	}
	inspector := &testDirectRemoteInspector{inspection: DirectRemoteInspection{CanonicalURL: "https://remote.example.test/mcp", Transport: "streamable-http", Trust: "user_supplied_unreviewed"}}
	service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)

	result, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), RegisterRemoteMCPInput{ProjectSlug: project.Slug, RemoteURL: "https://REMOTE.example.test/mcp", DisplayName: "External MCP", IdempotencyKey: "request-key"})

	require.NoError(t, err)
	require.Equal(t, "https://REMOTE.example.test/mcp", inspector.rawURL)
	require.Equal(t, 1, inspector.calls)
	require.Equal(t, directRemoteSourceKind, store.request.SourceKind)
	require.Equal(t, directRemoteProviderKey, store.request.CatalogProvider)
	require.Equal(t, "https://remote.example.test/mcp", store.request.CatalogReference)
	require.Equal(t, "External MCP", store.configuration.displayName)
	require.Equal(t, "https://remote.example.test/mcp", store.configuration.remoteURL)
	require.Equal(t, registrationID.String(), result.MCPID)
}

// A remote MCP added without a display name is named after the upstream's own
// server name, then the URL's host name. The idempotency hash depends only on
// what the caller supplied, so the upstream's name cannot change it.
func TestRegistrationServiceDefaultsDirectRemoteDisplayName(t *testing.T) {
	t.Parallel()

	hashFor := func(name string) string {
		return catalogRegistrationInputHash("project", directRemoteSourceKind, directRemoteProviderKey, "https://remote.example.test/mcp", catalogConfigurationHash(CatalogConfigurationValues{"name": name}))
	}
	urlNameHash := hashFor("https://remote.example.test/mcp")
	cases := []struct {
		name        string
		displayName string
		serverName  string
		wantName    string
		wantHash    string
	}{
		{name: "server name", serverName: "Linear", wantName: "Linear", wantHash: urlNameHash},
		{name: "server name made printable", serverName: "  Line\x1bar\r\n\u2028MCP  ", wantName: "Line ar MCP", wantHash: urlNameHash},
		{name: "host name when the server gives none", wantName: "remote.example.test", wantHash: urlNameHash},
		{name: "host name when the server name is not printable", serverName: "\x00\u2029", wantName: "remote.example.test", wantHash: urlNameHash},
		{name: "explicit display name wins", displayName: "External MCP", serverName: "Linear", wantName: "External MCP", wantHash: hashFor("External MCP")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			project := ResolvedProject{ID: uuid.New(), Name: "Project", Slug: "project"}
			registrationID := uuid.New()
			store := &recordingRegistrationStore{
				project:   project,
				begin:     OperationReceipt{ID: uuid.New()},
				completed: OperationReceipt{ID: uuid.New(), McpServerID: uuid.NullUUID{UUID: registrationID, Valid: true}, Status: receiptStatusSucceeded},
			}
			inspector := &testDirectRemoteInspector{inspection: DirectRemoteInspection{CanonicalURL: "https://remote.example.test/mcp", Transport: "streamable-http", Trust: "user_supplied_unreviewed", ServerName: tc.serverName}}
			service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)

			_, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), RegisterRemoteMCPInput{ProjectSlug: project.Slug, RemoteURL: "https://remote.example.test/mcp", DisplayName: tc.displayName, IdempotencyKey: "request-key"})

			require.NoError(t, err)
			require.Equal(t, tc.wantName, store.configuration.displayName)
			require.Equal(t, tc.wantHash, store.request.InputHash)
		})
	}
}

// A URL longer than the display name limit is accepted when no display name
// is given, because the stored name is the server's own name or host name.
func TestRegistrationServiceAcceptsLongDirectRemoteURLWithoutDisplayName(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Name: "Project", Slug: "project"}
	registrationID := uuid.New()
	store := &recordingRegistrationStore{
		project:   project,
		begin:     OperationReceipt{ID: uuid.New()},
		completed: OperationReceipt{ID: uuid.New(), McpServerID: uuid.NullUUID{UUID: registrationID, Valid: true}, Status: receiptStatusSucceeded},
	}
	longURL := "https://remote.example.test/mcp?workspace=" + strings.Repeat("a", directRemoteDisplayNameMaxBytes)
	inspector := &testDirectRemoteInspector{inspection: DirectRemoteInspection{CanonicalURL: longURL, Transport: "streamable-http", Trust: "user_supplied_unreviewed", ServerName: "Linear"}}
	service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)

	_, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), RegisterRemoteMCPInput{ProjectSlug: project.Slug, RemoteURL: longURL, IdempotencyKey: "request-key"})

	require.NoError(t, err)
	require.Equal(t, "Linear", store.configuration.displayName)
}

func TestDirectRemoteServerNameIsBoundedOnACharacterBoundary(t *testing.T) {
	t.Parallel()

	name := directRemoteServerName(strings.Repeat("é", directRemoteDisplayNameMaxBytes))

	require.LessOrEqual(t, len(name), directRemoteDisplayNameMaxBytes)
	require.True(t, utf8.ValidString(name))
	require.Equal(t, strings.Repeat("é", directRemoteDisplayNameMaxBytes/2), name)
}

func TestRegistrationServiceRejectsOversizedDirectRemoteDisplayNameBeforePersistence(t *testing.T) {
	t.Parallel()

	store := &recordingRegistrationStore{project: ResolvedProject{ID: uuid.New(), Slug: "project"}}
	inspector := &testDirectRemoteInspector{inspection: DirectRemoteInspection{CanonicalURL: "https://remote.example.test/mcp", Transport: "streamable-http", Trust: "user_supplied_unreviewed"}}
	service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)

	_, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), RegisterRemoteMCPInput{
		ProjectSlug: "project", RemoteURL: "https://remote.example.test/mcp", DisplayName: string(make([]byte, directRemoteDisplayNameMaxBytes+1)), IdempotencyKey: "request-key",
	})

	require.ErrorIs(t, err, ErrRegistrationInvalid)
	require.Equal(t, 1, inspector.calls)
	require.Zero(t, store.resolveCalls)
	require.Zero(t, store.beginCalls)
}

func TestRegistrationServiceRejectsDirectRemoteDisplayNameWithLineBreakingCharactersBeforePersistence(t *testing.T) {
	t.Parallel()

	store := &recordingRegistrationStore{project: ResolvedProject{ID: uuid.New(), Slug: "project"}}
	inspector := &testDirectRemoteInspector{inspection: DirectRemoteInspection{CanonicalURL: "https://remote.example.test/mcp", Transport: "streamable-http", Trust: "user_supplied_unreviewed"}}
	service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)

	for _, displayName := range []string{"External\r\nMCP", "External\x1bMCP", "External\u2028MCP", "External\u2029MCP"} {
		_, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), RegisterRemoteMCPInput{
			ProjectSlug: "project", RemoteURL: "https://remote.example.test/mcp", DisplayName: displayName, IdempotencyKey: "request-key",
		})

		require.ErrorIs(t, err, ErrRegistrationInvalid)
	}
	require.Equal(t, 4, inspector.calls)
	require.Zero(t, store.resolveCalls)
	require.Zero(t, store.beginCalls)
}

func TestRegistrationServiceRejectsDirectRemoteBeforePersistence(t *testing.T) {
	t.Parallel()

	store := &recordingRegistrationStore{project: ResolvedProject{ID: uuid.New(), Slug: "project"}}
	inspector := &testDirectRemoteInspector{err: ErrDirectRemoteRejected}
	service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)

	_, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), RegisterRemoteMCPInput{ProjectSlug: "project", RemoteURL: "https://unsafe.example.test/mcp", IdempotencyKey: "request-key"})

	require.ErrorIs(t, err, ErrDirectRemoteRejected)
	require.Equal(t, 1, inspector.calls)
	require.Zero(t, store.resolveCalls)
	require.Zero(t, store.beginCalls)
}

func TestRegistrationServiceRejectsSecretConfigurationBeforePersistence(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Slug: "project"}
	store := &recordingRegistrationStore{project: project}
	service := newRegistrationService(testCatalog{details: CatalogDetails{
		CatalogCandidate:  CatalogCandidate{ProviderKey: "provider", CatalogRef: "reviewed/mcp", SetupIntent: "setup"},
		Transport:         "streamable-http",
		remoteURLTemplate: "https://provider.test/mcp",
		Configuration: []CatalogConfigurationField{{
			Key: "header:x-api-key", Kind: "header", Name: "X-API-Key", Secret: true,
		}},
	}}, &testRegistrationGate{enabled: true}, store)

	_, err := service.RegisterCatalogMCP(t.Context(), registrationServicePrincipal(), RegisterCatalogMCPInput{
		ProjectSlug: project.Slug, ProviderKey: "provider", CatalogRef: "reviewed/mcp", IdempotencyKey: "request-key",
		NonSecretConfig: CatalogConfigurationValues{"header:x-api-key": "not-permitted"},
	})

	require.ErrorIs(t, err, ErrCatalogConfigurationRejected)
	require.Zero(t, store.beginCalls)
}

func TestRegistrationServiceRejectsUnreviewedCandidateAfterMutationGate(t *testing.T) {
	t.Parallel()

	catalog := testCatalog{err: ErrCatalogRejected}
	gate := testRegistrationGate{enabled: true}
	store := &recordingRegistrationStore{}
	service := newRegistrationService(catalog, &gate, store)

	_, err := service.RegisterCatalogMCP(t.Context(), registrationServicePrincipal(), RegisterCatalogMCPInput{
		ProjectSlug:    "project",
		ProviderKey:    "unreviewed",
		CatalogRef:     "unreviewed/mcp",
		IdempotencyKey: "request-key",
	})

	require.ErrorIs(t, err, ErrCatalogRejected)
	require.Equal(t, 1, gate.calls)
	// Retained replay admission first resolves the authorized project and reads
	// any prior receipt; rejected new candidates must never mutate persistence.
	require.Equal(t, 1, store.resolveCalls)
	require.Zero(t, store.beginCalls)
	require.Zero(t, store.completeCalls)
}

func TestRegistrationServiceRejectsIneligibleTargetBeforeReceipt(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Slug: "legacy-project"}
	store := &recordingRegistrationStore{project: project, eligibilitySet: true}
	service := newRegistrationService(
		testCatalog{details: CatalogDetails{CatalogCandidate: CatalogCandidate{ProviderKey: "provider", CatalogRef: "reviewed/mcp", SetupIntent: "authorize"}, Transport: "streamable-http"}},
		&testRegistrationGate{enabled: true},
		store,
	)

	_, err := service.RegisterCatalogMCP(t.Context(), registrationServicePrincipal(), RegisterCatalogMCPInput{
		ProjectSlug: project.Slug, ProviderKey: "provider", CatalogRef: "reviewed/mcp", IdempotencyKey: "request-key",
	})

	require.ErrorIs(t, err, ErrTargetIneligible)
	require.Zero(t, store.beginCalls)
}

func TestRegistrationServiceFailsClosedWhenRegistrationGateIsDisabled(t *testing.T) {
	t.Parallel()

	gate := testRegistrationGate{}
	store := &recordingRegistrationStore{}
	service := newRegistrationService(
		testCatalog{details: CatalogDetails{CatalogCandidate: CatalogCandidate{ProviderKey: "provider", CatalogRef: "reviewed/mcp", SetupIntent: "authorize"}, Transport: "streamable-http"}},
		&gate,
		store,
	)

	_, err := service.RegisterCatalogMCP(t.Context(), registrationServicePrincipal(), RegisterCatalogMCPInput{
		ProjectSlug:    "project",
		ProviderKey:    "provider",
		CatalogRef:     "reviewed/mcp",
		IdempotencyKey: "request-key",
	})

	require.ErrorIs(t, err, ErrRegistrationUnavailable)
	require.Equal(t, 1, gate.calls)
	require.Zero(t, store.resolveCalls)
}

func TestRegistrationServiceReturnsDashboardSetupURLOnlyWhenRegistrationGateIsEnabled(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Slug: "project"}
	store := &recordingRegistrationStore{project: project}
	gate := &testRegistrationGate{enabled: true}
	service := newRegistrationService(nil, gate, store)
	service.WithDashboardURL(&url.URL{Scheme: "https", Host: "localhost:5173"})

	_, err := service.DashboardSetupURL(t.Context(), registrationServicePrincipal(), DashboardSetupURLInput{
		ProjectSlug: project.Slug,
		MCPID:       uuid.NewString(),
	})

	require.NoError(t, err)
	require.Equal(t, 1, gate.calls)
	require.Equal(t, 1, store.resolveCalls)

	gate.enabled = false
	_, err = service.DashboardSetupURL(t.Context(), registrationServicePrincipal(), DashboardSetupURLInput{
		ProjectSlug: project.Slug,
		MCPID:       uuid.NewString(),
	})
	require.ErrorIs(t, err, ErrRegistrationUnavailable)
	require.Equal(t, 2, gate.calls)
	require.Equal(t, 1, store.resolveCalls)
}

func TestRegistrationServiceRejectsInvalidDashboardSetupURLInputs(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Slug: "project"}
	store := &recordingRegistrationStore{project: project}
	gate := &testRegistrationGate{enabled: true}
	service := newRegistrationService(nil, gate, store)
	service.WithDashboardURL(&url.URL{Scheme: "https", Host: "localhost:5173"})

	_, err := service.DashboardSetupURL(t.Context(), registrationServicePrincipal(), DashboardSetupURLInput{
		ProjectSlug: "project", MCPID: "not-a-uuid",
	})
	require.ErrorIs(t, err, ErrSetupHandoffInvalid)
	require.Zero(t, store.resolveCalls, "an invalid mcp_id is refused before the project is read")
}

func TestRegistrationServiceReturnsPersistedSameOriginDashboardSetupURL(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Slug: "project"}
	registrationID := uuid.New()
	providerKey := "browser-catalog-registry-7e966bfa-4df0-43ef-a54c-9c8c2e5f1b0d"
	store := &recordingRegistrationStore{
		project:   project,
		dashboard: RegistrationDashboardSetup{OrganizationSlug: "organization", MCPServerRoute: "server route"},
	}
	service := newRegistrationService(
		testCatalog{details: CatalogDetails{CatalogCandidate: CatalogCandidate{ProviderKey: providerKey, CatalogRef: "reviewed/mcp", SetupIntent: "dashboard_source_settings"}, Transport: "streamable-http"}},
		&testRegistrationGate{enabled: true},
		store,
	)
	service.WithDashboardURL(&url.URL{Scheme: "https", Host: "localhost:5173"})

	setupURL, err := service.DashboardSetupURL(t.Context(), registrationServicePrincipal(), DashboardSetupURLInput{
		ProjectSlug: project.Slug, MCPID: registrationID.String(),
	})

	require.NoError(t, err)
	require.Equal(t, "https://localhost:5173/organization/projects/project/mcp/server%20route/settings#authentication", setupURL)
	require.Equal(t, 1, store.resolveCalls)
}

func TestRegistrationServiceReturnsDashboardSetupURLForDirectRemote(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Slug: "project"}
	registrationID := uuid.New()
	store := &recordingRegistrationStore{
		project:   project,
		dashboard: RegistrationDashboardSetup{OrganizationSlug: "organization", MCPServerRoute: "server route"},
	}
	service := newRegistrationService(nil, &testRegistrationGate{enabled: true}, store)
	service.WithDashboardURL(&url.URL{Scheme: "https", Host: "localhost:5173"})

	setupURL, err := service.DashboardSetupURL(t.Context(), registrationServicePrincipal(), DashboardSetupURLInput{
		ProjectSlug: project.Slug, MCPID: registrationID.String(),
	})

	require.NoError(t, err)
	require.Equal(t, "https://localhost:5173/organization/projects/project/mcp/server%20route/settings#authentication", setupURL)
	require.Equal(t, 1, store.resolveCalls)
}

func TestRegistrationServiceDashboardSetupURLNamesTheOpenStep(t *testing.T) {
	t.Parallel()

	const settings = "https://localhost:5173/organization/projects/project/mcp/server%20route/settings"
	cases := []struct {
		nextAction string
		want       string
	}{
		{nextAction: nextActionSecureDashboardSetup, want: settings + "?setup=credentials#authentication"},
		{nextAction: nextActionContinueDashboardSetup, want: settings + "?setup=oauth-client#authentication"},
		{nextAction: nextActionConnectSignIn, want: settings + "?setup=sign-in#authentication"},
		{nextAction: nextActionReady, want: settings + "#authentication"},
		{nextAction: nextActionStartSetup, want: settings + "#authentication"},
		{nextAction: "", want: settings + "#authentication"},
	}
	for _, tc := range cases {
		t.Run(tc.nextAction, func(t *testing.T) {
			t.Parallel()

			project := ResolvedProject{ID: uuid.New(), Slug: "project"}
			store := &recordingRegistrationStore{
				project:   project,
				dashboard: RegistrationDashboardSetup{OrganizationSlug: "organization", MCPServerRoute: "server route"},
			}
			service := newRegistrationService(nil, &testRegistrationGate{enabled: true}, store)
			service.WithDashboardURL(&url.URL{Scheme: "https", Host: "localhost:5173"})

			setupURL, err := service.DashboardSetupURL(t.Context(), registrationServicePrincipal(), DashboardSetupURLInput{
				ProjectSlug: project.Slug, MCPID: uuid.NewString(), NextAction: tc.nextAction,
			})

			require.NoError(t, err)
			require.Equal(t, tc.want, setupURL)
		})
	}
}

func TestRegistrationServiceBuildsInspectAuthorizationURLOnlyAfterAttachment(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Slug: "project"}
	registrationID := uuid.New()
	store := &recordingRegistrationStore{
		project:   project,
		dashboard: RegistrationDashboardSetup{OrganizationSlug: "organization", MCPServerRoute: "server route", ServerName: "Example Server"},
	}
	service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store)
	service.WithDashboardURL(&url.URL{Scheme: "https", Host: "localhost:5173"})

	authorization, err := service.DashboardAuthorization(t.Context(), registrationServicePrincipal(), project.Slug, registrationID.String())

	require.NoError(t, err)
	require.Equal(t, DashboardAuthorization{URL: "https://localhost:5173/organization/projects/project/mcp/server%20route/inspect", ServerName: "Example Server"}, authorization)
}

func TestRegistrationServiceStopsBeforeAttachmentWhenSetupBudgetDenies(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Slug: "project"}
	store := &recordingRegistrationStore{project: project}
	gate := &testRegistrationGate{enabled: true}
	attachment := &recordingIdentityProviderAttachment{}
	denied := OperationBudget{
		Connection:   &recordingOperationLimiter{result: ratelimit.Result{Allowed: false}},
		Organization: allowOperationLimiter{},
	}
	service := newRegistrationService(testCatalog{}, gate, store).
		WithIdentityProviderAttachment(attachment).
		WithOperationBudgets(OperationBudgets{
			Catalog:      allowBudget(),
			Registration: allowBudget(),
			Handoff:      allowBudget(),
			SetupStart:   denied,
			Repair:       allowBudget(),
		})

	_, err := service.AttachDefaultIdentityProvider(t.Context(), registrationServicePrincipal(), project.Slug, uuid.NewString())

	require.ErrorIs(t, err, ErrOperationRateLimited)
	require.Zero(t, gate.calls)
	require.Zero(t, store.resolveCalls)
	require.Zero(t, attachment.calls)
}

func TestRegistrationServiceStopsBeforePersistenceWhenBudgetDenies(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Slug: "project"}
	store := &recordingRegistrationStore{project: project}
	denied := OperationBudget{
		Connection:   &recordingOperationLimiter{result: ratelimit.Result{Allowed: false}},
		Organization: allowOperationLimiter{},
	}
	service := NewRegistrationService(
		testCatalog{details: CatalogDetails{CatalogCandidate: CatalogCandidate{ProviderKey: "provider", CatalogRef: "reviewed/mcp", SetupIntent: "authorize"}, Transport: "streamable-http"}},
		&testRegistrationGate{enabled: true},
		store,
	).WithOperationBudgets(OperationBudgets{Registration: denied, Catalog: denied, Handoff: denied, SetupStart: denied, Repair: denied})

	_, err := service.RegisterCatalogMCP(t.Context(), registrationServicePrincipal(), RegisterCatalogMCPInput{
		ProjectSlug: project.Slug, ProviderKey: "provider", CatalogRef: "reviewed/mcp", IdempotencyKey: "request-key",
	})

	require.ErrorIs(t, err, ErrOperationRateLimited)
	require.Zero(t, store.resolveCalls)
	require.Zero(t, store.beginCalls)
}

func TestRegistrationServiceReplayReturnsPersistedSecretSetupState(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Slug: "project"}
	registrationID := uuid.New()
	pendingSecretFields := []CatalogConfigurationField{{Key: "header:x-api-key", Kind: "header", Name: "X-API-Key", Required: true, Secret: true}}
	store := &recordingRegistrationStore{
		project:             project,
		pendingSecretFields: pendingSecretFields,
		begin: OperationReceipt{
			ID:          uuid.New(),
			McpServerID: uuid.NullUUID{UUID: registrationID, Valid: true},
			Status:      receiptStatusSucceeded,
			Replayed:    true,
		},
	}
	service := newRegistrationService(
		testCatalog{details: CatalogDetails{
			CatalogCandidate: CatalogCandidate{ProviderKey: "provider", CatalogRef: "reviewed/mcp", SetupIntent: "dashboard_source_settings"},
			Transport:        "streamable-http",
			remoteURL:        "https://provider.test/mcp",
			Configuration: []CatalogConfigurationField{{
				Key: "header:x-api-key", Kind: "header", Name: "X-API-Key", Required: true, Secret: true,
			}},
		}},
		&testRegistrationGate{enabled: true},
		store,
	)

	result, err := service.RegisterCatalogMCP(t.Context(), registrationServicePrincipal(), RegisterCatalogMCPInput{
		ProjectSlug: project.Slug, ProviderKey: "provider", CatalogRef: "reviewed/mcp", IdempotencyKey: "request-key",
	})

	require.NoError(t, err)
	require.Equal(t, pendingSecretFields, result.SecretFieldsPending)
	require.Equal(t, 1, store.pendingSecretFieldsCalls)
}

// A fresh request that finds the server already registered, by this caller or
// another administrator, reports the secrets the server already holds rather
// than the ones its own configuration would leave unset.
func TestRegistrationServiceAlreadyRegisteredReturnsPersistedSecretSetupState(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Slug: "project"}
	registrationID := uuid.New()
	store := &recordingRegistrationStore{
		project:             project,
		pendingSecretFields: []CatalogConfigurationField{},
		begin:               OperationReceipt{ID: uuid.New(), Status: receiptStatusPending},
		completed:           OperationReceipt{ID: uuid.New(), McpServerID: uuid.NullUUID{UUID: registrationID, Valid: true}, Status: receiptStatusSucceeded, AlreadyRegistered: true},
	}
	service := newRegistrationService(
		testCatalog{details: CatalogDetails{
			CatalogCandidate: CatalogCandidate{ProviderKey: "provider", CatalogRef: "reviewed/mcp", SetupIntent: "dashboard_source_settings"},
			Transport:        "streamable-http",
			remoteURL:        "https://provider.test/mcp",
			Configuration: []CatalogConfigurationField{{
				Key: "header:x-api-key", Kind: "header", Name: "X-API-Key", Required: true, Secret: true,
			}},
		}},
		&testRegistrationGate{enabled: true},
		store,
	)

	principal := registrationServicePrincipal()
	ctx := withMCPServerReadAccess(t, service, principal)
	result, err := service.RegisterCatalogMCP(ctx, principal, RegisterCatalogMCPInput{
		ProjectSlug: project.Slug, ProviderKey: "provider", CatalogRef: "reviewed/mcp", IdempotencyKey: "request-key",
	})

	require.NoError(t, err)
	require.True(t, result.Receipt.AlreadyRegistered)
	require.Empty(t, result.SecretFieldsPending)
	require.Equal(t, 1, store.pendingSecretFieldsCalls)
}

// Reusing a remote MCP that is already registered leaves its name unchanged,
// so the result reports the saved name, not the one the request asked for.
func TestRegistrationServiceDirectRemoteAlreadyRegisteredReportsSavedName(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Name: "Project", Slug: "project"}
	registrationID := uuid.New()
	store := &recordingRegistrationStore{
		project:         project,
		begin:           OperationReceipt{ID: uuid.New()},
		completed:       OperationReceipt{ID: uuid.New(), McpServerID: uuid.NullUUID{UUID: registrationID, Valid: true}, Status: receiptStatusSucceeded, AlreadyRegistered: true},
		savedServerName: "Saved MCP",
	}
	inspector := &testDirectRemoteInspector{inspection: DirectRemoteInspection{CanonicalURL: "https://remote.example.test/mcp", Transport: "streamable-http", Trust: "user_supplied_unreviewed"}}
	service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)

	principal := registrationServicePrincipal()
	ctx := withMCPServerReadAccess(t, service, principal)
	result, err := service.RegisterRemoteMCP(ctx, principal, RegisterRemoteMCPInput{ProjectSlug: project.Slug, RemoteURL: "https://remote.example.test/mcp", DisplayName: "Requested MCP", IdempotencyKey: "request-key"})

	require.NoError(t, err)
	require.Equal(t, "Saved MCP", result.ServerName)
}

func TestRegistrationServiceReplaysSucceededReceipt(t *testing.T) {
	t.Parallel()

	project := ResolvedProject{ID: uuid.New(), Slug: "project"}
	registrationID := uuid.New()
	store := &recordingRegistrationStore{
		project: project,
		begin: OperationReceipt{
			ID:          uuid.New(),
			McpServerID: uuid.NullUUID{UUID: registrationID, Valid: true},
			Status:      receiptStatusSucceeded,
			Replayed:    true,
		},
	}
	service := newRegistrationService(
		testCatalog{details: CatalogDetails{CatalogCandidate: CatalogCandidate{ProviderKey: "provider", CatalogRef: "reviewed/mcp", SetupIntent: "authorize"}, Transport: "streamable-http", remoteURL: "https://provider.test/mcp"}},
		&testRegistrationGate{enabled: true},
		store,
	)

	result, err := service.RegisterCatalogMCP(t.Context(), registrationServicePrincipal(), RegisterCatalogMCPInput{
		ProjectSlug:    project.Slug,
		ProviderKey:    "provider",
		CatalogRef:     "reviewed/mcp",
		IdempotencyKey: "request-key",
	})

	require.NoError(t, err)
	require.Equal(t, registrationID.String(), result.MCPID)
}

type testCatalog struct {
	details CatalogDetails
	err     error
}

func (c testCatalog) Search(context.Context, string) ([]CatalogCandidate, error) {
	return nil, c.err
}

func (c testCatalog) Inspect(context.Context, string, string) (CatalogDetails, error) {
	return c.details, c.err
}

type testRegistrationGate struct {
	enabled        bool
	err            error
	calls          int
	organizationID string
	projectSlug    string
}

func (g *testRegistrationGate) Enabled(_ context.Context, organizationID, projectSlug string) (bool, error) {
	g.calls++
	g.organizationID = organizationID
	g.projectSlug = projectSlug
	return g.enabled, g.err
}

func (g *testRegistrationGate) EnabledOrganization(_ context.Context, organizationID string) (bool, error) {
	g.calls++
	g.organizationID = organizationID
	g.projectSlug = ""
	return g.enabled, g.err
}

type recordingRegistrationStore struct {
	project                  ResolvedProject
	begin                    OperationReceipt
	completed                OperationReceipt
	err                      error
	eligible                 bool
	eligibilitySet           bool
	eligibilityErr           error
	request                  CatalogRegistrationRequest
	configuration            resolvedCatalogConfiguration
	resolveCalls             int
	beginCalls               int
	completeCalls            int
	dashboard                RegistrationDashboardSetup
	pendingSecretFields      []CatalogConfigurationField
	pendingSecretFieldsCalls int
	readiness                Readiness
	readinessFound           bool
	readinessCalls           int
	savedServerName          string
	savedRemoteURL           string
}

func (s *recordingRegistrationStore) ResolveProject(context.Context, string, string) (ResolvedProject, error) {
	s.resolveCalls++
	return s.project, s.err
}

func (s *recordingRegistrationStore) EligibleCatalogRegistrationTarget(_ context.Context, _ string, _ ResolvedProject) (bool, error) {
	if !s.eligibilitySet {
		return true, s.eligibilityErr
	}
	return s.eligible, s.eligibilityErr
}

func (s *recordingRegistrationStore) BeginReceipt(_ context.Context, _ Principal, _ ResolvedProject, request CatalogRegistrationRequest, _ time.Time) (OperationReceipt, error) {
	s.beginCalls++
	s.request = request
	receipt := s.begin
	if receipt.Status == "" {
		// A receipt BeginReceipt creates is pending until setup completes it.
		receipt.Status = receiptStatusPending
	}
	return receipt, s.err
}

func (s *recordingRegistrationStore) CompleteRegistration(_ context.Context, _ Principal, _ ResolvedProject, request CatalogRegistrationRequest, _ OperationReceipt, configuration resolvedCatalogConfiguration) (OperationReceipt, error) {
	s.completeCalls++
	s.request = request
	s.configuration = configuration
	if s.completed.ID == uuid.Nil {
		return OperationReceipt{ID: uuid.New(), McpServerID: uuid.NullUUID{UUID: recordingRegistrationStoreMCPID, Valid: true}, Status: receiptStatusSucceeded}, s.err
	}
	return s.completed, s.err
}

func (s *recordingRegistrationStore) ResolveServerPendingSecretFields(_ context.Context, _ Principal, _ ResolvedProject, _ uuid.UUID, _ []CatalogConfigurationField) ([]CatalogConfigurationField, error) {
	s.pendingSecretFieldsCalls++
	return append([]CatalogConfigurationField(nil), s.pendingSecretFields...), s.err
}

func (s *recordingRegistrationStore) GetProviderReadiness(context.Context, Principal, uuid.UUID, uuid.UUID) (Readiness, bool, error) {
	s.readinessCalls++
	return s.readiness, s.readinessFound, s.err
}

func (s *recordingRegistrationStore) ResolveServerDashboardSetup(_ context.Context, _ Principal, _ ResolvedProject, _ uuid.UUID) (RegistrationDashboardSetup, error) {
	if s.dashboard.OrganizationSlug != "" {
		return s.dashboard, s.err
	}
	return RegistrationDashboardSetup{OrganizationSlug: "organization", MCPServerRoute: "server"}, s.err
}

func (s *recordingRegistrationStore) ServerName(_ context.Context, _ string, _ uuid.UUID, fallback string) (string, error) {
	if s.savedServerName != "" {
		return s.savedServerName, s.err
	}
	return fallback, s.err
}

func (s *recordingRegistrationStore) ServerRemoteURL(context.Context, string, uuid.UUID, uuid.UUID) (string, error) {
	return s.savedRemoteURL, s.err
}

func (s *recordingRegistrationStore) MCPServerForTool(_ context.Context, _ Principal, _, mcpID, _ string) (ResolvedProject, uuid.UUID, error) {
	if s.err != nil {
		return ResolvedProject{}, uuid.Nil, s.err
	}
	id, err := uuid.Parse(mcpID)
	if err != nil {
		return ResolvedProject{}, uuid.Nil, ErrMCPServerNotFound
	}
	return s.project, id, nil
}

// recordingRegistrationStoreMCPID is the MCP server recordingRegistrationStore
// adds when a test does not give it a completed receipt.
var recordingRegistrationStoreMCPID = uuid.MustParse("019a0000-0000-7000-8000-00000000aaaa")

type recordingIdentityProviderAttachment struct {
	calls  int
	result CatalogIdentityProviderAttachmentResult
	err    error
}

func (a *recordingIdentityProviderAttachment) Attach(_ context.Context, _ Principal, _ ResolvedProject, _ uuid.UUID) (CatalogIdentityProviderAttachmentResult, error) {
	a.calls++
	return a.result, a.err
}

type allowOperationLimiter struct{}

func (allowOperationLimiter) Allow(context.Context, string) (ratelimit.Result, error) {
	return ratelimit.Result{Allowed: true}, nil
}

func (allowOperationLimiter) AllowN(context.Context, string, int) (ratelimit.Result, error) {
	return ratelimit.Result{Allowed: true, Remaining: 1, RetryAfter: 0}, nil
}

func allowBudget() OperationBudget {
	return OperationBudget{Connection: allowOperationLimiter{}, Organization: allowOperationLimiter{}}
}

func denyBudget() OperationBudget {
	return OperationBudget{Connection: denyOperationLimiter{}, Organization: denyOperationLimiter{}}
}

// withSpentBudget swaps *budget for one that refuses every charge and returns
// the restore, which also runs when the test ends, so a failed assertion
// cannot leave the budget spent for the rest of the test.
func withSpentBudget(t *testing.T, budget *OperationBudget) (restore func()) {
	t.Helper()
	saved := *budget
	*budget = denyBudget()
	restore = func() { *budget = saved }
	t.Cleanup(restore)
	return restore
}

// failingOperationLimiter models a budget store that cannot be reached.
type failingOperationLimiter struct{}

func (failingOperationLimiter) Allow(context.Context, string) (ratelimit.Result, error) {
	return ratelimit.Result{}, errors.New("budget store unreachable")
}

func (failingOperationLimiter) AllowN(context.Context, string, int) (ratelimit.Result, error) {
	return ratelimit.Result{}, errors.New("budget store unreachable")
}

func newRegistrationService(catalog Catalog, gate CatalogRegistrationGateChecker, store RegistrationPersistence) *RegistrationService {
	budget := allowBudget()
	return NewRegistrationService(catalog, gate, store).WithOperationBudgets(OperationBudgets{
		Catalog:      budget,
		Registration: budget,
		Handoff:      budget,
		SetupStart:   budget,
		Repair:       budget,
	})
}

// withMCPServerReadAccess lets the service check that the caller may read an
// MCP server it found already added, and returns a context whose caller may
// read every server.
func withMCPServerReadAccess(t *testing.T, service *RegistrationService, principal Principal) context.Context {
	t.Helper()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_registration_read_access")
	require.NoError(t, err)
	service.WithCardReadAccess(authz.NewEngine(testenv.NewLogger(t), conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient()))
	return platformMemberContext(t.Context(), principal, authz.NewGrant(authz.ScopeOrgAdmin, principal.OrganizationID), authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource))
}

func registrationServicePrincipal() Principal {
	return Principal{UserID: "user", OrganizationID: "organization", ConnectionID: uuid.NewString(), Generation: uuid.NewString(), ClientID: "client"}
}

func TestRegistrationServiceReturnsCatalogInspectionErrors(t *testing.T) {
	t.Parallel()

	upstreamErr := errors.New("catalog unavailable")
	service := newRegistrationService(testCatalog{err: upstreamErr}, &testRegistrationGate{enabled: true}, &recordingRegistrationStore{})

	_, err := service.RegisterCatalogMCP(t.Context(), registrationServicePrincipal(), RegisterCatalogMCPInput{
		ProjectSlug: "project", ProviderKey: "provider", CatalogRef: "reviewed/mcp", IdempotencyKey: "request-key",
	})

	require.ErrorIs(t, err, upstreamErr)
}

func TestRegistrationRetainsAcceptedCatalogIdentity(t *testing.T) {
	t.Parallel()
	for _, status := range []string{receiptStatusPending, receiptStatusSucceeded} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			id := uuid.New()
			receipt := OperationReceipt{ID: uuid.New(), McpServerID: uuid.NullUUID{UUID: id, Valid: true}, Status: status, Replayed: true}
			completed := receipt
			completed.Status = receiptStatusSucceeded
			store := &retainedReceiptStore{recordingRegistrationStore: recordingRegistrationStore{project: ResolvedProject{ID: uuid.New(), Slug: "project"}, completed: completed}, receipt: receipt}
			details := CatalogDetails{CatalogCandidate: CatalogCandidate{ProviderKey: "provider", CatalogRef: "reviewed/mcp", SetupIntent: "authorize"}, Transport: "streamable-http", remoteURL: "https://provider.test/mcp"}
			service := newRegistrationService(retainedTestCatalog{testCatalog: testCatalog{err: ErrCatalogRejected}, details: details}, &testRegistrationGate{enabled: true}, store)
			result, err := service.RegisterCatalogMCP(t.Context(), registrationServicePrincipal(), RegisterCatalogMCPInput{ProjectSlug: "project", ProviderKey: "provider", CatalogRef: "reviewed/mcp", IdempotencyKey: "accepted"})
			require.NoError(t, err)
			require.Equal(t, id.String(), result.MCPID)
			require.Equal(t, receipt.ID, result.Receipt.ID)
			require.Zero(t, store.beginCalls)
		})
	}
}

type retainedReceiptStore struct {
	recordingRegistrationStore
	receipt OperationReceipt
}

func (s *retainedReceiptStore) FindReceipt(context.Context, Principal, ResolvedProject, CatalogRegistrationRequest, time.Time) (OperationReceipt, bool, error) {
	return s.receipt, true, nil
}

type retainedTestCatalog struct {
	testCatalog
	details CatalogDetails
}

func (c retainedTestCatalog) InspectIdentity(context.Context, string, string) (CatalogDetails, error) {
	return c.details, nil
}

func (s *recordingRegistrationStore) FindReceipt(context.Context, Principal, ResolvedProject, CatalogRegistrationRequest, time.Time) (OperationReceipt, bool, error) {
	return OperationReceipt{}, false, nil
}

func TestRegistrationServiceDirectRemoteProtocols(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode       string
		nextAction string
	}{
		{"modern", "ready"},
		{"legacy", "ready"},
		{"stateful", "ready"},
		// These fixtures advertise dynamic client registration, so sign-in can be
		// connected in chat.
		{"auth401", "connect_sign_in"},
		{"auth403", "connect_sign_in"},
		{"tools-auth", "connect_sign_in"},
		{"discover-auth", "connect_sign_in"},
		{"stateful-auth-cleanup", "connect_sign_in"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			inspector, _ := directRemoteProtocolFixture(t, tc.mode)
			registrationID := uuid.New()
			store := &recordingRegistrationStore{
				project:   ResolvedProject{ID: uuid.New(), Slug: "project"},
				begin:     OperationReceipt{ID: uuid.New()},
				completed: OperationReceipt{ID: uuid.New(), McpServerID: uuid.NullUUID{UUID: registrationID, Valid: true}, Status: receiptStatusSucceeded},
				dashboard: RegistrationDashboardSetup{OrganizationSlug: "organization", MCPServerRoute: "server"},
			}
			service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)
			service.WithDashboardURL(&url.URL{Scheme: "https", Host: "dashboard.example.test"})
			result, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), RegisterRemoteMCPInput{ProjectSlug: "project", RemoteURL: "https://remote.example.test/mcp", DisplayName: "Example", IdempotencyKey: "request-key"})
			require.NoError(t, err)
			require.Equal(t, registrationID.String(), result.MCPID)
			require.Equal(t, "https://remote.example.test/mcp", store.configuration.remoteURL)
			require.Equal(t, tc.nextAction, result.NextAction)
			if tc.nextAction != "ready" {
				require.NotEmpty(t, result.DashboardSetupURL)
			} else {
				require.Empty(t, result.DashboardSetupURL)
			}
		})
	}
}

func TestRegistrationServiceOffersSignInInChatWhenTheClientIsAutomatic(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		oauthDiscovery      string
		attachmentSupported bool
		nextAction          string
		registration        string
	}{
		{"dcr", oauthDiscoveryAvailableDCR, true, "connect_sign_in", AutomaticClientRegistrationDCR},
		{"dcr_dashboard_only", oauthDiscoveryAvailableDCR, false, "secure_dashboard_setup_required", AutomaticClientRegistrationDCR},
		{"cimd", oauthDiscoveryAvailableCIMD, true, "connect_sign_in", AutomaticClientRegistrationCIMD},
		{"available", oauthDiscoveryAvailable, false, "secure_dashboard_setup_required", AutomaticClientRegistrationNone},
		{"incomplete", oauthDiscoveryIncomplete, false, "secure_dashboard_setup_required", AutomaticClientRegistrationNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			registrationID := uuid.New()
			store := &recordingRegistrationStore{
				project:   ResolvedProject{ID: uuid.New(), Slug: "project"},
				begin:     OperationReceipt{ID: uuid.New()},
				completed: OperationReceipt{ID: uuid.New(), McpServerID: uuid.NullUUID{UUID: registrationID, Valid: true}, Status: receiptStatusSucceeded},
				dashboard: RegistrationDashboardSetup{OrganizationSlug: "organization", MCPServerRoute: "server"},
			}
			inspection := directRemoteInspection("https://remote.example.test/mcp", nil, "authentication_required", tc.oauthDiscovery, true)
			inspection.AttachmentSupported = tc.attachmentSupported
			inspector := &testDirectRemoteInspector{inspection: inspection}
			service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)
			service.WithDashboardURL(&url.URL{Scheme: "https", Host: "dashboard.example.test"})

			result, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), RegisterRemoteMCPInput{ProjectSlug: "project", RemoteURL: "https://remote.example.test/mcp", DisplayName: "Example", IdempotencyKey: "request-key"})
			require.NoError(t, err)
			require.Equal(t, tc.nextAction, result.NextAction)
			require.Equal(t, tc.registration, result.AutomaticClientRegistration)
			require.NotEmpty(t, result.DashboardSetupURL, "the dashboard stays available as the fallback")
		})
	}
}

func TestCatalogNextActionNamesTheOneRequiredStepLeft(t *testing.T) {
	t.Parallel()

	browser := "browser-catalog-registry-" + uuid.NewString()
	for _, tc := range []struct {
		name           string
		providerKey    string
		authSetup      string
		secretsPending bool
		ready          bool
		want           string
	}{
		{"secrets pending win over sign-in", browser, "dcr", true, false, nextActionSecureDashboardSetup},
		{"secrets pending win over stored readiness", browser, "none", true, true, nextActionSecureDashboardSetup},
		{"stored readiness means nothing is left", browser, "manual", false, true, nextActionReady},
		{"no sign-in means nothing is left", browser, "none", false, false, nextActionReady},
		{"dynamic client registration leaves only sign-in", browser, "dcr", false, false, nextActionConnectSignIn},
		{"client metadata document leaves only sign-in", browser, "cimd", false, false, nextActionConnectSignIn},
		{"manual client setup needs the dashboard", browser, "manual", false, false, nextActionContinueDashboardSetup},
		{"unknown sign-in needs the dashboard", browser, "unknown", false, false, nextActionContinueDashboardSetup},
		{"reviewed provider starts setup", "provider", "dcr", false, false, nextActionStartSetup},
	} {
		require.Equal(t, tc.want, catalogNextAction(tc.providerKey, tc.authSetup, tc.secretsPending, tc.ready), tc.name)
	}
}

func TestRegistrationServiceReplayOfAReadyServerLeavesNoSetup(t *testing.T) {
	t.Parallel()

	providerKey := "browser-catalog-registry-" + uuid.NewString()
	for _, tc := range []struct {
		name      string
		readiness Readiness
		found     bool
		want      string
	}{
		{"fresh ready check", Readiness{State: ReadinessReady, Fresh: true}, true, nextActionReady},
		{"stale ready check", Readiness{State: ReadinessReady, Fresh: false}, true, nextActionConnectSignIn},
		{"not ready", Readiness{State: ReadinessNeedsGramAuthorization, Fresh: true}, true, nextActionConnectSignIn},
		{"never checked", Readiness{}, false, nextActionConnectSignIn},
	} {
		project := ResolvedProject{ID: uuid.New(), Slug: "project"}
		store := &recordingRegistrationStore{
			project:        project,
			readiness:      tc.readiness,
			readinessFound: tc.found,
			begin: OperationReceipt{
				ID:                uuid.New(),
				McpServerID:       uuid.NullUUID{UUID: uuid.New(), Valid: true},
				Status:            receiptStatusSucceeded,
				Replayed:          true,
				AlreadyRegistered: true,
			},
		}
		service := newRegistrationService(
			testCatalog{details: CatalogDetails{CatalogCandidate: CatalogCandidate{ProviderKey: providerKey, CatalogRef: "reviewed/mcp", SetupIntent: "dashboard_source_settings", AuthSetup: "dcr"}, Transport: "streamable-http", remoteURL: "https://provider.test/mcp"}},
			&testRegistrationGate{enabled: true},
			store,
		)

		principal := registrationServicePrincipal()
		ctx := withMCPServerReadAccess(t, service, principal)
		result, err := service.RegisterCatalogMCP(ctx, principal, RegisterCatalogMCPInput{
			ProjectSlug: project.Slug, ProviderKey: providerKey, CatalogRef: "reviewed/mcp", IdempotencyKey: "request-key",
		})

		require.NoError(t, err, tc.name)
		require.Equal(t, tc.want, result.NextAction, tc.name)
		require.Equal(t, 1, store.readinessCalls, tc.name)
	}
}

func TestRegistrationServiceForceAddsUnreachableDirectRemote(t *testing.T) {
	t.Parallel()

	for _, category := range []SetupCategory{
		SetupCategoryUnreachable,
		SetupCategoryTimeout,
		SetupCategoryTemporarilyUnavailable,
		SetupCategoryInvalidMCPResponse,
	} {
		t.Run(string(category), func(t *testing.T) {
			t.Parallel()

			registrationID := uuid.New()
			store := &recordingRegistrationStore{
				project:   ResolvedProject{ID: uuid.New(), Slug: "project"},
				begin:     OperationReceipt{ID: uuid.New()},
				completed: OperationReceipt{ID: uuid.New(), McpServerID: uuid.NullUUID{UUID: registrationID, Valid: true}, Status: receiptStatusSucceeded},
			}
			inspector := &testDirectRemoteInspector{err: &DirectRemoteConnectivityError{
				CanonicalURL: "https://remote.example.test/mcp",
				cause:        setupFailure(category, ErrDirectRemoteUnavailable),
			}}
			service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)
			service.WithDashboardURL(&url.URL{Scheme: "https", Host: "dashboard.example.test"})

			result, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), RegisterRemoteMCPInput{ProjectSlug: "project", RemoteURL: "https://REMOTE.example.test/mcp", IdempotencyKey: "request-key", Force: true})

			require.NoError(t, err)
			require.Equal(t, registrationID.String(), result.MCPID)
			require.Equal(t, category, result.ConnectivityCategory)
			require.Equal(t, nextActionCheckConnection, result.NextAction)
			require.Equal(t, connectivityWarning(category), result.ConnectivityWarning)
			require.NotEmpty(t, result.DashboardSetupURL)
			require.Equal(t, "https://remote.example.test/mcp", store.configuration.remoteURL)
			require.Equal(t, "remote.example.test", store.configuration.displayName)
			require.Empty(t, result.AutomaticClientRegistration)
		})
	}
}

// An inspector that never validated the URL reports the same category without
// the connectivity error, and must refuse the server even when forced.
func TestRegistrationServiceRefusesUnvalidatedDirectRemote(t *testing.T) {
	t.Parallel()

	store := &recordingRegistrationStore{project: ResolvedProject{ID: uuid.New(), Slug: "project"}}
	inspector := &testDirectRemoteInspector{err: setupFailure(SetupCategoryTemporarilyUnavailable, ErrDirectRemoteUnavailable)}
	service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)

	_, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), RegisterRemoteMCPInput{ProjectSlug: "project", RemoteURL: "https://remote.example.test/mcp", IdempotencyKey: "request-key", Force: true})

	require.ErrorIs(t, err, ErrDirectRemoteUnavailable)
	require.Zero(t, store.beginCalls)
}

func TestRegistrationServiceRefusesUnreachableDirectRemoteWithoutForce(t *testing.T) {
	t.Parallel()

	store := &recordingRegistrationStore{project: ResolvedProject{ID: uuid.New(), Slug: "project"}}
	inspector := &testDirectRemoteInspector{err: &DirectRemoteConnectivityError{
		CanonicalURL: "https://remote.example.test/mcp",
		cause:        setupFailure(SetupCategoryTimeout, ErrDirectRemoteUnavailable),
	}}
	service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)

	_, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), RegisterRemoteMCPInput{ProjectSlug: "project", RemoteURL: "https://remote.example.test/mcp", IdempotencyKey: "request-key"})

	require.Error(t, err)
	require.Zero(t, store.beginCalls)

	refusal, ok := operationBudgetToolResult(err)
	require.True(t, ok)
	require.True(t, refusal.IsError)
	raw, err := json.Marshal(refusal)
	require.NoError(t, err)
	require.Contains(t, string(raw), "connection_check_failed")
	require.Contains(t, string(raw), "did not answer in time")
	require.Contains(t, string(raw), "Nothing was added")
	require.Contains(t, string(raw), "force: true")
}

// A server saved while unreachable keeps the submitted URL. Retrying once it is
// up can resolve to a redirect destination, which must still be the same request.
func TestRegistrationServiceDirectRemoteRetryKeepsSubmittedIdentity(t *testing.T) {
	t.Parallel()

	const submittedURL = "https://remote.example.test/mcp"
	const redirectedURL = "https://remote.example.test/v2/mcp"
	input := RegisterRemoteMCPInput{ProjectSlug: "project", RemoteURL: submittedURL, IdempotencyKey: "request-key", Force: true}
	store := &recordingRegistrationStore{project: ResolvedProject{ID: uuid.New(), Slug: "project"}, begin: OperationReceipt{ID: uuid.New()}}
	inspector := &testDirectRemoteInspector{err: &DirectRemoteConnectivityError{CanonicalURL: submittedURL, cause: setupFailure(SetupCategoryUnreachable, ErrDirectRemoteUnavailable)}}
	service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)
	service.WithDashboardURL(&url.URL{Scheme: "https", Host: "dashboard.example.test"})

	_, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), input)
	require.NoError(t, err)
	forced := store.request

	inspector.err = nil
	inspector.inspection = directRemoteInspection(redirectedURL, nil, "anonymous", "not_advertised", false)
	inspector.inspection.ServerName = "Reported name"
	_, err = service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), input)
	require.NoError(t, err)
	require.Equal(t, forced, store.request)
	require.Equal(t, redirectedURL, store.configuration.remoteURL)
	require.Equal(t, submittedURL, store.configuration.submittedURL)

	store.begin = OperationReceipt{ID: uuid.New(), McpServerID: uuid.NullUUID{UUID: uuid.New(), Valid: true}, Status: receiptStatusSucceeded, Replayed: true}
	store.savedServerName = "Saved name"
	store.savedRemoteURL = submittedURL
	result, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), input)
	require.NoError(t, err)
	require.Equal(t, "Saved name", result.ServerName)
	require.Equal(t, submittedURL, result.RemoteURL)
	require.Equal(t, nextActionStartSetup, result.NextAction)
}

func TestRegistrationServiceForceKeepsKnownSignInRequirement(t *testing.T) {
	t.Parallel()

	store := &recordingRegistrationStore{project: ResolvedProject{ID: uuid.New(), Slug: "project"}, begin: OperationReceipt{ID: uuid.New()}}
	inspector := &testDirectRemoteInspector{err: &DirectRemoteConnectivityError{
		CanonicalURL:   "https://remote.example.test/mcp",
		SignInRequired: true,
		cause:          setupFailure(SetupCategoryTemporarilyUnavailable, ErrDirectRemoteUnavailable),
	}}
	service := newRegistrationService(testCatalog{}, &testRegistrationGate{enabled: true}, store).WithDirectRemoteInspector(inspector)
	service.WithDashboardURL(&url.URL{Scheme: "https", Host: "dashboard.example.test"})

	result, err := service.RegisterRemoteMCP(t.Context(), registrationServicePrincipal(), RegisterRemoteMCPInput{ProjectSlug: "project", RemoteURL: "https://remote.example.test/mcp", IdempotencyKey: "request-key", Force: true})

	require.NoError(t, err)
	require.Equal(t, nextActionCheckConnection, result.NextAction)
	require.Contains(t, result.ConnectivityWarning, "requires sign-in")
	require.NotEmpty(t, result.DashboardSetupURL)
	require.Empty(t, result.AutomaticClientRegistration)
}
