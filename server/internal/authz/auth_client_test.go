package authz

import (
	"context"
	"maps"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestMCPAuthScopesUseAuthClientResourceKind(t *testing.T) {
	t.Parallel()

	require.Equal(t, ResourceKindMCPAuthClient, ResourceKindForScope(ScopeMCPAuth))
	require.Equal(t, ResourceKindMCPAuthClient, ResourceKindForScope(ScopeMCPBlockedAuth))
	require.Equal(t, ResourceKindMCP, ResourceKindForScope(ScopeMCPConnect))

	exclusion, ok := ExclusionScopeFor(ScopeMCPAuth)
	require.True(t, ok)
	require.Equal(t, ScopeMCPBlockedAuth, exclusion)
	require.Equal(t, []Scope{ScopeMCPAuth}, ScopeImplicationClosure(ScopeMCPAuth))
	for _, scope := range []Scope{ScopeMCPConnect, ScopeMCPWrite, ScopeOrgAdmin} {
		require.NotContains(t, ScopeImplicationClosure(scope), ScopeMCPAuth, "%s must not imply mcp:auth", scope)
	}
}

func TestValidateSelectorForAuthClients(t *testing.T) {
	t.Parallel()

	valid := []Selector{
		authSelector("*", nil),
		authSelector(authClientA, nil),
		authSelector("*", map[string]string{SelectorKeyClientType: AuthClientTypeRemoteSession, SelectorKeyConnectionOwner: SelectorValueRepresentedUser}),
		authSelector("*", map[string]string{SelectorKeyProjectID: authProjectP, SelectorKeyClientType: "*"}),
		authSelector(authClientA, map[string]string{SelectorKeyConnectionOwner: "user_456"}),
	}
	for _, selector := range valid {
		require.NoError(t, ValidateSelector(ScopeMCPAuth, selector), "%v", selector)
		require.NoError(t, ValidateSelector(ScopeMCPBlockedAuth, selector), "%v", selector)
	}

	invalid := map[string]struct {
		scope    Scope
		selector Selector
	}{
		"mcp kind":                {ScopeMCPAuth, Selector{SelectorKeyResourceKind: ResourceKindMCP, SelectorKeyResourceID: "*"}},
		"unknown client type":     {ScopeMCPAuth, authSelector("*", map[string]string{SelectorKeyClientType: "hosted"})},
		"tool key":                {ScopeMCPAuth, authSelector("*", map[string]string{SelectorKeyTool: "search"})},
		"empty owner":             {ScopeMCPAuth, authSelector("*", map[string]string{SelectorKeyConnectionOwner: ""})},
		"empty project":           {ScopeMCPAuth, authSelector("*", map[string]string{SelectorKeyProjectID: ""})},
		"empty client id":         {ScopeMCPAuth, authSelector("", nil)},
		"empty blocked client id": {ScopeMCPBlockedAuth, authSelector("", nil)},
		"marker as resource":      {ScopeMCPAuth, authSelector(SelectorValueRepresentedUser, nil)},
		"marker as project":       {ScopeMCPAuth, authSelector("*", map[string]string{SelectorKeyProjectID: SelectorValueRepresentedUser})},
		"owner on server scope":   {ScopeMCPConnect, Selector{SelectorKeyResourceKind: ResourceKindMCP, SelectorKeyResourceID: "*", SelectorKeyConnectionOwner: SelectorValueRepresentedUser}},
		"marker on server scope":  {ScopeMCPConnect, Selector{SelectorKeyResourceKind: ResourceKindMCP, SelectorKeyResourceID: "*", SelectorKeyProjectID: SelectorValueRepresentedUser}},
		"client type on mcp kind": {ScopeMCPConnect, Selector{SelectorKeyResourceKind: ResourceKindMCP, SelectorKeyResourceID: "*", SelectorKeyClientType: AuthClientTypeEMA}},
		"owner on shared type":    {ScopeMCPAuth, authSelector("*", map[string]string{SelectorKeyClientType: AuthClientTypeServiceAccount, SelectorKeyConnectionOwner: "user_456"})},
	}
	for name, tc := range invalid {
		require.Error(t, ValidateSelector(tc.scope, tc.selector), name)
	}
}

func TestMCPAuthClientCheckRejectsMissingDimensions(t *testing.T) {
	t.Parallel()

	grants := []Grant{NewGrant(ScopeMCPAuth, WildcardResource)}
	invalid := map[string]Check{
		"missing client":              MCPAuthClientCheck("", MCPAuthClientDimensions{ClientType: AuthClientTypeServiceAccount, ProjectID: authProjectP, ConnectionOwner: "", UpstreamClient: ""}),
		"wildcard client":             MCPAuthClientCheck("*", MCPAuthClientDimensions{ClientType: AuthClientTypeServiceAccount, ProjectID: authProjectP, ConnectionOwner: "", UpstreamClient: ""}),
		"missing type":                MCPAuthClientCheck(authClientA, MCPAuthClientDimensions{ClientType: "", ProjectID: authProjectP, ConnectionOwner: "", UpstreamClient: ""}),
		"unknown type":                MCPAuthClientCheck(authClientA, MCPAuthClientDimensions{ClientType: "hosted", ProjectID: authProjectP, ConnectionOwner: "", UpstreamClient: ""}),
		"wildcard type":               MCPAuthClientCheck(authClientA, MCPAuthClientDimensions{ClientType: "*", ProjectID: authProjectP, ConnectionOwner: "", UpstreamClient: ""}),
		"missing project":             sharedClientCheck(""),
		"wildcard project":            sharedClientCheck("*"),
		"personal without owner":      personalClientCheck(""),
		"personal wildcard owner":     personalClientCheck("*"),
		"personal marker owner":       personalClientCheck(SelectorValueRepresentedUser),
		"personal without upstream":   MCPAuthClientCheck(authClientA, MCPAuthClientDimensions{ClientType: AuthClientTypeRemoteSession, ProjectID: authProjectP, ConnectionOwner: sessionUserID, UpstreamClient: ""}),
		"personal wildcard upstream":  MCPAuthClientCheck(authClientA, MCPAuthClientDimensions{ClientType: AuthClientTypeRemoteSession, ProjectID: authProjectP, ConnectionOwner: sessionUserID, UpstreamClient: "*"}),
		"shared client with upstream": MCPAuthClientCheck(authClientA, MCPAuthClientDimensions{ClientType: AuthClientTypeServiceAccount, ProjectID: authProjectP, ConnectionOwner: "", UpstreamClient: authUpstreamU}),
		"shared client with owner":    MCPAuthClientCheck(authClientA, MCPAuthClientDimensions{ClientType: AuthClientTypeEMA, ProjectID: authProjectP, ConnectionOwner: sessionUserID, UpstreamClient: ""}),
		"extra dimension":             {Scope: ScopeMCPAuth, ResourceKind: "", ResourceID: authClientA, Dimensions: map[string]string{SelectorKeyClientType: AuthClientTypeServiceAccount, SelectorKeyProjectID: authProjectP, SelectorKeyTool: "x"}, exact: true, representedUser: "", probe: false, group: nil, operation: operationDefault},
		"wrong resource kind":         {Scope: ScopeMCPAuth, ResourceKind: ResourceKindMCP, ResourceID: authClientA, Dimensions: map[string]string{SelectorKeyClientType: AuthClientTypeServiceAccount, SelectorKeyProjectID: authProjectP}, exact: true, representedUser: "", probe: false, group: nil, operation: operationDefault},
		"dimensionless auth scope":    {Scope: ScopeMCPAuth, ResourceKind: "", ResourceID: authClientA, Dimensions: nil, exact: false, representedUser: "", probe: false, group: nil, operation: operationDefault},
		"dimensionless block scope":   {Scope: ScopeMCPBlockedAuth, ResourceKind: "", ResourceID: authClientA, Dimensions: nil, exact: false, representedUser: "", probe: false, group: nil, operation: operationDefault},
	}
	for name, check := range invalid {
		_, err := GrantsAuthorize(grants, check)
		require.ErrorIs(t, err, ErrInvalidCheck, name)
	}
}

func TestMCPAuthMatchesStrictly(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		grant   Selector
		check   Check
		allowed bool
	}{
		"wildcard grant":                {authSelector("*", nil), sharedClientCheck(authProjectP), true},
		"client grant":                  {authSelector(authClientA, nil), sharedClientCheck(authProjectP), true},
		"other client":                  {authSelector("client_b", nil), sharedClientCheck(authProjectP), false},
		"type grant matches type":       {authSelector("*", map[string]string{SelectorKeyClientType: AuthClientTypeServiceAccount}), sharedClientCheck(authProjectP), true},
		"type grant other type":         {authSelector("*", map[string]string{SelectorKeyClientType: AuthClientTypeEMA}), sharedClientCheck(authProjectP), false},
		"project grant same project":    {authSelector("*", map[string]string{SelectorKeyProjectID: authProjectP}), sharedClientCheck(authProjectP), true},
		"project grant other project":   {authSelector("*", map[string]string{SelectorKeyProjectID: authProjectQ}), sharedClientCheck(authProjectP), false},
		"owner grant on shared client":  {authSelector("*", map[string]string{SelectorKeyConnectionOwner: "*"}), sharedClientCheck(authProjectP), false},
		"marker grant on shared client": {authSelector("*", map[string]string{SelectorKeyConnectionOwner: SelectorValueRepresentedUser}), sharedClientCheck(authProjectP), false},
	}
	for name, tc := range cases {
		allowed, err := GrantsAuthorize([]Grant{NewGrantWithSelector(ScopeMCPAuth, tc.grant)}, tc.check)
		require.NoError(t, err, name)
		require.Equal(t, tc.allowed, allowed, name)
	}
}

