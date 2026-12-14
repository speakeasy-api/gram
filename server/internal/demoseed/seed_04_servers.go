package demoseed

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/demoseed/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
)

// serversUserSession is one live user session row; offsets are Postgres
// interval strings applied to now().
type serversUserSession struct {
	n                int
	issuer, client   string
	user             int
	refreshExpiresIn string
	expiresIn        string
	lastUsedAgo      string
	createdAgo       string
}

// serversValidatedSession is one outbound session on the Example OAuth server's CIMD client.
// status "" is the never-validated session (NULL validation_status).
type serversValidatedSession struct {
	n               int32
	status          string
	grantGeneration int64
}

// serversKillswitchOperation is one completed killswitch operation receipt.
type serversKillswitchOperation struct {
	op           string
	prescription string
	operation    string
	hashDigit    string
	version      int32
	state        string
	expiresIn    string
	createdAgo   string
}

// seedServers: MCP servers, gateway endpoints, plugins, meta servers, remote sessions, killswitch.
// demoInertAccessToken is the dummy upstream access token the inert demo sessions hold.
const demoInertAccessToken = "demo-inert-access-token" //nolint:gosec // G101: a fixture placeholder, not a credential

func (s *seeder) seedServers(ctx context.Context) error {
	org := s.orgID()
	proj := s.projectID()
	user := func(k int) string { return s.userID(demoUsers[k-1].handle) }

	if err := s.q.ServersInsertRemoteMCPServers(ctx, repo.ServersInsertRemoteMCPServersParams{
		LinearID:  s.det("remotemcp-linear"),
		ProjectID: proj,
		SlackID:   s.det("remotemcp-slack"),
	}); err != nil {
		return fmt.Errorf("insert demo remote mcp servers: %w", err)
	}

	if err := s.q.ServersInsertUserSessionIssuers(ctx, repo.ServersInsertUserSessionIssuersParams{
		WorkforceID:   s.det("issuer-workforce"),
		OrgID:         org,
		LinearID:      s.det("issuer-linear"),
		ProjectID:     proj,
		SlackID:       s.det("issuer-slack"),
		GatewayID:     s.det("issuer-gateway"),
		CodeGatewayID: s.det("issuer-code-gateway"),
	}); err != nil {
		return fmt.Errorf("insert demo inbound session issuers: %w", err)
	}

	if err := s.q.ServersInsertMCPServers(ctx, repo.ServersInsertMCPServersParams{
		ProjectID:      proj,
		LinearID:       s.det("mcpserver-linear"),
		RemoteLinearID: s.det("remotemcp-linear"),
		IssuerLinearID: s.det("issuer-linear"),
		SlackID:        s.det("mcpserver-slack"),
		RemoteSlackID:  s.det("remotemcp-slack"),
		IssuerSlackID:  s.det("issuer-slack"),
	}); err != nil {
		return fmt.Errorf("insert demo mcp servers: %w", err)
	}

	if err := s.q.ServersInsertHostedToolsetMCPServers(ctx, repo.ServersInsertHostedToolsetMCPServersParams{
		Toolset1:       s.toolset1(),
		SupportMcpSlug: s.spec.OrgSlug + "-openapi-server",
		ProjectID:      proj,
	}); err != nil {
		return fmt.Errorf("insert demo hosted toolset mcp servers: %w", err)
	}
	if err := s.q.ServersInsertHostedToolsetEndpoints(ctx, repo.ServersInsertHostedToolsetEndpointsParams{
		EndpointNamePrefix: s.name("endpoint-hosted-"),
		ProjectID:          proj,
	}); err != nil {
		return fmt.Errorf("insert demo hosted toolset endpoints: %w", err)
	}

	if err := s.q.ServersInsertContractorsBlock(ctx, repo.ServersInsertContractorsBlockParams{
		ID:             s.det("github-contractors-block"),
		OrgID:          org,
		SharedServerID: s.det("mcpserver-slack"),
	}); err != nil {
		return fmt.Errorf("insert demo contractors block: %w", err)
	}
	if err := s.q.ServersInsertSupportDeskGrants(ctx, repo.ServersInsertSupportDeskGrantsParams{
		OrgID:         org,
		Toolset1:      s.toolset1(),
		SlackServerID: s.det("mcpserver-slack"),
	}); err != nil {
		return fmt.Errorf("insert demo support desk grants: %w", err)
	}
	if err := s.q.ServersInsertCheckAccessUserGrants(ctx, repo.ServersInsertCheckAccessUserGrantsParams{
		DirectID:       s.det("github-direct-grant"),
		OrgID:          org,
		DirectUserID:   user(3),
		SharedServerID: s.det("mcpserver-slack"),
		WildcardID:     s.det("github-wildcard-grant"),
		WildcardUserID: user(4),
	}); err != nil {
		return fmt.Errorf("insert demo check access user grants: %w", err)
	}

	n, err := s.q.ServersInsertRoleServerMemberships(ctx, repo.ServersInsertRoleServerMembershipsParams{
		OrgID:           org,
		ProjectID:       proj,
		SupportServerID: s.supportServer(),
	})
	if err != nil {
		return fmt.Errorf("insert demo role server memberships: %w", err)
	}
	if n != 15 {
		return fmt.Errorf("demo seed: expected 15 role server memberships, found %d", n)
	}

	pluginID, err := s.q.ServersInsertEngineeringEssentialsPlugin(ctx, repo.ServersInsertEngineeringEssentialsPluginParams{
		OrgID:     org,
		ProjectID: proj,
	})
	if err != nil {
		return fmt.Errorf("insert demo engineering essentials plugin: %w", err)
	}
	if err := s.q.ServersInsertEngineeringEssentialsAssignment(ctx, repo.ServersInsertEngineeringEssentialsAssignmentParams{
		PluginID: pluginID,
		OrgID:    org,
	}); err != nil {
		return fmt.Errorf("insert demo engineering essentials assignment: %w", err)
	}
	n, err = s.q.ServersInsertEngineeringEssentialsServers(ctx, repo.ServersInsertEngineeringEssentialsServersParams{
		PluginID:  pluginID,
		ProjectID: proj,
	})
	if err != nil {
		return fmt.Errorf("insert demo engineering essentials servers: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("demo seed: expected 1 supplemental server membership, found %d", n)
	}

	if err := s.q.ServersInsertLinearRemoteSessionIssuer(ctx, repo.ServersInsertLinearRemoteSessionIssuerParams{
		ID:        s.det("remote-identity-provider-linear"),
		ProjectID: proj,
		OrgID:     org,
	}); err != nil {
		return fmt.Errorf("insert demo linear outbound session issuer: %w", err)
	}
	if err := s.q.ServersInsertLinearRemoteSessionClient(ctx, repo.ServersInsertLinearRemoteSessionClientParams{
		ID:                    s.det("remote-identity-client-linear"),
		ProjectID:             proj,
		OrgID:                 org,
		RemoteSessionIssuerID: s.det("remote-identity-provider-linear"),
		ClientID:              "https://clients.example.com/" + s.name("linear") + ".json",
	}); err != nil {
		return fmt.Errorf("insert demo linear outbound session client: %w", err)
	}
	if err := s.q.ServersStampRemoteSessionIssuer(ctx, repo.ServersStampRemoteSessionIssuerParams{
		RemoteSessionIssuerID: s.det("remote-identity-provider-linear"),
		McpServerID:           s.det("mcpserver-linear"),
		ProjectID:             proj,
	}); err != nil {
		return fmt.Errorf("stamp demo linear outbound session issuer: %w", err)
	}
	if err := s.q.ServersInsertServerClientAssociation(ctx, repo.ServersInsertServerClientAssociationParams{
		ID:                    s.det("server-client-association-linear"),
		ProjectID:             proj,
		OrgID:                 org,
		McpServerID:           s.det("mcpserver-linear"),
		RemoteSessionClientID: s.det("remote-identity-client-linear"),
	}); err != nil {
		return fmt.Errorf("associate demo linear server with its client: %w", err)
	}
	if err := s.q.ServersUpsertLinearProtectedResource(ctx, repo.ServersUpsertLinearProtectedResourceParams{
		ID:        s.det("protected-resource-linear"),
		ProjectID: proj,
		OrgID:     org,
	}); err != nil {
		return fmt.Errorf("upsert demo linear protected resource: %w", err)
	}
	if err := s.seedVendorApps(ctx); err != nil {
		return err
	}
	for _, candidate := range []struct {
		server  string
		status  string
		ageDays int32
	}{
		{server: "linear", status: "active", ageDays: 1},
		{server: "slack", status: "rejected", ageDays: 2},
		{server: "notion-app", status: "archived", ageDays: 3},
	} {
		if err := s.q.ServersInsertRegistryPromotionCandidate(ctx, repo.ServersInsertRegistryPromotionCandidateParams{
			ID: s.det("registry-promotion-" + candidate.status), OrgID: org, ProjectID: proj,
			McpServerID: s.det("mcpserver-" + candidate.server), RemoteMcpServerID: s.det("remotemcp-" + candidate.server),
			CurationStatus: candidate.status, AgeDays: candidate.ageDays,
		}); err != nil {
			return fmt.Errorf("insert synthetic catalogue promotion %s: %w", candidate.status, err)
		}
	}
	if err := s.q.ServersInsertSlackIdentityHeader(ctx, repo.ServersInsertSlackIdentityHeaderParams{
		ID:                s.det("agent-identity-header-slack"),
		RemoteMcpServerID: s.det("remotemcp-slack"),
	}); err != nil {
		return fmt.Errorf("insert demo slack identity header: %w", err)
	}

	if err := s.q.ServersInsertMetaMCPServer(ctx, repo.ServersInsertMetaMCPServerParams{
		ID:                  s.det("metamcp-1"),
		OrgID:               org,
		ProjectID:           proj,
		UserSessionIssuerID: s.det("issuer-gateway"),
	}); err != nil {
		return fmt.Errorf("insert demo meta mcp server: %w", err)
	}
	if err := s.q.ServersInsertMetaMCPServerMembers(ctx, repo.ServersInsertMetaMCPServerMembersParams{
		SupportMemberID: s.det("metamember-support"),
		ProjectID:       proj,
		MetaID:          s.det("metamcp-1"),
		SupportServerID: s.supportServer(),
		LinearMemberID:  s.det("metamember-linear"),
		LinearServerID:  s.det("mcpserver-linear"),
		SlackMemberID:   s.det("metamember-slack"),
		SlackServerID:   s.det("mcpserver-slack"),
	}); err != nil {
		return fmt.Errorf("insert demo meta mcp server members: %w", err)
	}
	if err := s.q.ServersInsertCodeGateway(ctx, repo.ServersInsertCodeGatewayParams{
		ID:                  s.det("metamcp-code"),
		OrgID:               org,
		ProjectID:           proj,
		UserSessionIssuerID: s.det("issuer-code-gateway"),
	}); err != nil {
		return fmt.Errorf("insert demo code gateway: %w", err)
	}
	if err := s.q.ServersInsertCodeGatewayMembers(ctx, repo.ServersInsertCodeGatewayMembersParams{
		SupportMemberID: s.det("metamember-code-support"),
		ProjectID:       proj,
		MetaID:          s.det("metamcp-code"),
		SupportServerID: s.supportServer(),
		OauthMemberID:   s.det("metamember-code-sign-in"),
		OauthServerID:   s.det("mcpserver-linear"),
	}); err != nil {
		return fmt.Errorf("insert demo code gateway members: %w", err)
	}
	if err := s.q.ServersInsertCodeGatewayEndpoint(ctx, repo.ServersInsertCodeGatewayEndpointParams{
		ID:        s.det("endpoint-code"),
		ProjectID: proj,
		MetaID:    s.det("metamcp-code"),
		Slug:      s.spec.OrgSlug + "-code-gateway",
	}); err != nil {
		return fmt.Errorf("insert demo code gateway endpoint: %w", err)
	}
	if err := s.q.ServersInsertRemovedGatewayMember(ctx, repo.ServersInsertRemovedGatewayMemberParams{
		ID:        s.det("metamember-github"),
		ProjectID: proj,
		MetaID:    s.det("metamcp-1"),
		ServerID:  s.det("mcpserver-linear-app"),
	}); err != nil {
		return fmt.Errorf("insert demo removed gateway member: %w", err)
	}
	if err := s.q.ServersInsertGatewayEndpoints(ctx, repo.ServersInsertGatewayEndpointsParams{
		GatewayEndpointID: s.det("endpoint-gateway"),
		ProjectID:         proj,
		MetaID:            s.det("metamcp-1"),
		GatewaySlug:       s.spec.OrgSlug + "-gateway",
		LinearEndpointID:  s.det("endpoint-linear"),
		LinearServerID:    s.det("mcpserver-linear"),
		LinearSlug:        s.spec.OrgSlug + "-example-oauth",
		SlackEndpointID:   s.det("endpoint-slack"),
		SlackServerID:     s.det("mcpserver-slack"),
		SlackSlug:         s.spec.OrgSlug + "-example-shared-credential",
	}); err != nil {
		return fmt.Errorf("insert demo gateway endpoints: %w", err)
	}
	if err := s.seedServersEMA(ctx); err != nil {
		return err
	}
	if err := s.seedServersShadowOfficial(ctx); err != nil {
		return err
	}

	if err := s.q.ServersInsertUserSessionClients(ctx, repo.ServersInsertUserSessionClientsParams{
		LinearClientID:  s.det("usc-linear"),
		ProjectID:       proj,
		OrgID:           org,
		LinearIssuerID:  s.det("issuer-linear"),
		SlackClientID:   s.det("usc-slack"),
		SlackIssuerID:   s.det("issuer-slack"),
		GatewayClientID: s.det("usc-gateway"),
		GatewayIssuerID: s.det("issuer-gateway"),
	}); err != nil {
		return fmt.Errorf("insert demo inbound session clients: %w", err)
	}

	if err := s.q.ServersInsertOrganizationGatewayClient(ctx, repo.ServersInsertOrganizationGatewayClientParams{
		ID: s.det("usc-organization-gateway"), OrgID: org, IssuerID: s.det("issuer-workforce"),
	}); err != nil {
		return fmt.Errorf("insert organization gateway client: %w", err)
	}
	for i, userNumber := range []int{1, 6, 4} {
		days := int32(i + 1)
		if i == 2 {
			days = -1
		}
		if err := s.q.ServersInsertOrganizationGatewaySession(ctx, repo.ServersInsertOrganizationGatewaySessionParams{
			ID: s.det("org-gateway-session-" + strconv.Itoa(i+1)), OrgID: org, IssuerID: s.det("issuer-workforce"),
			ClientID: s.det("usc-organization-gateway"), UserID: user(userNumber),
			Jti:              s.det("org-gateway-session-" + strconv.Itoa(i+1)).String(),
			RefreshTokenHash: "demo-inert:" + s.det("org-gateway-session-"+strconv.Itoa(i+1)).String(),
			RefreshExpiresIn: strconv.Itoa(int(days)) + " days", LastUsedAgo: strconv.Itoa(i+1) + " hours", CreatedAgo: strconv.Itoa(i+1) + " days",
		}); err != nil {
			return fmt.Errorf("insert organization gateway session: %w", err)
		}
	}

	userSessions := []serversUserSession{
		{n: 6, issuer: "linear", client: "linear", user: 1, refreshExpiresIn: "11 days", expiresIn: "6 hours", lastUsedAgo: "40 minutes", createdAgo: "10 days"},
		{n: 7, issuer: "linear", client: "linear", user: 3, refreshExpiresIn: "9 days", expiresIn: "4 hours", lastUsedAgo: "3 hours", createdAgo: "9 days"},
		{n: 8, issuer: "slack", client: "slack", user: 2, refreshExpiresIn: "12 days", expiresIn: "9 hours", lastUsedAgo: "1 hour", createdAgo: "8 days"},
		{n: 9, issuer: "slack", client: "slack", user: 5, refreshExpiresIn: "10 days", expiresIn: "2 hours", lastUsedAgo: "20 hours", createdAgo: "7 days"},
		// The engineering manager reaches everything through the gateway, which
		// is the whole point of a meta server; without this he was the one person
		// with no connection at all.
		{n: 10, issuer: "gateway", client: "gateway", user: 6, refreshExpiresIn: "13 days", expiresIn: "7 hours", lastUsedAgo: "2 hours", createdAgo: "13 days"},
		{n: 11, issuer: "gateway", client: "gateway", user: 4, refreshExpiresIn: "5 days", expiresIn: "1 hour", lastUsedAgo: "5 hours", createdAgo: "12 days"},
	}
	for _, us := range userSessions {
		num := strconv.Itoa(us.n)
		if err := s.q.ServersInsertUserSession(ctx, repo.ServersInsertUserSessionParams{
			ID:                  s.det("user-session-" + num),
			ProjectID:           proj,
			OrgID:               org,
			UserSessionIssuerID: s.det("issuer-" + us.issuer),
			UserSessionClientID: s.det("usc-" + us.client),
			UserID:              user(us.user),
			Jti:                 "demo-jti-" + num,
			RefreshTokenHash:    s.det("user-session-refresh-" + num).String(),
			RefreshExpiresIn:    us.refreshExpiresIn,
			ExpiresIn:           us.expiresIn,
			LastUsedAgo:         us.lastUsedAgo,
			CreatedAgo:          us.createdAgo,
		}); err != nil {
			return fmt.Errorf("insert demo user session %d: %w", us.n, err)
		}
	}

	if err := s.q.ServersInsertAttachmentClient(ctx, repo.ServersInsertAttachmentClientParams{
		ID:                    s.det("attachment-client"),
		ProjectID:             proj,
		OrgID:                 org,
		RemoteSessionIssuerID: s.det("remote-identity-provider-linear"),
	}); err != nil {
		return fmt.Errorf("insert demo attachment client: %w", err)
	}
	// The legacy callback client above stays unbound: Speakeasy allows one
	// client per (inbound session issuer, outbound issuer) pair, and the Example OAuth server's main
	// client already holds that pair. Exact-session attachments use the main
	// client, so the Example OAuth server offers one OAuth client.
	if err := s.seedAuthClients(ctx); err != nil {
		return err
	}
	// Each seeded sign-in carries the choice its consent page would have
	// recorded for every server it reaches: the Example OAuth server through
	// its main client, the Example Shared Credential server with no upstream
	// authentication.
	personalOffers := map[string]string{
		"linear": "auth-client-linear", "linear-app": "auth-client-linear-app", "notion-app": "auth-client-notion-app", "ema-wiki": "auth-client-ema-wiki",
	}
	typedChoice := func(server string) uuid.NullUUID {
		if server == "slack" {
			return uuid.NullUUID{UUID: s.sharedSourceAuthClient(), Valid: true}
		}
		if key, ok := personalOffers[server]; ok {
			return uuid.NullUUID{UUID: s.det(key), Valid: true}
		}
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	}

	choices := []struct {
		session int
		server  string
		client  string
	}{
		{session: 6, server: "linear", client: "remote-identity-client-linear"},
		{session: 7, server: "linear", client: "remote-identity-client-linear"},
		{session: 8, server: "slack", client: ""},
		{session: 9, server: "slack", client: ""},
		{session: 10, server: "linear", client: "remote-identity-client-linear"},
		{session: 10, server: "slack", client: ""},
		{session: 11, server: "linear", client: "remote-identity-client-linear"},
		{session: 11, server: "slack", client: ""},
	}
	for _, c := range choices {
		num := strconv.Itoa(c.session)
		client := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
		if c.client != "" {
			client = uuid.NullUUID{UUID: s.det(c.client), Valid: true}
		}
		if err := s.q.ServersInsertUpstreamClientChoice(ctx, repo.ServersInsertUpstreamClientChoiceParams{
			ID:                    s.det("upstream-client-choice-" + num + "-" + c.server),
			ProjectID:             proj,
			OrgID:                 org,
			CredentialKind:        upstreamclients.CredentialKindUserSession,
			CredentialID:          s.det("user-session-" + num),
			McpServerID:           s.det("mcpserver-" + c.server),
			RemoteSessionClientID: client,
			AuthClientID:          typedChoice(c.server),
			Source:                upstreamclients.SelectionSourceIssuance,
		}); err != nil {
			return fmt.Errorf("insert demo outbound client choice for session %d on %s: %w", c.session, c.server, err)
		}
	}
	// Organization authorizations include Example OAuth, Example Shared
	// Credential, Acme Wiki, Linear and Notion, including on the expired
	// history row (the local fixtures add the Enterprise Sign-In (ID-JAG)
	// Server's). An organization sign-in reaches
	// every server in the organization, including one with a sign-in of its own.
	for i := 1; i <= 3; i++ {
		// Support Tools ("shadow-official") has no outbound client, so the
		// choice there is no-auth, as on Example Shared Credential.
		for _, server := range []string{"linear", "slack", "ema-wiki", "linear-app", "notion-app", "shadow-official"} {
			client := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
			switch server {
			case "linear":
				client = uuid.NullUUID{UUID: s.det("remote-identity-client-linear"), Valid: true}
			case "ema-wiki":
				client = uuid.NullUUID{UUID: s.det("ema-client-wiki"), Valid: true}
			case "linear-app", "notion-app":
				client = uuid.NullUUID{UUID: s.det("remote-identity-client-" + server), Valid: true}
			}
			if err := s.q.ServersInsertUpstreamClientChoice(ctx, repo.ServersInsertUpstreamClientChoiceParams{
				ID: s.det("org-gateway-choice-" + strconv.Itoa(i) + "-" + server), ProjectID: proj, OrgID: org,
				CredentialKind: upstreamclients.CredentialKindUserSession, CredentialID: s.det("org-gateway-session-" + strconv.Itoa(i)),
				McpServerID: s.det("mcpserver-" + server), RemoteSessionClientID: client, AuthClientID: typedChoice(server), Source: upstreamclients.SelectionSourceIssuance,
			}); err != nil {
				return fmt.Errorf("insert organization gateway upstream choice: %w", err)
			}
		}
	}

	// Every session holds the dummy token, stored the way the product stores
	// tokens, so it reads as connected until the fixture servers phase swaps
	// in MCP fixture tokens; the expired history rows keep it.
	dummyAccess := upstreamtokens.RemoteSessionTokens{AccessToken: demoInertAccessToken, RefreshToken: "", KeepRefreshToken: false}
	for _, account := range []struct {
		key     string
		person  int
		expires time.Duration
	}{
		{key: "attachment-session", person: 1, expires: 7 * 24 * time.Hour},
		{key: "attachment-session-expired", person: 2, expires: -time.Hour},
	} {
		sessionOrg, err := s.q.ServersInsertAttachmentSession(ctx, repo.ServersInsertAttachmentSessionParams{
			ID: s.det(account.key), UserID: user(account.person), UserSessionIssuerID: s.det("issuer-linear"),
			RemoteSessionClientID: s.det("remote-identity-client-linear"), ExpiresIn: pgtype.Interval{Microseconds: account.expires.Microseconds(), Days: 0, Months: 0, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("insert demo attachment session: %w", err)
		}
		if err := s.setSessionTokens(ctx, s.det(account.key), sessionOrg, dummyAccess); err != nil {
			return fmt.Errorf("demo attachment session: %w", err)
		}
	}

	// Members 1 and 2 hold the attached sessions above, never validated; a
	// person holds one session per client, so the validation spread goes to
	// members 3 to 6.
	validated := []serversValidatedSession{
		{n: 3, status: "valid", grantGeneration: 3},
		{n: 4, status: "rejected_by_member", grantGeneration: 2},
		{n: 5, status: "inactive", grantGeneration: 1},
		{n: 6, status: "unknown", grantGeneration: 1},
	}
	for _, v := range validated {
		sessionID := s.det("validated-session-" + strconv.Itoa(int(v.n)))
		sessionOrg, err := s.q.ServersInsertValidatedSession(ctx, repo.ServersInsertValidatedSessionParams{
			ID:                    sessionID,
			UserID:                user(int(v.n)),
			UserSessionIssuerID:   s.det("issuer-linear"),
			RemoteSessionClientID: s.det("remote-identity-client-linear"),
			GrantGeneration:       v.grantGeneration,
			Status:                v.status,
			HoursAgo:              v.n,
			DaysAgo:               v.n + 2,
		})
		if err != nil {
			return fmt.Errorf("insert demo validated remote session %d: %w", v.n, err)
		}
		if err := s.setSessionTokens(ctx, sessionID, sessionOrg, dummyAccess); err != nil {
			return fmt.Errorf("demo validated remote session %d: %w", v.n, err)
		}
	}

	// Show both a working connection and an expired delegated connection.
	for _, agent := range []int{1, 4} {
		num := strconv.Itoa(agent)
		person, session := 1, "attachment-session"
		if agent == 4 {
			person, session = 2, "attachment-session-expired"
		}
		if err := s.q.ServersInsertAttachmentBinding(ctx, repo.ServersInsertAttachmentBindingParams{
			ID:                    s.det("attachment-binding-" + num),
			ProjectID:             proj,
			OrgID:                 org,
			PrincipalID:           s.det("managed-agent-" + num),
			UserSessionIssuerID:   s.det("issuer-linear"),
			RemoteSessionClientID: s.det("remote-identity-client-linear"),
			AttachedByUserID:      user(person),
			RemoteSessionID:       s.det(session),
		}); err != nil {
			return fmt.Errorf("insert demo attachment binding %d: %w", agent, err)
		}
	}
	for _, agent := range []int{1, 4} {
		num := strconv.Itoa(agent)
		if err := s.q.ServersInsertAgentConnectGrant(ctx, repo.ServersInsertAgentConnectGrantParams{
			ID:          s.det("agent-connect-grant-" + num),
			OrgID:       org,
			AgentID:     s.det("managed-agent-" + num),
			McpServerID: s.det("mcpserver-linear"),
			ProjectID:   proj,
		}); err != nil {
			return fmt.Errorf("insert demo agent connect grant %d: %w", agent, err)
		}
	}

	if err := s.q.ServersInsertKillswitchPrescriptions(ctx, repo.ServersInsertKillswitchPrescriptionsParams{
		ActiveSelectedID: s.det("killswitch-active-selected"),
		OrgID:            org,
		User1:            user(1),
		ActiveAllID:      s.det("killswitch-active-all"),
		ScheduledAllID:   s.det("killswitch-scheduled-all"),
		User3:            user(3),
		ChangedID:        s.det("killswitch-changed"),
		User2:            user(2),
		LiftedID:         s.det("killswitch-lifted"),
		User4:            user(4),
		ExpiredID:        s.det("killswitch-expired"),
		User5:            user(5),
	}); err != nil {
		return fmt.Errorf("insert demo killswitch prescriptions: %w", err)
	}
	if err := s.q.ServersInsertKillswitchPrescriptionVersions(ctx, repo.ServersInsertKillswitchPrescriptionVersionsParams{
		OrgID:            org,
		ActiveSelectedID: s.det("killswitch-active-selected"),
		ActiveAllID:      s.det("killswitch-active-all"),
		ScheduledAllID:   s.det("killswitch-scheduled-all"),
		ChangedID:        s.det("killswitch-changed"),
		LiftedID:         s.det("killswitch-lifted"),
		ExpiredID:        s.det("killswitch-expired"),
	}); err != nil {
		return fmt.Errorf("insert demo killswitch prescription versions: %w", err)
	}
	if err := s.q.ServersInsertKillswitchVersionResources(ctx, repo.ServersInsertKillswitchVersionResourcesParams{
		OrgID:            org,
		ActiveSelectedID: s.det("killswitch-active-selected"),
		SupportServerID:  s.supportServer(),
		ChangedID:        s.det("killswitch-changed"),
		VendorServerID:   s.det("mcpserver-linear-app"),
		LinearServerID:   s.det("mcpserver-linear"),
		LiftedID:         s.det("killswitch-lifted"),
		SlackServerID:    s.det("mcpserver-slack"),
		ExpiredID:        s.det("killswitch-expired"),
	}); err != nil {
		return fmt.Errorf("insert demo killswitch version resources: %w", err)
	}
	if err := s.q.ServersInsertKillswitchExpiryEvent(ctx, repo.ServersInsertKillswitchExpiryEventParams{
		OrgID:          org,
		PrescriptionID: s.det("killswitch-expired"),
	}); err != nil {
		return fmt.Errorf("insert demo killswitch expiry event: %w", err)
	}

	operations := []serversKillswitchOperation{
		{op: "active-selected-v1", prescription: "active-selected", operation: "activate", hashDigit: "1", version: 1, state: "active", expiresIn: "22 days", createdAgo: "8 days"},
		{op: "active-all-v1", prescription: "active-all", operation: "activate", hashDigit: "2", version: 1, state: "active", expiresIn: "23 days", createdAgo: "7 days"},
		{op: "scheduled-all-v1", prescription: "scheduled-all", operation: "activate", hashDigit: "3", version: 1, state: "active", expiresIn: "29 days 23 hours", createdAgo: "1 hour"},
		{op: "changed-v1", prescription: "changed", operation: "activate", hashDigit: "4", version: 1, state: "active", expiresIn: "24 days", createdAgo: "6 days"},
		{op: "changed-v2", prescription: "changed", operation: "change", hashDigit: "5", version: 2, state: "active", expiresIn: "28 days", createdAgo: "2 days"},
		{op: "lifted-v1", prescription: "lifted", operation: "activate", hashDigit: "6", version: 1, state: "active", expiresIn: "25 days", createdAgo: "5 days"},
		{op: "lifted-v2", prescription: "lifted", operation: "deactivate", hashDigit: "7", version: 2, state: "inactive", expiresIn: "29 days 12 hours", createdAgo: "12 hours"},
		{op: "expired-v1", prescription: "expired", operation: "activate", hashDigit: "8", version: 1, state: "active", expiresIn: "26 days", createdAgo: "4 days"},
	}
	for _, o := range operations {
		if err := s.q.ServersInsertKillswitchOperation(ctx, repo.ServersInsertKillswitchOperationParams{
			OrgID:               org,
			OperationID:         s.det("killswitch-operation-" + o.op),
			ActorUserID:         user(6),
			Operation:           o.operation,
			HashDigit:           o.hashDigit,
			PrescriptionID:      s.det("killswitch-" + o.prescription),
			PrescriptionVersion: o.version,
			State:               o.state,
			ExpiresIn:           o.expiresIn,
			CreatedAgo:          o.createdAgo,
		}); err != nil {
			return fmt.Errorf("insert demo killswitch operation %s: %w", o.op, err)
		}
	}

	if err := s.seedInspect(ctx); err != nil {
		return err
	}
	return nil
}

func (s *seeder) sharedSourceAuthClient() uuid.UUID {
	return authclientbackfill.HeaderClientID(s.orgID(), "remote", s.det("remotemcp-slack"), s.det("agent-identity-header-slack"), "static_credential")
}

func seedAuthClientEMA(ctx context.Context, q *repo.Queries, org string, projectID, authClientID, bindingID uuid.UUID) error {
	n, err := q.ServersInsertAuthClientEMA(ctx, repo.ServersInsertAuthClientEMAParams{AuthClientID: authClientID, BindingID: bindingID, OrgID: org, ProjectID: projectID})
	if err != nil {
		return fmt.Errorf("insert typed EMA client details: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("insert typed EMA client details: expected 1 ready binding, found %d", n)
	}
	return nil
}

// seedAuthClients records the Example OAuth server's OAuth client as the
// upstream OAuth migration derives it, under the MCP Fixture OAuth provider.
// It also records a token an administrator created, which that server also
// offers, with who may use it, and the token chosen for an app that signs in
// to the Example OAuth server without a browser.
func (s *seeder) seedAuthClients(ctx context.Context) error {
	org := s.orgID()
	proj := s.projectID()

	clients := []repo.ServersInsertAuthClientParams{
		{ID: s.sharedSourceAuthClient(), OrgID: org, ProjectID: proj, ClientType: "static_credential", Source: "backfill", Name: "Static credential", RemoteSessionClientID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}},
		{ID: s.det("auth-client-linear"), OrgID: org, ProjectID: proj, ClientType: "remote_session", Source: "backfill", Name: "Fixture OAuth sign-in", RemoteSessionClientID: uuid.NullUUID{UUID: s.det("remote-identity-client-linear"), Valid: true}},
		{ID: s.det("auth-client-ema-wiki"), OrgID: org, ProjectID: proj, ClientType: "ema", Source: "backfill", Name: "Acme Wiki", RemoteSessionClientID: uuid.NullUUID{UUID: s.det("ema-client-wiki"), Valid: true}},
		{ID: s.det("auth-client-github-token"), OrgID: org, ProjectID: proj, ClientType: "static_credential", Source: "admin", Name: "Shared service token", RemoteSessionClientID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}},
	}
	for _, client := range clients {
		if err := s.q.ServersInsertAuthClient(ctx, client); err != nil {
			return fmt.Errorf("insert demo auth client %s: %w", client.Name, err)
		}
	}
	if err := seedAuthClientEMA(ctx, s.q, org, proj, s.det("auth-client-ema-wiki"), s.det("ema-binding-wiki")); err != nil {
		return err
	}
	if err := s.q.ServersInsertAuthClientHeader(ctx, repo.ServersInsertAuthClientHeaderParams{
		ID: s.det("auth-client-github-token-header"), AuthClientID: s.det("auth-client-github-token"), OrgID: org,
		Name: "Authorization", Value: "Bearer demo-placeholder",
	}); err != nil {
		return fmt.Errorf("insert demo auth client header: %w", err)
	}

	associations := []struct{ key, server, client string }{
		{"auth-client-assoc-linear", "mcpserver-linear", "auth-client-linear"},
		{"auth-client-assoc-ema-wiki", "mcpserver-ema-wiki", "auth-client-ema-wiki"},
		{"auth-client-assoc-linear-token", "mcpserver-linear", "auth-client-github-token"},
	}
	for _, a := range associations {
		if err := s.q.ServersInsertServerAuthClient(ctx, repo.ServersInsertServerAuthClientParams{
			ID: s.det(a.key), ProjectID: proj, OrgID: org, McpServerID: s.det(a.server), AuthClientID: s.det(a.client),
		}); err != nil {
			return fmt.Errorf("associate demo auth client %s: %w", a.key, err)
		}
	}
	if err := s.q.ServersInsertServerAuthClient(ctx, repo.ServersInsertServerAuthClientParams{
		ID: s.det("auth-client-assoc-slack"), ProjectID: proj, OrgID: org,
		McpServerID: s.det("mcpserver-slack"), AuthClientID: s.sharedSourceAuthClient(),
	}); err != nil {
		return fmt.Errorf("offer demo static credential: %w", err)
	}
	n, err := s.q.ServersCopyStaticCredentialHeader(ctx, repo.ServersCopyStaticCredentialHeaderParams{
		ID: s.det("auth-client-slack-header"), AuthClientID: s.sharedSourceAuthClient(),
		OrgID: org, ProjectID: proj, HeaderID: s.det("agent-identity-header-slack"),
	})
	if err != nil {
		return fmt.Errorf("copy demo static credential header: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("copy demo static credential header: expected 1 source row, found %d", n)
	}
	if err := s.q.ServersInsertAuthClientRoleGrants(ctx, repo.ServersInsertAuthClientRoleGrantsParams{
		OrgID: org, AuthClientID: s.det("auth-client-github-token"),
		UseID: s.det("auth-client-github-token-use"), BlockID: s.det("auth-client-github-token-block"),
	}); err != nil {
		return fmt.Errorf("insert demo auth client role grants: %w", err)
	}

	// The Example OAuth server offers two credentials, so the app that signs in without a
	// browser has its choice made by an administrator.
	if err := s.q.ServersInsertHeadlessClient(ctx, repo.ServersInsertHeadlessClientParams{
		ID: s.det("usc-nightly-report"), ProjectID: proj, OrgID: org, IssuerID: s.det("issuer-linear"),
	}); err != nil {
		return fmt.Errorf("insert demo headless client: %w", err)
	}
	if err := s.q.ServersInsertIssuanceProfile(ctx, repo.ServersInsertIssuanceProfileParams{
		ID: s.det("issuance-profile-nightly-report"), OrgID: org, ProjectID: proj, IssuerID: s.det("issuer-linear"),
		ClientID: s.det("usc-nightly-report"), Name: "Nightly report job",
	}); err != nil {
		return fmt.Errorf("insert demo issuance profile: %w", err)
	}
	if err := s.q.ServersInsertIssuanceProfileChoice(ctx, repo.ServersInsertIssuanceProfileChoiceParams{
		ID: s.det("issuance-profile-nightly-report-linear"), ProjectID: proj, OrgID: org,
		ProfileID: s.det("issuance-profile-nightly-report"), McpServerID: s.det("mcpserver-linear"), AuthClientID: s.det("auth-client-github-token"),
	}); err != nil {
		return fmt.Errorf("insert demo issuance profile choice: %w", err)
	}

	// The identity-bound assistant reaches the Example OAuth server, which offers a person's own
	// account and the shared token, so its turns need a choice in each context
	// they run in: person-backed dashboard turns, and userless ones, which can
	// only use a shared credential.
	if err := s.q.ServersAttachAssistantServer(ctx, repo.ServersAttachAssistantServerParams{
		ID: s.det("assistant-bound-linear"), AssistantID: s.det("assistant-bound"), McpServerID: s.det("mcpserver-linear"), ProjectID: proj,
	}); err != nil {
		return fmt.Errorf("attach demo assistant server: %w", err)
	}
	for _, profile := range []struct{ key, context string }{
		{key: "execution-profile-bound", context: "user_backed"},
		{key: "execution-profile-bound-userless", context: "userless"},
	} {
		if err := s.q.ServersInsertExecutionProfile(ctx, repo.ServersInsertExecutionProfileParams{
			ID: s.det(profile.key), OrgID: org, ProjectID: proj, AssistantID: s.det("assistant-bound"),
			TriggerInstanceID: s.det("assistant-dashboard-bound"), ExecutionContext: profile.context,
		}); err != nil {
			return fmt.Errorf("insert demo %s execution profile: %w", profile.context, err)
		}
		if err := s.q.ServersInsertExecutionProfileVersion(ctx, repo.ServersInsertExecutionProfileVersionParams{
			ID: s.det(profile.key + "-v1"), ProfileID: s.det(profile.key), OrgID: org, ProjectID: proj,
		}); err != nil {
			return fmt.Errorf("insert demo %s execution profile version: %w", profile.context, err)
		}
		if err := s.q.ServersInsertExecutionProfileChoice(ctx, repo.ServersInsertExecutionProfileChoiceParams{
			ID: s.det(profile.key + "-v1-linear"), ProjectID: proj, OrgID: org, VersionID: s.det(profile.key + "-v1"),
			McpServerID: s.det("mcpserver-linear"), AuthClientID: s.det("auth-client-github-token"),
		}); err != nil {
			return fmt.Errorf("insert demo %s execution profile choice: %w", profile.context, err)
		}
	}
	return nil
}

// seedServersEMA: Enterprise Managed Authorization. Acme Identity is a
// fictional company identity provider. The workforce issuer trusts it for
// inbound EMA (ID-JAGs) only, so the other servers' sign-in is unaffected.
// The working Enterprise Sign-In (ID-JAG) Server that signs in through it is
// local-only (seedLocalEnterpriseSignIn). Runs after role distribution, so
// plugins skip Acme Wiki.
func (s *seeder) seedServersEMA(ctx context.Context) error {
	org := s.orgID()
	workforce := s.det("issuer-workforce")

	if err := s.q.ServersInsertEMAIdentityProvider(ctx, repo.ServersInsertEMAIdentityProviderParams{
		ID:    s.det("ema-idp"),
		OrgID: org,
	}); err != nil {
		return fmt.Errorf("insert demo ema identity provider: %w", err)
	}
	if err := s.q.ServersInsertEMAIdentityProviderClient(ctx, repo.ServersInsertEMAIdentityProviderClientParams{
		ID:                    s.det("ema-idp-client"),
		OrgID:                 org,
		RemoteSessionIssuerID: s.det("ema-idp"),
	}); err != nil {
		return fmt.Errorf("insert demo ema identity provider client: %w", err)
	}
	if err := s.setClientSecret(ctx, s.det("ema-idp-client"), uuid.NullUUID{UUID: uuid.Nil, Valid: false}, demoInertClientSecret); err != nil {
		return fmt.Errorf("demo ema identity provider client: %w", err)
	}
	linked, err := s.q.ServersTrustEMAIdentityProviderForInboundEMA(ctx, repo.ServersTrustEMAIdentityProviderForInboundEMAParams{
		EmaProvider:     s.det("ema-idp"),
		WorkforceIssuer: workforce,
		OrgID:           org,
	})
	if err != nil {
		return fmt.Errorf("trust demo ema identity provider for inbound ema: %w", err)
	}
	if linked != 1 {
		return fmt.Errorf("trust demo ema identity provider for inbound ema: updated %d workforce issuers", linked)
	}
	return s.seedServersEMAWiki(ctx)
}

// seedServersEMAWiki: Acme Wiki, an EMA service the workforce sign-in has a
// binding for, seeded disabled so it stays display-only in every org. The
// server has no sign-in of its own (see the query). Its service has not
// accepted a provider yet and carries a saved provider order. It is associated
// with its own authorization server's client.
func (s *seeder) seedServersEMAWiki(ctx context.Context) error {
	org := s.orgID()
	proj := s.projectID()
	issuer := s.det("issuer-workforce")

	if err := s.q.ServersInsertEMAWikiRemoteMCPServer(ctx, repo.ServersInsertEMAWikiRemoteMCPServerParams{
		ID:        s.det("remotemcp-ema-wiki"),
		ProjectID: proj,
	}); err != nil {
		return fmt.Errorf("insert demo acme wiki remote mcp server: %w", err)
	}
	if err := s.q.ServersInsertEMAWikiMCPServer(ctx, repo.ServersInsertEMAWikiMCPServerParams{
		ID:        s.det("mcpserver-ema-wiki"),
		ProjectID: proj,
		RemoteID:  s.det("remotemcp-ema-wiki"),
	}); err != nil {
		return fmt.Errorf("insert demo acme wiki mcp server: %w", err)
	}
	if err := s.q.ServersInsertEMAWikiVendorIssuer(ctx, repo.ServersInsertEMAWikiVendorIssuerParams{
		ID:        s.det("ema-vendor-wiki"),
		ProjectID: proj,
		OrgID:     org,
	}); err != nil {
		return fmt.Errorf("insert demo acme wiki vendor issuer: %w", err)
	}
	if err := s.q.ServersInsertEMAWikiVendorClient(ctx, repo.ServersInsertEMAWikiVendorClientParams{
		ID:        s.det("ema-client-wiki"),
		ProjectID: proj,
		OrgID:     org,
		IssuerID:  s.det("ema-vendor-wiki"),
	}); err != nil {
		return fmt.Errorf("insert demo acme wiki vendor client: %w", err)
	}
	if err := s.setClientSecret(ctx, s.det("ema-client-wiki"), uuid.NullUUID{UUID: proj, Valid: true}, demoInertClientSecret); err != nil {
		return fmt.Errorf("demo acme wiki vendor client: %w", err)
	}
	if err := s.q.ServersStampRemoteSessionIssuer(ctx, repo.ServersStampRemoteSessionIssuerParams{
		RemoteSessionIssuerID: s.det("ema-vendor-wiki"),
		McpServerID:           s.det("mcpserver-ema-wiki"),
		ProjectID:             proj,
	}); err != nil {
		return fmt.Errorf("stamp demo acme wiki outbound session issuer: %w", err)
	}
	if err := s.q.ServersInsertEMAWikiProtectedResource(ctx, repo.ServersInsertEMAWikiProtectedResourceParams{
		ID:        s.det("protected-resource-ema-wiki"),
		ProjectID: proj,
		OrgID:     org,
	}); err != nil {
		return fmt.Errorf("insert demo acme wiki protected resource: %w", err)
	}
	if err := s.q.ServersInsertEMAWikiBinding(ctx, repo.ServersInsertEMAWikiBindingParams{
		ID:                  s.det("ema-binding-wiki"),
		ProjectID:           proj,
		OrgID:               org,
		UserSessionIssuerID: issuer,
		IssuerID:            s.det("ema-vendor-wiki"),
		ClientID:            s.det("ema-client-wiki"),
	}); err != nil {
		return fmt.Errorf("insert demo acme wiki binding: %w", err)
	}
	if err := s.q.ServersInsertEMAProviderOrder(ctx, repo.ServersInsertEMAProviderOrderParams{
		ID:                    s.det("ema-order-wiki"),
		OrgID:                 org,
		RemoteSessionIssuerID: s.det("ema-idp"),
	}); err != nil {
		return fmt.Errorf("insert demo acme wiki provider order: %w", err)
	}
	return nil
}

// seedServersShadowOfficial: Support Tools proxies the URL of the Customer
// Support server in the Shadow MCP inventory, so that Shadow MCP server is
// linked to it automatically and its page shows the official version.
func (s *seeder) seedServersShadowOfficial(ctx context.Context) error {
	proj := s.projectID()
	if err := s.q.ServersInsertShadowOfficialRemoteMCPServer(ctx, repo.ServersInsertShadowOfficialRemoteMCPServerParams{
		ID:        s.det("remotemcp-shadow-official"),
		ProjectID: proj,
	}); err != nil {
		return fmt.Errorf("insert demo shadow official remote mcp server: %w", err)
	}
	if err := s.q.ServersInsertShadowOfficialUserSessionIssuer(ctx, repo.ServersInsertShadowOfficialUserSessionIssuerParams{
		ID:        s.det("issuer-shadow-official"),
		ProjectID: proj,
		OrgID:     s.orgID(),
	}); err != nil {
		return fmt.Errorf("insert demo shadow official inbound session issuer: %w", err)
	}
	if err := s.q.ServersInsertShadowOfficialMCPServer(ctx, repo.ServersInsertShadowOfficialMCPServerParams{
		ID:        s.det("mcpserver-shadow-official"),
		ProjectID: proj,
		RemoteID:  s.det("remotemcp-shadow-official"),
		IssuerID:  s.det("issuer-shadow-official"),
	}); err != nil {
		return fmt.Errorf("insert demo shadow official mcp server: %w", err)
	}
	if err := s.q.ServersInsertShadowOfficialEndpoint(ctx, repo.ServersInsertShadowOfficialEndpointParams{
		ID:          s.det("endpoint-shadow-official"),
		ProjectID:   proj,
		McpServerID: s.det("mcpserver-shadow-official"),
		Slug:        s.spec.OrgSlug + "-support-tools-official",
	}); err != nil {
		return fmt.Errorf("insert demo shadow official endpoint: %w", err)
	}
	return nil
}

// seedPluginServers fills the plugins once every server exists (the
// connection health phase adds the last of them): the Default plugin, whose
// copy says every server is added automatically, gets every publishable
// server, and the role plugins get the servers their roles can connect to
// that were created after the "mcp servers" phase wrote their first
// memberships.
func (s *seeder) seedPluginServers(ctx context.Context) error {
	n, err := s.q.ServersInsertDefaultPluginServers(ctx, repo.ServersInsertDefaultPluginServersParams{
		OrgID:           s.orgID(),
		ProjectID:       s.projectID(),
		SupportServerID: s.supportServer(),
	})
	if err != nil {
		return fmt.Errorf("insert demo default plugin servers: %w", err)
	}
	if n < 10 {
		return fmt.Errorf("demo seed: expected at least 10 default plugin servers, found %d", n)
	}
	if _, err := s.q.ServersFillRolePluginServers(ctx, repo.ServersFillRolePluginServersParams{
		OrgID:           s.orgID(),
		ProjectID:       s.projectID(),
		SupportServerID: s.supportServer(),
	}); err != nil {
		return fmt.Errorf("fill demo role plugin servers: %w", err)
	}
	return nil
}
