package usersessions_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/gen/types"
	issuersgen "github.com/speakeasy-api/gram/server/gen/user_session_issuers"
	gen "github.com/speakeasy-api/gram/server/gen/user_sessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// The outbound leg is joined on (subject_urn, user_session_issuer_id). These
// tests pin that join, because getting it wrong is not a visibly broken page —
// it is one person's upstream connections shown against another person's name.
func TestListUserSessionsReturnsUpstreams(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	issuer, err := ti.service.CreateUserSessionIssuer(ctx, &issuersgen.CreateUserSessionIssuerPayload{
		SessionToken:         nil,
		ApikeyToken:          nil,
		ProjectSlugInput:     nil,
		Slug:                 "upstream-issuer",
		AuthnChallengeMode:   "chain",
		SessionDurationHours: 24,
	})
	require.NoError(t, err)

	issuerID := uuid.MustParse(issuer.ID)
	subject := urn.NewUserSubject("upstream-subject")
	_, err = seedUserSession(t, ctx, ti.conn, issuerID, subject)
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	seedUpstream(t, ctx, ti.conn, conv.ToNullUUID(*authCtx.ProjectID), issuerID, subject, "mcp.linear.app")

	res, err := ti.service.ListUserSessions(ctx, &gen.ListUserSessionsPayload{
		SessionToken:        nil,
		ApikeyToken:         nil,
		ProjectSlugInput:    nil,
		SubjectUrn:          nil,
		UserSessionIssuerID: nil,
		Status:              nil,
		ClientID:            nil,
		Cursor:              nil,
		Limit:               nil,
	})
	require.NoError(t, err)
	require.Len(t, res.Items, 1)

	upstreams := res.Items[0].Upstreams
	require.Len(t, upstreams, 1, "the subject's upstream session is attached to their inbound session")
	require.Equal(t, "mcp.linear.app", upstreams[0].IssuerSlug)
	require.True(t, upstreams[0].HasRefreshToken, "seeded with a refresh token")
	require.True(t, upstreams[0].AutoRefresh, "always true, whatever the stored preference")
}

// A second subject sharing the issuer must not inherit the first subject's
// upstreams. This is the failure mode the parallel-array join exists to
// prevent: filtering subjects and issuers independently returns the cross
// product.
func TestListUserSessionsUpstreamsDoNotLeakAcrossSubjects(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	issuer, err := ti.service.CreateUserSessionIssuer(ctx, &issuersgen.CreateUserSessionIssuerPayload{
		SessionToken:         nil,
		ApikeyToken:          nil,
		ProjectSlugInput:     nil,
		Slug:                 "upstream-leak-issuer",
		AuthnChallengeMode:   "chain",
		SessionDurationHours: 24,
	})
	require.NoError(t, err)

	issuerID := uuid.MustParse(issuer.ID)
	linked := urn.NewUserSubject("has-upstream")
	unlinked := urn.NewUserSubject("no-upstream")

	_, err = seedUserSession(t, ctx, ti.conn, issuerID, linked)
	require.NoError(t, err)
	_, err = seedUserSession(t, ctx, ti.conn, issuerID, unlinked)
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	seedUpstream(t, ctx, ti.conn, conv.ToNullUUID(*authCtx.ProjectID), issuerID, linked, "mcp.notion.com")

	// Deliberately unfiltered: both subjects have to land on the same page for
	// this to test anything. Filtered to one subject at a time, a page holds a
	// single (subject, issuer) pair, and the cross-product join the parallel
	// arrays exist to prevent returns exactly the same rows as the correct one.
	res, err := ti.service.ListUserSessions(ctx, &gen.ListUserSessionsPayload{
		SessionToken:        nil,
		ApikeyToken:         nil,
		ProjectSlugInput:    nil,
		SubjectUrn:          nil,
		UserSessionIssuerID: nil,
		Status:              nil,
		ClientID:            nil,
		Cursor:              nil,
		Limit:               nil,
	})
	require.NoError(t, err)
	require.Len(t, res.Items, 2)

	bySubject := make(map[string][]*types.UserSessionUpstream, len(res.Items))
	for _, item := range res.Items {
		bySubject[item.SubjectUrn] = item.Upstreams
	}

	require.Len(t, bySubject[linked.String()], 1,
		"the subject holding the remote_session reports their upstream")
	require.Empty(t, bySubject[unlinked.String()],
		"a subject on the same issuer with no remote_session must report no upstreams")
}