func TestMCPAuthPersonalConnectionsBindRepresentedUser(t *testing.T) {
	t.Parallel()

	markerGrant := NewGrantWithSelector(ScopeMCPAuth, authSelector("*", map[string]string{SelectorKeyClientType: AuthClientTypeRemoteSession, SelectorKeyConnectionOwner: SelectorValueRepresentedUser}))
	wildcardGrant := NewGrant(ScopeMCPAuth, WildcardResource)
	foreignOwnerGrant := NewGrantWithSelector(ScopeMCPAuth, authSelector("*", map[string]string{SelectorKeyConnectionOwner: "user_456"}))

	cases := map[string]struct {
		grant    Grant
		check    Check
		allowed  bool
		notOwned bool
	}{
		"marker binds represented owner": {markerGrant, personalClientCheck(sessionUserID).withRepresentedUser(sessionUserID), true, false},
		"no represented user":            {markerGrant, personalClientCheck(sessionUserID), false, true},
		"foreign owner via marker":       {markerGrant, personalClientCheck("user_456").withRepresentedUser(sessionUserID), false, true},
		"foreign owner via wildcard":     {wildcardGrant, personalClientCheck("user_456").withRepresentedUser(sessionUserID), false, true},
		"foreign owner via named grant":  {foreignOwnerGrant, personalClientCheck("user_456").withRepresentedUser(sessionUserID), false, true},
		"named grant for another owner":  {foreignOwnerGrant, personalClientCheck(sessionUserID).withRepresentedUser(sessionUserID), false, false},
		"wildcard grant own connection":  {wildcardGrant, personalClientCheck(sessionUserID).withRepresentedUser(sessionUserID), true, false},
	}
	for name, tc := range cases {
		allowed, err := GrantsAuthorize([]Grant{tc.grant}, tc.check)
		require.NoError(t, err, name)
		require.Equal(t, tc.allowed, allowed, name)

		explanation, err := ExplainGrantCheck([]Grant{tc.grant}, tc.check)
		require.NoError(t, err, name)
		require.Equal(t, tc.allowed, explanation.Allowed, name)
		require.Equal(t, tc.notOwned, explanation.ConnectionNotOwned, name)
	}
}

func TestMCPBlockedAuthAppliesToSharedClientEverywhere(t *testing.T) {
	t.Parallel()

	allow := authClientGrant("role:member", ScopeMCPAuth, authSelector("*", nil))
	block := authClientGrant("role:member", ScopeMCPBlockedAuth, authSelector(authClientA, nil))
	for _, project := range []string{authProjectP, authProjectQ} {
		allowed, err := GrantsAuthorize([]Grant{allow, block}, sharedClientCheck(project))
		require.NoError(t, err)
		require.False(t, allowed, "a block on the client applies from every server's project")
	}

	typeBlock := authClientGrant("user:all", ScopeMCPBlockedAuth, authSelector("*", map[string]string{SelectorKeyClientType: AuthClientTypeRemoteSession}))
	allowed, err := GrantsAuthorize([]Grant{allow, typeBlock}, personalClientCheck(sessionUserID).withRepresentedUser(sessionUserID))
	require.NoError(t, err)
	require.False(t, allowed, "a client-type block withdraws personal use")

	ownerBlock := authClientGrant("agent:agent_1", ScopeMCPBlockedAuth, authSelector(authClientA, map[string]string{SelectorKeyConnectionOwner: "user_456"}))
	allowed, err = GrantsAuthorize([]Grant{allow, ownerBlock}, personalClientCheck(sessionUserID).withRepresentedUser(sessionUserID))
	require.NoError(t, err)
	require.True(t, allowed, "a restriction on another owner's connection does not reach this one")

	markerBlock := authClientGrant("role:member", ScopeMCPBlockedAuth, authSelector(authClientA, map[string]string{SelectorKeyConnectionOwner: SelectorValueRepresentedUser}))
	allowed, err = GrantsAuthorize([]Grant{allow, markerBlock}, personalClientCheck(sessionUserID).withRepresentedUser(sessionUserID))
	require.NoError(t, err)
	require.False(t, allowed, "a symbolic block binds to the represented user")
}