// An upstream held through a client with no project of its own — the
// organization-level and global registrations, whose project_id is NULL — still
// belongs to the project whose user_session_issuer minted the session. Scoping
// the page query on the client's project instead would drop it and report the
// brokered session as reaching nothing.
func TestListUserSessionsReturnsUpstreamsForOrgLevelClient(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	issuer, err := ti.service.CreateUserSessionIssuer(ctx, &issuersgen.CreateUserSessionIssuerPayload{
		SessionToken:         nil,
		ApikeyToken:          nil,
		ProjectSlugInput:     nil,
		Slug:                 "org-level-upstream-issuer",
		AuthnChallengeMode:   "chain",
		SessionDurationHours: 24,
	})
	require.NoError(t, err)

	issuerID := uuid.MustParse(issuer.ID)
	subject := urn.NewUserSubject("org-level-subject")
	_, err = seedUserSession(t, ctx, ti.conn, issuerID, subject)
	require.NoError(t, err)

	seedUpstream(t, ctx, ti.conn, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, issuerID, subject, "mcp.sentry.dev")

	res, err := ti.service.ListUserSessions(ctx, &gen.ListUserSessionsPayload{
		SessionToken:        nil,
		ApikeyToken:         nil,
		ProjectSlugInput:    nil,
		SubjectUrn:          nil,
		UserSessionIssuerID: nil,
		Status:              nil,
		ClientID:            nil,
		Cursor:              nil,
		Limit:               nil,
	})
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	require.Len(t, res.Items[0].Upstreams, 1,
		"an upstream on a client with no project of its own still belongs to the issuer's project")
	require.Equal(t, "mcp.sentry.dev", res.Items[0].Upstreams[0].IssuerSlug)
}

// seedUpstream builds one outbound leg: the remote issuer, a client registered
// against it, the attachment binding that client to the inbound session issuer,
// and the session Speakeasy holds for the subject. Returns the client id so a test
// can bind the same client to additional inbound session issuers.
// clientProject is a NullUUID because the client and issuer it registers can be
// project-scoped, organization-level, or global; the invalid case is what the
// org-level coverage below leans on.
func seedUpstream(t *testing.T, ctx context.Context, conn *pgxpool.Pool, clientProject uuid.NullUUID, userSessionIssuerID uuid.UUID, subject urn.SessionSubject, slug string) uuid.UUID {
	t.Helper()

	q := remotesessions_repo.New(conn)

	issuer, err := q.CreateRemoteSessionIssuer(ctx, remotesessions_repo.CreateRemoteSessionIssuerParams{
		ProjectID:                   clientProject,
		OrganizationID:              pgtype.Text{String: "", Valid: false},
		Slug:                        slug,
		Issuer:                      "https://" + slug,
		Name:                        pgtype.Text{String: "", Valid: false},
		LogoAssetID:                 uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ClientSetupDocumentationUrl: pgtype.Text{String: "", Valid: false},
		AuthorizationEndpoint:       pgtype.Text{String: "", Valid: false},
		TokenEndpoint:               pgtype.Text{String: "", Valid: false},
		RevocationEndpoint:          pgtype.Text{String: "", Valid: false},
		RegistrationEndpoint:        pgtype.Text{String: "", Valid: false},
		JwksUri:                     pgtype.Text{String: "", Valid: false},
		ServiceDocumentation:        pgtype.Text{String: "", Valid: false},
		OpPolicyUri:                 pgtype.Text{String: "", Valid: false},
		OpTosUri:                    pgtype.Text{String: "", Valid: false},
		// NOT NULL with no default: an empty array means "the upstream
		// advertised no capability of this kind", which is the honest fixture.
		ScopesSupported:                   []string{},
		GrantTypesSupported:               []string{},
		ResponseTypesSupported:            []string{},
		TokenEndpointAuthMethodsSupported: []string{},
		ClientIDMetadataDocumentSupported: false,
		Oidc:                              false,
		Passthrough:                       false,
	})
	require.NoError(t, err)

	client, err := q.CreateRemoteSessionClientFixture(ctx, remotesessions_repo.CreateRemoteSessionClientFixtureParams{
		ProjectID:               clientProject,
		OrganizationID:          pgtype.Text{String: "", Valid: false},
		RemoteSessionIssuerID:   issuer.ID,
		ClientID:                "client-" + slug,
		ClientSecretEncrypted:   pgtype.Text{String: "", Valid: false},
		ClientIDIssuedAt:        pgtype.Timestamptz{Time: time.Time{}, Valid: false, InfinityModifier: pgtype.Finite},
		ClientSecretExpiresAt:   pgtype.Timestamptz{Time: time.Time{}, Valid: false, InfinityModifier: pgtype.Finite},
		TokenEndpointAuthMethod: pgtype.Text{String: "", Valid: false},
		Scope:                   nil,
		Audience:                pgtype.Text{String: "", Valid: false},
		LegacyCallbackUrl:       false,
	})
	require.NoError(t, err)

	_, err = q.UpsertRemoteSessionFixture(ctx, remotesessions_repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:               subject,
		UserSessionIssuerID:      userSessionIssuerID,
		RemoteSessionClientID:    client.ID,
		AccessTokenOrgEncrypted:  "encrypted-access",
		AccessExpiresAt:          pgtype.Timestamptz{Time: time.Time{}, Valid: false, InfinityModifier: pgtype.Finite},
		RefreshTokenOrgEncrypted: pgtype.Text{String: "encrypted-refresh", Valid: true},
		AuthorizationExpiresAt:   pgtype.Timestamptz{Time: time.Time{}, Valid: false, InfinityModifier: pgtype.Finite},
		RefreshExpiresAt:         pgtype.Timestamptz{Time: time.Time{}, Valid: false, InfinityModifier: pgtype.Finite},
		Scopes:                   []string{"read"},
		Resource:                 pgtype.Text{String: "", Valid: false},
		AutoRefresh:              false,
	})
	require.NoError(t, err)

	return client.ID
}