func TestMCPAuthKeepsDirectGrantPrecedence(t *testing.T) {
	t.Parallel()

	roleBlock := authClientGrant("role:member", ScopeMCPBlockedAuth, authSelector(authClientA, nil))
	directAllow := authClientGrant("user:"+sessionUserID, ScopeMCPAuth, authSelector(authClientA, nil))
	allowed, err := GrantsAuthorize([]Grant{roleBlock, directAllow}, sharedClientCheck(authProjectP))
	require.NoError(t, err)
	require.True(t, allowed, "a direct allow naming the client outranks an inherited block")

	agentAllow := authClientGrant("agent:agent_1", ScopeMCPAuth, authSelector(authClientA, nil))
	allowed, err = GrantsAuthorize([]Grant{roleBlock, agentAllow}, sharedClientCheck(authProjectP))
	require.NoError(t, err)
	require.False(t, allowed, "agent grants never outrank a block")

	ownBlock := authClientGrant("user:"+sessionUserID, ScopeMCPBlockedAuth, authSelector(authClientA, nil))
	allowed, err = GrantsAuthorize([]Grant{ownBlock, directAllow}, sharedClientCheck(authProjectP))
	require.NoError(t, err)
	require.False(t, allowed, "the user's own block still wins")
}

func TestServerScopesKeepLenientMatching(t *testing.T) {
	t.Parallel()

	grant := NewGrantWithSelector(ScopeMCPConnect, Selector{SelectorKeyResourceKind: ResourceKindMCP, SelectorKeyResourceID: "toolset_1", SelectorKeyDisposition: DispositionReadOnly})
	allowed, err := GrantsAuthorize([]Grant{grant}, MCPServer(MCPServerIDFrom("toolset_1"), ProjectIDFrom(authProjectP)).Connect())
	require.NoError(t, err)
	require.True(t, allowed)
}

func TestEngineBindsRepresentedUserFromSession(t *testing.T) {
	t.Parallel()

	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	markerGrant := NewGrantWithSelector(ScopeMCPAuth, authSelector("*", map[string]string{SelectorKeyConnectionOwner: SelectorValueRepresentedUser}))
	ctx := GrantsToContext(enterpriseSessionCtx(t), []Grant{markerGrant})

	require.NoError(t, engine.Require(ctx, personalClientCheck(sessionUserID)))
	requireForbidden(t, engine.Require(ctx, personalClientCheck("user_456")))
	requireForbidden(t, engine.Require(ctx, personalClientCheck("user_456").withRepresentedUser("user_456"))) // a caller-set binding is replaced
}

func TestEngineRequiresRepresentedUserPolicyForAgents(t *testing.T) {
	t.Parallel()

	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	markerGrant := NewGrantWithSelector(ScopeMCPAuth, authSelector("*", map[string]string{SelectorKeyConnectionOwner: SelectorValueRepresentedUser}))
	connect := NewGrant(ScopeMCPConnect, WildcardResource)
	agentPolicy := []Grant{markerGrant, connect}
	// The owner A's live policy holds the marker too; it must bind to U, not A.
	ownerPolicy := []Grant{markerGrant, connect}

	ctxFor := func(authorizer RepresentedUserPolicy) context.Context {
		return admittedPoliciesToContext(principalPolicyTestContext(t, nil, nil, nil), authorizer, false, callerPolicy(agentPolicy), callerPolicy(agentPolicy), callerPolicy(ownerPolicy))
	}

	permitted := ctxFor(RepresentedUserPolicy{UserID: "user_u", Policy: []Grant{markerGrant}})
	require.NoError(t, engine.Require(permitted, personalClientCheck("user_u")))
	requireForbidden(t, engine.Require(permitted, personalClientCheck("user_a"))) // never the agent owner's connection

	unpermitted := ctxFor(RepresentedUserPolicy{UserID: "user_u", Policy: []Grant{connect}})
	requireForbidden(t, engine.Require(unpermitted, personalClientCheck("user_u"))) // U must hold mcp:auth too
	require.NoError(t, engine.Require(unpermitted, MCPServer(MCPServerIDFrom("toolset_1"), ProjectIDFrom(authProjectP)).Connect()), "other scopes ignore U's policy")

	ineligible := ctxFor(RepresentedUserPolicy{UserID: "user_u", Policy: []Grant{}})
	requireForbidden(t, engine.Require(ineligible, sharedClientCheck(authProjectP)))

	workload := admittedPoliciesToContext(principalPolicyTestContext(t, nil, nil, nil), RepresentedUserPolicy{UserID: "", Policy: nil}, false, callerPolicy(agentPolicy), callerPolicy(agentPolicy), callerPolicy(ownerPolicy))
	requireForbidden(t, engine.Require(workload, personalClientCheck("user_u"))) // no represented user resolves no connection
}

func TestSystemRolesGrantMCPAuthWithMCPConnect(t *testing.T) {
	t.Parallel()

	for _, role := range []string{SystemRoleAdmin, SystemRoleMember} {
		scopes := make([]string, 0, len(SystemRoleGrants[role]))
		for _, grant := range SystemRoleGrants[role] {
			scopes = append(scopes, grant.Scope)
		}
		require.Contains(t, scopes, string(ScopeMCPConnect), role)
		require.Contains(t, scopes, string(ScopeMCPAuth), role)
	}
}

func TestSupportGrantsExcludeMCPAuth(t *testing.T) {
	t.Parallel()

	for _, grant := range allScopeGrants() {
		require.NotEqual(t, ScopeMCPAuth, grant.Scope, "administering an organization implies no use of its auth clients")
	}
}

func TestGrantsSatisfyEnforcesOwnership(t *testing.T) {
	t.Parallel()

	grants := []Grant{NewGrant(ScopeMCPAuth, WildcardResource)}
	require.False(t, GrantsSatisfy(grants, personalClientCheck("user_456").withRepresentedUser(sessionUserID)))
	require.False(t, GrantsSatisfy(grants, personalClientCheck(sessionUserID)))
	require.True(t, GrantsSatisfy(grants, personalClientCheck(sessionUserID).withRepresentedUser(sessionUserID)))
}

func TestAssistantTokensRepresentNoUser(t *testing.T) {
	t.Parallel()

	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	markerGrant := NewGrantWithSelector(ScopeMCPAuth, authSelector("*", map[string]string{SelectorKeyConnectionOwner: SelectorValueRepresentedUser}))
	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{ActiveOrganizationID: "org_123", UserID: sessionUserID, AccountType: "enterprise"})
	ctx = contextvalues.SetAssistantPrincipal(ctx, contextvalues.AssistantPrincipal{AssistantID: uuid.New(), ThreadID: uuid.New()})
	ctx = GrantsToContext(ctx, []Grant{markerGrant})

	enforce, err := engine.ShouldEnforce(ctx)
	require.NoError(t, err)
	require.True(t, enforce)
	requireForbidden(t, engine.Require(ctx, personalClientCheck(sessionUserID))) // the assistant's owner is attribution
}