// A sibling issuer can reuse the same user grant via a live typed offer.
func TestListUserSessionsAttributesSiblingGrantOnlyThroughTypedReach(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	provenance, err := ti.service.CreateUserSessionIssuer(ctx, &issuersgen.CreateUserSessionIssuerPayload{
		SessionToken:         nil,
		ApikeyToken:          nil,
		ProjectSlugInput:     nil,
		Slug:                 "shared-upstream-provenance",
		AuthnChallengeMode:   "chain",
		SessionDurationHours: 24,
	})
	require.NoError(t, err)
	sibling, err := ti.service.CreateUserSessionIssuer(ctx, &issuersgen.CreateUserSessionIssuerPayload{
		SessionToken:         nil,
		ApikeyToken:          nil,
		ProjectSlugInput:     nil,
		Slug:                 "shared-upstream-sibling",
		AuthnChallengeMode:   "chain",
		SessionDurationHours: 24,
	})
	require.NoError(t, err)

	provenanceID := uuid.MustParse(provenance.ID)
	siblingID := uuid.MustParse(sibling.ID)
	subject := urn.NewUserSubject("shared-upstream-subject")

	// The page shows only the sibling's session; the credential was minted
	// through the provenance issuer.
	_, err = seedUserSession(t, ctx, ti.conn, siblingID, subject)
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	clientID := seedUpstream(t, ctx, ti.conn, conv.ToNullUUID(*authCtx.ProjectID), provenanceID, subject, "mcp.shared.example")

	res, err := ti.service.ListUserSessions(ctx, &gen.ListUserSessionsPayload{
		SessionToken:        nil,
		ApikeyToken:         nil,
		ProjectSlugInput:    nil,
		SubjectUrn:          nil,
		UserSessionIssuerID: nil,
		Status:              nil,
		ClientID:            nil,
		Cursor:              nil,
		Limit:               nil,
	})
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	require.Empty(t, res.Items[0].Upstreams, "the sibling sign-in did not mint this grant")

	projectID := *authCtx.ProjectID
	source, err := remotemcprepo.New(ti.conn).CreateServer(ctx, remotemcprepo.CreateServerParams{
		ProjectID: projectID, Name: conv.ToPGText("Shared upstream"), Slug: conv.ToPGText("shared-upstream"),
		TransportType: "streamable-http", Url: "https://shared-upstream.example.test/mcp",
	})
	require.NoError(t, err)
	server, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID: uuid.New(), ProjectID: projectID, Name: conv.ToPGText("Sibling server"), Slug: conv.ToPGText("sibling-server"),
		UserSessionIssuerID: conv.ToNullUUID(siblingID), RemoteMcpServerID: conv.ToNullUUID(source.ID), Visibility: "private",
	})
	require.NoError(t, err)
	offerClientID := seedInventoryOAuthOffer(t, ctx, ti, authCtx.ActiveOrganizationID, projectID, server.ID, clientID)

	res, err = ti.service.ListUserSessions(ctx, &gen.ListUserSessionsPayload{})
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	require.Len(t, res.Items[0].Upstreams, 1)
	require.Equal(t, "mcp.shared.example", res.Items[0].Upstreams[0].IssuerSlug)

	require.NoError(t, authclientbackfill.New(ti.conn).SetAuthClientEnabledFixture(ctx, authclientbackfill.SetAuthClientEnabledFixtureParams{ID: offerClientID, Enabled: false}))
	res, err = ti.service.ListUserSessions(ctx, &gen.ListUserSessionsPayload{})
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	require.Empty(t, res.Items[0].Upstreams, "disabling the offer removes sibling reach")
}