func TestUnenforcedPathsDenyAuthClientChecks(t *testing.T) {
	t.Parallel()

	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{ActiveOrganizationID: "org_123", UserID: sessionUserID, AccountType: "enterprise"})
	enforce, err := engine.ShouldEnforce(ctx)
	require.NoError(t, err)
	require.False(t, enforce, "a sessionless context skips RBAC")

	own := personalClientCheck(sessionUserID)
	shared := sharedClientCheck(authProjectP)
	other := MCPServer(MCPServerIDFrom("toolset_1"), ProjectIDFrom(authProjectP)).Connect()

	requireForbidden(t, engine.Require(ctx, own))
	requireForbidden(t, engine.Require(ctx, other, shared))
	require.NoError(t, engine.Require(ctx, other), "unrelated scopes keep today's behavior")
	requireForbidden(t, engine.Require(ctx, Either(own, shared)))
	require.NoError(t, engine.Require(ctx, Either(own, other)))
	requireForbidden(t, engine.Require(ctx, Either(shared)))

	allowed, err := allAllowed(ctx, engine, shared)
	require.NoError(t, err)
	require.False(t, allowed)

	ids, err := allowedIDs(ctx, engine, []Check{shared, other})
	require.NoError(t, err)
	require.Equal(t, []string{"toolset_1"}, ids)

	matched, err := allowedEach(ctx, engine, []Check{shared, other})
	require.NoError(t, err)
	require.Equal(t, []bool{false, true}, matched)
}

func TestRootAndOverridesGrantNoAuthClientUse(t *testing.T) {
	t.Parallel()

	allowed, err := GrantsAuthorize([]Grant{NewGrant(ScopeRoot, WildcardResource)}, sharedClientCheck(authProjectP))
	require.NoError(t, err)
	require.False(t, allowed, "root administers but uses no auth client")

	rootScoped := sharedClientCheck(authProjectP)
	rootScoped.Scope = ScopeRoot
	rootScoped.ResourceKind = ResourceKindMCPAuthClient
	allowed, err = GrantsAuthorize([]Grant{NewGrant(ScopeRoot, WildcardResource)}, rootScoped)
	require.ErrorIs(t, err, ErrInvalidCheck)
	require.False(t, allowed, "a root-scoped auth-client check is rejected")

	grants := GrantsFromOverrides([]RoleGrant{{Scope: string(ScopeMCPAuth), Selectors: nil}, {Scope: string(ScopeMCPConnect), Selectors: nil}})
	require.Len(t, grants, 1)
	require.Equal(t, ScopeMCPConnect, grants[0].Scope)
}

func TestEmbeddedChatSessionsRepresentNoUser(t *testing.T) {
	t.Parallel()

	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	markerGrant := NewGrantWithSelector(ScopeMCPAuth, authSelector("*", map[string]string{SelectorKeyConnectionOwner: SelectorValueRepresentedUser}))
	sessionID := "session_123"
	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{ActiveOrganizationID: "org_123", UserID: sessionUserID, ExternalUserID: "ext-user", SessionID: &sessionID, AccountType: "enterprise"})
	ctx = GrantsToContext(ctx, []Grant{markerGrant})
	requireForbidden(t, engine.Require(ctx, personalClientCheck(sessionUserID))) // the session's minter is attribution
}

func TestContainmentBindsRepresentedUserOnEitherSide(t *testing.T) {
	t.Parallel()

	symbolic := authSelector("*", map[string]string{SelectorKeyClientType: AuthClientTypeRemoteSession, SelectorKeyConnectionOwner: SelectorValueRepresentedUser})
	concrete := authSelector("*", map[string]string{SelectorKeyClientType: AuthClientTypeRemoteSession, SelectorKeyConnectionOwner: "user_u"})
	symbolicGrant := []Grant{NewGrantWithSelector(ScopeMCPAuth, symbolic)}
	concreteGrant := []Grant{NewGrantWithSelector(ScopeMCPAuth, concrete)}

	require.True(t, GrantsContainSelectorFor("user_u", symbolicGrant, ScopeMCPAuth, concrete))
	require.True(t, GrantsContainSelectorFor("user_u", concreteGrant, ScopeMCPAuth, symbolic))
	require.False(t, GrantsContainSelectorFor("user_x", concreteGrant, ScopeMCPAuth, symbolic))
	require.False(t, GrantsContainSelector(concreteGrant, ScopeMCPAuth, symbolic))
	require.False(t, GrantsContainSelector(symbolicGrant, ScopeMCPAuth, concrete))
}

func TestMCPBlockedAuthOnOneConnectionCoversEveryClientSharingItsUpstream(t *testing.T) {
	t.Parallel()

	allow := authClientGrant("agent:a", ScopeMCPAuth, authSelector(WildcardResource, map[string]string{
		SelectorKeyClientType: AuthClientTypeRemoteSession, SelectorKeyConnectionOwner: SelectorValueRepresentedUser,
	}))
	block := authClientGrant("agent:a", ScopeMCPBlockedAuth, authSelector(WildcardResource, map[string]string{
		SelectorKeyClientType: AuthClientTypeRemoteSession, SelectorKeyUpstreamClient: authUpstreamU, SelectorKeyConnectionOwner: sessionUserID,
	}))
	grants := []Grant{allow, block}
	check := func(clientID, upstream, owner string) Check {
		return MCPAuthClientCheck(clientID, MCPAuthClientDimensions{ClientType: AuthClientTypeRemoteSession, ProjectID: authProjectP, ConnectionOwner: owner, UpstreamClient: upstream}).withRepresentedUser(owner)
	}

	for name, tc := range map[string]struct {
		check   Check
		allowed bool
	}{
		"blocked client":                      {check("client_a", authUpstreamU, sessionUserID), false},
		"another client on the same upstream": {check("client_b", authUpstreamU, sessionUserID), false},
		"another outbound client":             {check("client_a", "upstream_v", sessionUserID), true},
		"another owner's connection":          {check("client_a", authUpstreamU, "user_other"), true},
	} {
		allowed, err := GrantsAuthorize(grants, tc.check)
		require.NoError(t, err, name)
		require.Equal(t, tc.allowed, allowed, name)
	}
}

func TestUpstreamClientSelectorNeedsPersonalClientType(t *testing.T) {
	t.Parallel()

	require.NoError(t, ValidateSelector(ScopeMCPBlockedAuth, authSelector(WildcardResource, map[string]string{SelectorKeyClientType: AuthClientTypeRemoteSession, SelectorKeyUpstreamClient: authUpstreamU})))
	require.NoError(t, ValidateSelector(ScopeMCPAuth, authSelector(WildcardResource, map[string]string{SelectorKeyUpstreamClient: authUpstreamU})))
	require.Error(t, ValidateSelector(ScopeMCPAuth, authSelector(WildcardResource, map[string]string{SelectorKeyClientType: AuthClientTypeServiceAccount, SelectorKeyUpstreamClient: authUpstreamU})))
	require.Error(t, ValidateSelector(ScopeMCPAuth, authSelector(WildcardResource, map[string]string{SelectorKeyUpstreamClient: SelectorValueRepresentedUser})))
	require.Error(t, ValidateSelector(ScopeMCPConnect, Selector{SelectorKeyResourceKind: ResourceKindMCP, SelectorKeyResourceID: WildcardResource, SelectorKeyUpstreamClient: authUpstreamU}))
}