func seedInventoryOAuthOffer(t *testing.T, ctx context.Context, ti *testInstance, organizationID string, projectID, serverID, clientID uuid.UUID) uuid.UUID {
	t.Helper()
	typed := authclientbackfill.New(ti.conn)
	authClient, err := typed.SeedAuthClientFixture(ctx, authclientbackfill.SeedAuthClientFixtureParams{
		OrganizationID: organizationID, ProjectID: conv.ToNullUUID(projectID),
		ClientType: authclientbackfill.TypeRemoteSession, Source: "admin", RemoteSessionClientID: conv.ToNullUUID(clientID),
	})
	require.NoError(t, err)
	require.NoError(t, typed.SeedServerAuthClientLinkFixture(ctx, authclientbackfill.SeedServerAuthClientLinkFixtureParams{
		OrganizationID: organizationID, ProjectID: projectID, McpServerID: serverID, AuthClientID: authClient, Source: "admin",
	}))
	return authClient
}

// A client detached from the issuer that minted the grant keeps live outbound
// tokens, and revoking the Speakeasy session still destroys them. The page has to
// keep listing them or an admin reads an empty page as "nothing to revoke".
func TestListUserSessionsReturnsUpstreamsOnDetachedClient(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	issuer, err := ti.service.CreateUserSessionIssuer(ctx, &issuersgen.CreateUserSessionIssuerPayload{
		SessionToken:         nil,
		ApikeyToken:          nil,
		ProjectSlugInput:     nil,
		Slug:                 "detached-upstream-issuer",
		AuthnChallengeMode:   "chain",
		SessionDurationHours: 24,
	})
	require.NoError(t, err)

	issuerID := uuid.MustParse(issuer.ID)
	subject := urn.NewUserSubject("detached-upstream-subject")
	_, err = seedUserSession(t, ctx, ti.conn, issuerID, subject)
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	_ = seedUpstream(t, ctx, ti.conn, conv.ToNullUUID(*authCtx.ProjectID), issuerID, subject, "mcp.detached.example")

	res, err := ti.service.ListUserSessions(ctx, &gen.ListUserSessionsPayload{
		SessionToken:        nil,
		ApikeyToken:         nil,
		ProjectSlugInput:    nil,
		SubjectUrn:          nil,
		UserSessionIssuerID: nil,
		Status:              nil,
		ClientID:            nil,
		Cursor:              nil,
		Limit:               nil,
	})
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	require.Len(t, res.Items[0].Upstreams, 1,
		"a grant minted through this issuer stays listed after its client is detached")
	require.Equal(t, "mcp.detached.example", res.Items[0].Upstreams[0].IssuerSlug)
}

// An agent's upstream is the exact, still-authorized owner attachment, not
// an independently owned token or an implicit inheritance from its owner.
func TestListUserSessionsAgentAttachmentUpstreams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		mutation       func(context.Context, *testrepo.Queries, attachmentFixtureArgs) (int64, error)
		wantAttached   bool
		wantConstraint string
		hideSessions   bool
		humanRemains   bool
	}{
		{name: "existing owner remote source", wantAttached: true, humanRemains: true},
		{name: "expired access remains refreshable", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentExpiredAccessRemainsRefreshableFixture(ctx, args.Source)
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, wantAttached: true, humanRemains: true},
		{name: "detached binding", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentDetachedBindingFixture(ctx, testrepo.MutateAttachmentDetachedBindingFixtureParams{Project: args.Project, Agent: args.Agent})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, humanRemains: true},
		{name: "revoked binding", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentRevokedBindingFixture(ctx, testrepo.MutateAttachmentRevokedBindingFixtureParams{Project: args.Project, Agent: args.Agent})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, humanRemains: true},
		{name: "reauthenticated same session", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentSupersededGrantGenerationFixture(ctx, args.Source)
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, wantAttached: true, humanRemains: true},
		{name: "deleted source", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentDeletedSourceFixture(ctx, args.Source)
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}},
		{name: "suspended agent", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentSuspendedAgentFixture(ctx, testrepo.MutateAttachmentSuspendedAgentFixtureParams{Agent: args.Agent, Organization: args.Organization})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, humanRemains: true},
		{name: "revoked agent", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentRevokedAgentFixture(ctx, testrepo.MutateAttachmentRevokedAgentFixtureParams{Agent: args.Agent, Organization: args.Organization})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, humanRemains: true},
		{name: "deleted agent", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentDeletedAgentFixture(ctx, testrepo.MutateAttachmentDeletedAgentFixtureParams{Agent: args.Agent, Organization: args.Organization})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, humanRemains: true},
		{name: "owner reassignment required", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentOwnerReassignmentRequiredFixture(ctx, testrepo.MutateAttachmentOwnerReassignmentRequiredFixtureParams{Agent: args.Agent, Organization: args.Organization})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, humanRemains: true},
		{name: "deleted owner", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentDeletedOwnerFixture(ctx, args.Owner)
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, humanRemains: true},
		{name: "inactive owner membership", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentInactiveOwnerMembershipFixture(ctx, testrepo.MutateAttachmentInactiveOwnerMembershipFixtureParams{Owner: pgtype.Text{String: args.Owner, Valid: true}, Organization: args.Organization})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, humanRemains: true},
		{name: "deleted client", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentDeletedClientFixture(ctx, testrepo.MutateAttachmentDeletedClientFixtureParams{Client: args.Client, Project: uuid.NullUUID{UUID: args.Project, Valid: true}})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}},
		{name: "deleted remote issuer", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentDeletedRemoteIssuerFixture(ctx, testrepo.MutateAttachmentDeletedRemoteIssuerFixtureParams{Client: args.Client, Project: uuid.NullUUID{UUID: args.Project, Valid: true}})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}},
		{name: "deleted provenance issuer", hideSessions: true, mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentDeletedProvenanceIssuerFixture(ctx, testrepo.MutateAttachmentDeletedProvenanceIssuerFixtureParams{Provenance: args.Provenance, Project: uuid.NullUUID{UUID: args.Project, Valid: true}})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}},
		{name: "foreign project binding", wantConstraint: "principal_remote_session_bindings_client_scope_check", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentForeignProjectBindingFixture(ctx, testrepo.MutateAttachmentForeignProjectBindingFixtureParams{ForeignProject: args.ForeignProject, Project: args.Project, Agent: args.Agent})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, humanRemains: true},
		{name: "foreign project client", wantConstraint: "principal_remote_session_bindings_client_scope_fkey", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentForeignProjectClientFixture(ctx, testrepo.MutateAttachmentForeignProjectClientFixtureParams{ForeignProject: uuid.NullUUID{UUID: args.ForeignProject, Valid: true}, Client: args.Client, Project: uuid.NullUUID{UUID: args.Project, Valid: true}})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}},
		{name: "foreign project remote issuer", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentForeignProjectRemoteIssuerFixture(ctx, testrepo.MutateAttachmentForeignProjectRemoteIssuerFixtureParams{ForeignProject: uuid.NullUUID{UUID: args.ForeignProject, Valid: true}, Client: args.Client, Project: uuid.NullUUID{UUID: args.Project, Valid: true}})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}},
		// Issuer scope changes cascade into the binding, so the tenant check
		// rejects a provenance issuer that moved to a foreign project or organization.
		{name: "foreign project provenance", wantConstraint: "principal_remote_session_bindings_issuer_scope_check", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentForeignProjectProvenanceFixture(ctx, testrepo.MutateAttachmentForeignProjectProvenanceFixtureParams{ForeignProject: uuid.NullUUID{UUID: args.ForeignProject, Valid: true}, Provenance: args.Provenance, Project: uuid.NullUUID{UUID: args.Project, Valid: true}})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}},
		{name: "foreign organization client", wantConstraint: "principal_remote_session_bindings_client_scope_fkey", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentForeignOrganizationClientFixture(ctx, testrepo.MutateAttachmentForeignOrganizationClientFixtureParams{Client: args.Client, Project: uuid.NullUUID{UUID: args.Project, Valid: true}})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}},
		{name: "foreign organization provenance", wantConstraint: "principal_remote_session_bindings_issuer_scope_check", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentForeignOrganizationProvenanceFixture(ctx, testrepo.MutateAttachmentForeignOrganizationProvenanceFixtureParams{Provenance: args.Provenance, Project: uuid.NullUUID{UUID: args.Project, Valid: true}})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}},
		{name: "different source subject", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentDifferentSourceSubjectFixture(ctx, args.Source)
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}},
		{name: "direct agent source does not bypass attachment", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentDirectAgentSourceDoesNotBypassAttachmentFixture(ctx, testrepo.MutateAttachmentDirectAgentSourceDoesNotBypassAttachmentFixtureParams{AgentSubject: urn.NewAgentSubject(args.Agent), Source: args.Source})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}},
		{name: "different attaching subject", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentDifferentAttachingSubjectFixture(ctx, testrepo.MutateAttachmentDifferentAttachingSubjectFixtureParams{Project: args.Project, Agent: args.Agent})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, humanRemains: true},
		{name: "different source client", wantConstraint: "principal_remote_session_bindings_client_session_fkey", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentDifferentSourceClientFixture(ctx, testrepo.MutateAttachmentDifferentSourceClientFixtureParams{OtherClient: args.OtherClient, Project: args.Project, Agent: args.Agent})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, humanRemains: true},
		// An attachment on another issuer bound to the same client is valid,
		// but it serves calls made through that issuer, not the requesting one.
		{name: "different requesting issuer", mutation: func(ctx context.Context, q *testrepo.Queries, args attachmentFixtureArgs) (int64, error) {
			rows, err := q.MutateAttachmentDifferentRequestingIssuerFixture(ctx, testrepo.MutateAttachmentDifferentRequestingIssuerFixtureParams{Provenance: args.OtherIssuer, Project: args.Project, Agent: args.Agent})
			if err != nil {
				return rows, fmt.Errorf("mutate attachment fixture: %w", err)
			}
			return rows, nil
		}, humanRemains: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			auth, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			require.NotNil(t, auth.ProjectID)
			projectID := *auth.ProjectID
			createIssuer := func(slug string) uuid.UUID {
				issuer, err := ti.service.CreateUserSessionIssuer(ctx, &issuersgen.CreateUserSessionIssuerPayload{
					Slug: slug, AuthnChallengeMode: "chain", SessionDurationHours: 24,
				})
				require.NoError(t, err)
				return uuid.MustParse(issuer.ID)
			}
			requesting := createIssuer("attachment-requesting")
			provenance := requesting
			otherIssuer := createIssuer("attachment-other")
			owner := urn.NewUserSubject(auth.UserID)
			agentID := uuid.New()
			agent := urn.NewAgentSubject(agentID)
			unattached := urn.NewAgentSubject(uuid.New())
			_, err := testrepo.New(ti.conn).CreateAttachmentUpstreamAgentFixture(ctx, testrepo.CreateAttachmentUpstreamAgentFixtureParams{ID: agentID, OrganizationID: auth.ActiveOrganizationID, OwnerUserID: auth.UserID})
			require.NoError(t, err)
			for _, subject := range []urn.SessionSubject{owner, agent, unattached} {
				_, err := seedUserSession(t, ctx, ti.conn, requesting, subject)
				require.NoError(t, err)
			}
			clientID := seedUpstream(t, ctx, ti.conn, conv.ToNullUUID(projectID), provenance, owner, "attachment.example.com")
			var sourceID uuid.UUID
			sourceID, err = testrepo.New(ti.conn).GetAttachmentSourceIDFixture(ctx, testrepo.GetAttachmentSourceIDFixtureParams{RemoteSessionClientID: clientID, SubjectUrn: owner})
			require.NoError(t, err)
			// Bind both clients so mismatches exercise the exact source-client guard.
			otherClient := seedUpstream(t, ctx, ti.conn, conv.ToNullUUID(projectID), provenance, urn.NewUserSubject("other-source"), "other-attachment.example.com")
			foreignProject := uuid.New()
			_, err = testrepo.New(ti.conn).CreateAttachmentForeignProjectFixture(ctx, testrepo.CreateAttachmentForeignProjectFixtureParams{ID: foreignProject, OrganizationID: auth.ActiveOrganizationID})
			require.NoError(t, err)
			_, err = testrepo.New(ti.conn).CreateAttachmentForeignOrganizationFixture(ctx)
			require.NoError(t, err)
			args := attachmentFixtureArgs{
				Project: projectID, Organization: auth.ActiveOrganizationID,
				Agent: agentID, AgentSubject: agent.String(), Owner: auth.UserID,
				Requesting: requesting, Provenance: provenance, Client: clientID, OtherIssuer: otherIssuer,
				Source: sourceID, OtherClient: otherClient, ForeignProject: foreignProject,
			}
			list := func() map[string][]*types.UserSessionUpstream {
				res, err := ti.service.ListUserSessions(ctx, &gen.ListUserSessionsPayload{})
				require.NoError(t, err)
				require.Len(t, res.Items, 3)
				bySubject := make(map[string][]*types.UserSessionUpstream, len(res.Items))
				for _, item := range res.Items {
					bySubject[item.SubjectUrn] = item.Upstreams
				}
				require.Contains(t, bySubject, agent.String(), "attachment projection must retain the agent subject")
				require.Empty(t, bySubject[unattached.String()], "a sibling agent never inherits another agent's attachment")
				return bySubject
			}
			before := list()
			require.Len(t, before[owner.String()], 1)
			require.Empty(t, before[agent.String()], "owner credentials alone do not attach an upstream")
			_, err = testrepo.New(ti.conn).InsertAttachmentFromSourceFixture(ctx, testrepo.InsertAttachmentFromSourceFixtureParams{Project: args.Project, Organization: args.Organization, Agent: args.Agent, Requesting: args.Requesting, Client: args.Client, Source: args.Source})
			require.NoError(t, err)
			attached := list()
			require.Len(t, attached[owner.String()], 1)
			require.Len(t, attached[agent.String()], 1)
			require.Equal(t, attached[owner.String()], attached[agent.String()], "human and agent reference the same existing upstream")
			if tc.mutation != nil {
				_, err = tc.mutation(ctx, testrepo.New(ti.conn), args)
				if tc.wantConstraint != "" {
					// Tenant and exact-session constraints reject invalid state;
					// the existing attachment must remain intact after rejection.
					var pgErr *pgconn.PgError
					require.ErrorAs(t, err, &pgErr)
					require.Equal(t, tc.wantConstraint, pgErr.ConstraintName)
					require.Equal(t, attached, list())
					return
				}
				require.NoError(t, err)
			}
			if tc.hideSessions {
				// The exact source issuer is also the requesting issuer. Deleting
				// it hides its user sessions, not just their attached upstreams.
				res, err := ti.service.ListUserSessions(ctx, &gen.ListUserSessionsPayload{})
				require.NoError(t, err)
				require.Empty(t, res.Items)
				return
			}
			after := list()
			if tc.wantAttached {
				require.Len(t, after[agent.String()], 1)
				require.Equal(t, "attachment.example.com", after[agent.String()][0].IssuerSlug)
				require.True(t, after[agent.String()][0].HasRefreshToken)
			} else {
				require.Empty(t, after[agent.String()], "unavailable attachments must not fall back to the owner's grant")
			}
			if tc.humanRemains {
				require.Len(t, after[owner.String()], 1, "attachment lifecycle must not revoke the owner's upstream")
			}
		})
	}
}