func TestSeedPersonalAuthClientDefaultIsIdempotent(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t)
	organizationID := "org_personal_default"
	seedOrganization(t, ctx, conn, organizationID)
	require.NoError(t, SeedSystemRoleGrants(ctx, conn, organizationID))
	none, err := LoadGrants(ctx, conn, organizationID, []urn.Principal{AllUsersPrincipal()})
	require.NoError(t, err)
	require.Empty(t, none, "reconciling roles never adds it; only organization creation does")
	require.NoError(t, SeedPersonalAuthClientDefaultTx(ctx, conn, organizationID))

	grants, err := LoadGrants(ctx, conn, organizationID, []urn.Principal{AllUsersPrincipal()})
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, ScopeMCPAuth, grants[0].Scope)
	require.Equal(t, PersonalAuthClientSelector(), grants[0].Selector)

	user := GrantsToContext(enterpriseSessionCtxWithOrg(t, organizationID), grants)
	own := MCPAuthClientCheck("client_1", MCPAuthClientDimensions{ClientType: AuthClientTypeRemoteSession, ProjectID: "p", ConnectionOwner: sessionUserID, UpstreamClient: "upstream_1"})
	foreign := MCPAuthClientCheck("client_1", MCPAuthClientDimensions{ClientType: AuthClientTypeRemoteSession, ProjectID: "p", ConnectionOwner: "someone_else", UpstreamClient: "upstream_1"})
	shared := MCPAuthClientCheck("client_1", MCPAuthClientDimensions{ClientType: AuthClientTypeServiceAccount, ProjectID: "p", ConnectionOwner: "", UpstreamClient: ""})
	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	requireMandatory(t, engine, user, MandatoryDecision{Allowed: true, Source: MandatoryPolicySourceRequest, Reason: MandatoryDenyReasonNone}, own)
	requireMandatory(t, engine, user, MandatoryDecision{Allowed: false, Source: MandatoryPolicySourceRequest, Reason: MandatoryDenyReasonNotGranted}, foreign)
	requireMandatory(t, engine, user, MandatoryDecision{Allowed: false, Source: MandatoryPolicySourceRequest, Reason: MandatoryDenyReasonNotGranted}, shared)

	require.NoError(t, SeedPersonalAuthClientDefaultTx(ctx, conn, organizationID))
	grants, err = LoadGrants(ctx, conn, organizationID, []urn.Principal{AllUsersPrincipal()})
	require.NoError(t, err)
	require.Len(t, grants, 1, "seeding twice keeps one grant")
}

func TestSeededPersonalDefaultIsRecordedAsProvisioned(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t)
	organizationID := "org_personal_default_ledger"
	seedOrganization(t, ctx, conn, organizationID)
	require.NoError(t, SeedPersonalAuthClientDefaultTx(ctx, conn, organizationID))

	grants, err := LoadGrants(ctx, conn, organizationID, []urn.Principal{AllUsersPrincipal()})
	require.NoError(t, err)
	require.Len(t, grants, 1)
	// An admin removing it, then a reseed, does not bring it back: the ledger
	// row survives the removal.
	require.NoError(t, PatchPrincipalGrants(ctx, conn, organizationID, AllUsersPrincipal(), nil, []*RoleGrant{{Scope: string(ScopeMCPAuth), Selectors: []Selector{PersonalAuthClientSelector()}}}))
	require.NoError(t, SeedPersonalAuthClientDefaultTx(ctx, conn, organizationID))
	grants, err = LoadGrants(ctx, conn, organizationID, []urn.Principal{AllUsersPrincipal()})
	require.NoError(t, err)
	require.Len(t, grants, 1, "seeding again is creation-time only; the backfill is what must not restore it")
}

const (
	authClientA   = "client_a"
	authProjectP  = "proj_p"
	authProjectQ  = "proj_q"
	authUpstreamU = "upstream_u"
	sessionUserID = "user_123"
)

func (c Check) withRepresentedUser(userID string) Check {
	c.representedUser = userID
	return c
}

func authClientGrant(principal string, scope Scope, selector Selector) Grant {
	grant := NewGrantWithSelector(scope, selector)
	grant.PrincipalUrn = principal
	return grant
}

func authSelector(resourceID string, extra map[string]string) Selector {
	selector := Selector{SelectorKeyResourceKind: ResourceKindMCPAuthClient, SelectorKeyResourceID: resourceID}
	maps.Copy(selector, extra)
	return selector
}

func sharedClientCheck(projectID string) Check {
	return MCPAuthClientCheck(authClientA, MCPAuthClientDimensions{ClientType: AuthClientTypeServiceAccount, ProjectID: projectID, ConnectionOwner: "", UpstreamClient: ""})
}

func personalClientCheck(owner string) Check {
	return MCPAuthClientCheck(authClientA, MCPAuthClientDimensions{ClientType: AuthClientTypeRemoteSession, ProjectID: authProjectP, ConnectionOwner: owner, UpstreamClient: authUpstreamU})
}