// attachmentFixtureArgs identifies the isolated rows owned by each projection case.
type attachmentFixtureArgs struct {
	Project, Agent, Requesting, Provenance, Client, Source, OtherClient, ForeignProject, OtherIssuer uuid.UUID
	Organization, AgentSubject, Owner                                                                string
}

// Connections judges an upstream by its authorization deadline. The
// registration's session limits end the authorization locally while the
// provider's own deadlines are still live, so they are folded into it: the
// maximum duration always, the inactivity deadline once it has passed.
func TestListUserSessionsUpstreamsProjectLocalLifetime(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	issuer, err := ti.service.CreateUserSessionIssuer(ctx, &issuersgen.CreateUserSessionIssuerPayload{
		SessionToken:         nil,
		ApikeyToken:          nil,
		ProjectSlugInput:     nil,
		Slug:                 "local-lifetime-issuer",
		AuthnChallengeMode:   "chain",
		SessionDurationHours: 24,
	})
	require.NoError(t, err)
	issuerID := uuid.MustParse(issuer.ID)
	subject := urn.NewUserSubject("local-lifetime-subject")
	_, err = seedUserSession(t, ctx, ti.conn, issuerID, subject)
	require.NoError(t, err)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := conv.ToNullUUID(*authCtx.ProjectID)

	clientID := seedUpstream(t, ctx, ti.conn, projectID, issuerID, subject, "local-lifetime.example.test")
	q := remotesessions_repo.New(ti.conn)
	grant, err := q.GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{SubjectUrn: subject, RemoteSessionClientID: clientID})
	require.NoError(t, err)
	require.NoError(t, q.SetRemoteSessionClientLifetimeFixture(ctx, remotesessions_repo.SetRemoteSessionClientLifetimeFixtureParams{
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: int32(time.Hour / time.Second), Valid: true},
		SessionMaximumDurationSeconds:   pgtype.Int4{Int32: int32((8 * time.Hour) / time.Second), Valid: true},
		ID:                              clientID,
		ProjectID:                       projectID,
	}))
	age := func(authorizedAt, lastUsedAt time.Time) {
		t.Helper()
		require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, remotesessions_repo.SetRemoteSessionLifetimeFixtureParams{
			AuthorizedAt: pgtype.Timestamptz{Time: authorizedAt, Valid: true},
			LastUsedAt:   pgtype.Timestamptz{Time: lastUsedAt, Valid: true},
			ID:           grant.ID,
			ProjectID:    projectID,
		}))
	}
	authorizationDeadline := func() time.Time {
		t.Helper()
		res, err := ti.service.ListUserSessions(ctx, &gen.ListUserSessionsPayload{})
		require.NoError(t, err)
		require.Len(t, res.Items, 1)
		require.Len(t, res.Items[0].Upstreams, 1)
		require.NotNil(t, res.Items[0].Upstreams[0].AuthorizationExpiresAt)
		at, err := time.Parse(time.RFC3339, *res.Items[0].Upstreams[0].AuthorizationExpiresAt)
		require.NoError(t, err)
		return at
	}

	authorizedAt := time.Now().Add(-2 * time.Hour)
	age(authorizedAt, time.Now().Add(-10*time.Minute))
	require.WithinDuration(t, authorizedAt.Add(8*time.Hour), authorizationDeadline(), time.Second,
		"a live grant shows its maximum duration, not its moving inactivity deadline")

	lastUsedAt := time.Now().Add(-61 * time.Minute)
	age(authorizedAt, lastUsedAt)
	deadline := authorizationDeadline()
	require.WithinDuration(t, lastUsedAt.Add(time.Hour), deadline, time.Second)
	require.True(t, deadline.Before(time.Now()), "an inactive grant shows as needing reconnection")
}
