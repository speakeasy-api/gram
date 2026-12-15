package approval

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contentmac"
	"github.com/speakeasy-api/gram/server/internal/contentmac/contentmactest"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/risk/approval/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestHoldCallReturnsSameTokenWhileOpen(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	outcome, err := f.service.HoldCall(t.Context(), f.call(`{"title":"bug","labels":["a"]}`))
	require.NoError(t, err)
	require.False(t, outcome.Allowed)
	require.Contains(t, outcome.UserMessage, outcome.Token)
	require.Contains(t, outcome.UserMessage, "https://speakeasy.test/approvals-mcp")

	// Same arguments in another key order and spacing: same request.
	require.Equal(t, outcome.Token, f.hold(t, f.call(`{ "labels": ["a"], "title": "bug" }`)))
	// Different arguments: a separate request.
	require.NotEqual(t, outcome.Token, f.hold(t, f.call(`{"title":"other"}`)))

	require.Equal(t, StatusPending, f.request(t, outcome.Token))
	again, err := f.service.HoldCall(t.Context(), f.call(`{"title":"bug","labels":["a"]}`))
	require.NoError(t, err)
	require.Equal(t, outcome.Token, again.Token)
	require.Contains(t, again.UserMessage, "approval was already requested")
}

func TestApprovedCallIsReleasedExactlyOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	call := f.call(`{"title":"bug"}`)
	token := f.hold(t, call)

	status, err := f.service.WatchStatus(t.Context(), token)
	require.NoError(t, err)
	require.Equal(t, StatusBlocked, status)

	requests, err := audittest.AuditLogCountByAction(t.Context(), f.db, audit.ActionRiskPolicyApprovalRequest)
	require.NoError(t, err)
	require.Equal(t, StatusPending, f.request(t, token))
	// Repeating request_approval leaves the request as it is.
	require.Equal(t, StatusPending, f.request(t, token))
	requestsAfter, err := audittest.AuditLogCountByAction(t.Context(), f.db, audit.ActionRiskPolicyApprovalRequest)
	require.NoError(t, err)
	require.Equal(t, requests+1, requestsAfter, "only the first request_approval is audited")
	approvals, err := audittest.AuditLogCountByAction(t.Context(), f.db, audit.ActionRiskPolicyApprovalApprove)
	require.NoError(t, err)

	decided, err := f.service.Decide(t.Context(), DecideInput{OrganizationID: f.organizationID, ProjectID: f.projectID, ApprovalID: f.approvalID(t, token), Approve: true, DeciderUserID: f.approverID, Via: DecidedViaDashboard, Note: ""})
	require.NoError(t, err)
	require.Equal(t, string(StatusApproved), decided.Status)
	approvalsAfter, err := audittest.AuditLogCountByAction(t.Context(), f.db, audit.ActionRiskPolicyApprovalApprove)
	require.NoError(t, err)
	require.Equal(t, approvals+1, approvalsAfter)
	status, err = f.service.WatchStatus(t.Context(), token)
	require.NoError(t, err)
	require.Equal(t, StatusApproved, status)

	// A different call stays held.
	require.NotEqual(t, token, f.hold(t, f.call(`{"title":"other"}`)))

	released, err := f.service.HoldCall(t.Context(), call)
	require.NoError(t, err)
	require.True(t, released.Allowed)
	status, err = f.service.WatchStatus(t.Context(), token)
	require.NoError(t, err)
	require.Equal(t, StatusApproved, status, "the watcher keeps reporting approved after the retry")

	// The approval is used up: the next identical call starts a new request.
	next := f.hold(t, call)
	require.NotEqual(t, token, next)
}

func TestDeniedCallStartsNewRequestOnRetry(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	call := f.call(`{"title":"bug"}`)
	token := f.hold(t, call)
	f.request(t, token)

	_, err := f.service.Decide(t.Context(), DecideInput{OrganizationID: f.organizationID, ProjectID: f.projectID, ApprovalID: f.approvalID(t, token), Approve: false, DeciderUserID: f.approverID, Via: DecidedViaDashboard, Note: "Use the staging project."})
	require.NoError(t, err)

	status, err := f.service.WatchStatus(t.Context(), token)
	require.NoError(t, err)
	require.Equal(t, StatusDenied, status)
	row, status, err := f.service.Request(t.Context(), RequestInput{Token: token, RequesterURN: f.agentURN, OrganizationID: f.organizationID, Reason: "again", Scope: "", ExpiresIn: 0})
	require.NoError(t, err)
	require.Equal(t, StatusDenied, status)
	require.Equal(t, "Use the staging project.", row.DecisionNote.String)

	require.NotEqual(t, token, f.hold(t, call))
}

func TestDecideChecksTheDecider(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.hold(t, f.call(`{}`))
	id := f.approvalID(t, token)

	_, err := f.service.Decide(t.Context(), DecideInput{OrganizationID: f.organizationID, ProjectID: f.projectID, ApprovalID: id, Approve: true, DeciderUserID: f.approverID, Via: DecidedViaDashboard, Note: ""})
	require.ErrorIs(t, err, ErrNotPending, "a request must be filed before anyone decides it")

	f.request(t, token)
	_, err = f.service.Decide(t.Context(), DecideInput{OrganizationID: f.organizationID, ProjectID: f.projectID, ApprovalID: id, Approve: true, DeciderUserID: f.addMember(t), Via: DecidedViaDashboard, Note: ""})
	require.ErrorIs(t, err, ErrNotApprover)

	_, err = f.service.Decide(t.Context(), DecideInput{OrganizationID: f.organizationID, ProjectID: f.projectID, ApprovalID: id, Approve: true, DeciderUserID: f.approverID, Via: DecidedViaDashboard, Note: ""})
	require.NoError(t, err)
	_, err = f.service.Decide(t.Context(), DecideInput{OrganizationID: f.organizationID, ProjectID: f.projectID, ApprovalID: id, Approve: false, DeciderUserID: f.approverID, Via: DecidedViaDashboard, Note: ""})
	require.ErrorIs(t, err, ErrNotPending, "a decision is final")
}

func TestRequesterCannotApproveOwnCall(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	call := f.call(`{}`)
	call.RequesterURN = "user:" + f.approverID
	call.RequesterUserID = f.approverID
	token := f.hold(t, call)
	_, _, err := f.service.Request(t.Context(), RequestInput{Token: token, RequesterURN: call.RequesterURN, OrganizationID: f.organizationID, Reason: "needed", Scope: "", ExpiresIn: 0})
	require.NoError(t, err)

	_, err = f.service.Decide(t.Context(), DecideInput{OrganizationID: f.organizationID, ProjectID: f.projectID, ApprovalID: f.approvalID(t, token), Approve: true, DeciderUserID: f.approverID, Via: DecidedViaDashboard, Note: ""})
	require.ErrorIs(t, err, ErrSelfApproval)
}

func TestRequestValidatesInput(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.hold(t, f.call(`{}`))

	cases := map[string]struct {
		input RequestInput
		err   error
	}{
		"unknown token":   {input: RequestInput{Token: "apr_" + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", RequesterURN: f.agentURN, OrganizationID: f.organizationID, Reason: "r", Scope: "", ExpiresIn: 0}, err: ErrNotFound},
		"malformed token": {input: RequestInput{Token: "not-a-token", RequesterURN: f.agentURN, OrganizationID: f.organizationID, Reason: "r", Scope: "", ExpiresIn: 0}, err: ErrNotFound},
		"other requester": {input: RequestInput{Token: token, RequesterURN: "agent:someone-else", OrganizationID: f.organizationID, Reason: "r", Scope: "", ExpiresIn: 0}, err: ErrNotFound},
		"other org":       {input: RequestInput{Token: token, RequesterURN: f.agentURN, OrganizationID: "org_other", Reason: "r", Scope: "", ExpiresIn: 0}, err: ErrNotFound},
		"no reason":       {input: RequestInput{Token: token, RequesterURN: f.agentURN, OrganizationID: f.organizationID, Reason: "  ", Scope: "", ExpiresIn: 0}, err: ErrInvalidRequest},
		"wider scope":     {input: RequestInput{Token: token, RequesterURN: f.agentURN, OrganizationID: f.organizationID, Reason: "r", Scope: "always", ExpiresIn: 0}, err: ErrInvalidRequest},
		"short expiry":    {input: RequestInput{Token: token, RequesterURN: f.agentURN, OrganizationID: f.organizationID, Reason: "r", Scope: "", ExpiresIn: time.Second}, err: ErrInvalidRequest},
		"long expiry":     {input: RequestInput{Token: token, RequesterURN: f.agentURN, OrganizationID: f.organizationID, Reason: "r", Scope: "", ExpiresIn: 48 * time.Hour}, err: ErrInvalidRequest},
	}
	// The group returns only after its parallel cases finish, so the status
	// check below sees every rejected request.
	t.Run("cases", func(t *testing.T) {
		t.Parallel()
		for name, tc := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, _, err := f.service.Request(t.Context(), tc.input)
				require.ErrorIs(t, err, tc.err)
			})
		}
	})

	status, err := f.service.WatchStatus(t.Context(), token)
	require.NoError(t, err)
	require.Equal(t, StatusBlocked, status, "rejected requests leave the call blocked")
}

func TestExpiredRequestCannotBeDecidedAndRetryStartsOver(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	call := f.call(`{}`)
	token := f.hold(t, call)

	// File the request an hour ago, so its 30-minute window has passed.
	f.shiftClock(-time.Hour)
	f.request(t, token)
	f.shiftClock(0)

	status, err := f.service.WatchStatus(t.Context(), token)
	require.NoError(t, err)
	require.Equal(t, StatusExpired, status)

	_, err = f.service.Decide(t.Context(), DecideInput{OrganizationID: f.organizationID, ProjectID: f.projectID, ApprovalID: f.approvalID(t, token), Approve: true, DeciderUserID: f.approverID, Via: DecidedViaDashboard, Note: ""})
	require.ErrorIs(t, err, ErrNotPending)

	require.NotEqual(t, token, f.hold(t, call))
	status, err = f.service.WatchStatus(t.Context(), token)
	require.NoError(t, err)
	require.Equal(t, StatusExpired, status)
}

func fingerprintInput(org, server, tool, args string) HoldInput {
	return HoldInput{
		Policies:        nil,
		OrganizationID:  org,
		ProjectID:       uuid.Nil,
		RequesterURN:    "",
		RequesterUserID: "",
		Surface:         "",
		ToolsetID:       "",
		ServerID:        server,
		ToolName:        tool,
		ChatID:          "",
		Arguments:       []byte(args),
	}
}

func TestCallFingerprintIgnoresKeyOrderAndSpacing(t *testing.T) {
	t.Parallel()
	service := NewService(testenv.NewLogger(t), nil, nil, audit.NewLogger(), contentmactest.Keyring{})
	fingerprint := func(org, server, tool, args string) string {
		t.Helper()
		fp, _, err := service.callFingerprints(fingerprintInput(org, server, tool, args))
		require.NoError(t, err)
		return fp
	}
	a := fingerprint("o", "s", "t", `{"b":1,"a":{"y":2,"x":[1,2]}}`)
	require.Equal(t, a, fingerprint("o", "s", "t", ` { "a" : { "x" : [1,2], "y" : 2 }, "b" : 1 } `))

	for _, other := range []struct{ org, server, tool, args string }{
		{"o", "s", "t", `{"b":2,"a":{"y":2,"x":[1,2]}}`},
		{"o", "s", "t", `{"b":1,"a":{"y":2,"x":[2,1]}}`},
		{"o", "s", "u", `{"b":1,"a":{"y":2,"x":[1,2]}}`},
		{"o", "r", "t", `{"b":1,"a":{"y":2,"x":[1,2]}}`},
		{"p", "s", "t", `{"b":1,"a":{"y":2,"x":[1,2]}}`},
	} {
		require.NotEqual(t, a, fingerprint(other.org, other.server, other.tool, other.args))
	}

	require.Equal(t, fingerprint("o", "s", "t", ""), fingerprint("o", "s", "t", `{}`), "a call without arguments matches an empty arguments object")
}

func TestCallFingerprintIsKeyedAndMatchesOlderForms(t *testing.T) {
	t.Parallel()
	service := NewService(testenv.NewLogger(t), nil, nil, audit.NewLogger(), contentmactest.Keyring{})
	fp, matches, err := service.callFingerprints(fingerprintInput("o", "s", "t", `{"a":1}`))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(fp, "v2:"), "stored under the current pepper version")

	legacy := legacyCallFingerprint("s", "t", []byte(`{"a":1}`))
	require.NotContains(t, fp, legacy)
	require.Len(t, matches, 3)
	require.Equal(t, fp, matches[0])
	require.True(t, strings.HasPrefix(matches[1], "v1:"), "older pepper versions still match")
	require.Equal(t, legacy, matches[2], "unkeyed fingerprints held before the switch still match")
}

func TestCallFingerprintFailsWithoutKeyring(t *testing.T) {
	t.Parallel()
	service := NewService(testenv.NewLogger(t), nil, nil, audit.NewLogger(), nil)
	_, _, err := service.callFingerprints(fingerprintInput("o", "s", "t", `{}`))
	require.ErrorIs(t, err, contentmac.ErrUnavailable)
}

// The digest below was computed with the implementation that stored unkeyed
// fingerprints, so a change to the legacy encoding fails here.
func TestLegacyCallFingerprintMatchesPreKeyingDigest(t *testing.T) {
	t.Parallel()
	service := NewService(testenv.NewLogger(t), nil, nil, audit.NewLogger(), contentmactest.Keyring{})
	_, matches, err := service.callFingerprints(fingerprintInput("o", "00000000-0000-0000-0000-0000000000a1", "create_issue", `{ "title": "bug" }`))
	require.NoError(t, err)
	require.Equal(t, "34fcbb08198f8284c40f3cc6e5fab1c0c606a861935137cb7777157b7d66eaea", matches[len(matches)-1])
}

func TestApprovalHeldUnderLegacyFingerprintIsStillReleased(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	call := f.call(`{"title":"bug"}`)
	token, err := NewToken()
	require.NoError(t, err)
	_, err = repo.New(f.db).UpsertBlockedApproval(t.Context(), repo.UpsertBlockedApprovalParams{
		OrganizationID:   call.OrganizationID,
		ProjectID:        call.ProjectID,
		RiskPolicyID:     call.Policies[0].ID,
		PolicyVersion:    call.Policies[0].Version,
		Token:            token,
		RequesterUrn:     call.RequesterURN,
		RequesterUserID:  conv.ToPGTextEmpty(call.RequesterUserID),
		Surface:          call.Surface,
		SourceAdapter:    pgtype.Text{String: "", Valid: false},
		SessionID:        pgtype.Text{String: "", Valid: false},
		ChatID:           conv.StringToNullUUID(call.ChatID),
		ToolsetID:        conv.StringToNullUUID(call.ToolsetID),
		McpServerID:      conv.StringToNullUUID(call.ServerID),
		ServerUrl:        pgtype.Text{String: "", Valid: false},
		ToolName:         call.ToolName,
		CallFingerprint:  legacyCallFingerprint(call.ServerID, call.ToolName, []byte(`{"title":"bug"}`)),
		ArgumentsPreview: argumentsPreview(call.Arguments),
	})
	require.NoError(t, err)

	require.Equal(t, StatusPending, f.request(t, token))
	again, err := f.service.HoldCall(t.Context(), call)
	require.NoError(t, err)
	require.Equal(t, token, again.Token, "a retry lands on the request stored under the legacy fingerprint")

	_, err = f.service.Decide(t.Context(), DecideInput{OrganizationID: f.organizationID, ProjectID: f.projectID, ApprovalID: f.approvalID(t, token), Approve: true, DeciderUserID: f.approverID, Via: DecidedViaDashboard, Note: ""})
	require.NoError(t, err)

	released, err := f.service.HoldCall(t.Context(), call)
	require.NoError(t, err)
	require.True(t, released.Allowed)
}

func TestEveryCoveringPolicyMustApprove(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	second := f.addPolicy(t, "Second policy")
	call := f.call(`{"title":"bug"}`)
	call.Policies = append(call.Policies, second)

	firstToken := f.hold(t, call)
	f.request(t, firstToken)
	_, err := f.service.Decide(t.Context(), DecideInput{OrganizationID: f.organizationID, ProjectID: f.projectID, ApprovalID: f.approvalID(t, firstToken), Approve: true, DeciderUserID: f.approverID, Via: DecidedViaDashboard, Note: ""})
	require.NoError(t, err)

	// The first policy approved; the second now holds the call, and the first
	// approval stays unused.
	outcome, err := f.service.HoldCall(t.Context(), call)
	require.NoError(t, err)
	require.False(t, outcome.Allowed)
	require.NotNil(t, outcome.Policy)
	require.Equal(t, second.ID, outcome.Policy.ID)
	require.NotEqual(t, firstToken, outcome.Token)
	status, err := f.service.WatchStatus(t.Context(), firstToken)
	require.NoError(t, err)
	require.Equal(t, StatusApproved, status)

	f.request(t, outcome.Token)
	_, err = f.service.Decide(t.Context(), DecideInput{OrganizationID: f.organizationID, ProjectID: f.projectID, ApprovalID: f.approvalID(t, outcome.Token), Approve: true, DeciderUserID: f.approverID, Via: DecidedViaDashboard, Note: ""})
	require.NoError(t, err)

	released, err := f.service.HoldCall(t.Context(), call)
	require.NoError(t, err)
	require.True(t, released.Allowed)
	// Both approvals were used by that one retry.
	again, err := f.service.HoldCall(t.Context(), call)
	require.NoError(t, err)
	require.False(t, again.Allowed)
	require.NotNil(t, again.Policy)
	require.Equal(t, f.policy.ID, again.Policy.ID)
}

func TestUnusedApprovalExpiresWithItsWindow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	call := f.call(`{}`)
	token := f.hold(t, call)

	// Request and approve with the window already closed for the gateway's
	// clock, as if nobody retried in time.
	f.shiftClock(-29 * time.Minute)
	f.request(t, token)
	f.shiftClock(0)
	_, err := f.service.Decide(t.Context(), DecideInput{OrganizationID: f.organizationID, ProjectID: f.projectID, ApprovalID: f.approvalID(t, token), Approve: true, DeciderUserID: f.approverID, Via: DecidedViaDashboard, Note: ""})
	require.NoError(t, err)
	f.shiftClock(2 * time.Minute)

	status, err := f.service.WatchStatus(t.Context(), token)
	require.NoError(t, err)
	require.Equal(t, StatusExpired, status)
}

func TestArgumentsPreviewKeepsExactNumbers(t *testing.T) {
	t.Parallel()
	require.JSONEq(t, `{"id":9007199254740993,"nested":"{\"n\":12345678901234567890}"}`, string(argumentsPreview([]byte(`{"id":9007199254740993,"nested":{"n":12345678901234567890}}`))))
}

func TestArgumentsPreviewNotesOmittedArguments(t *testing.T) {
	t.Parallel()
	args := make(map[string]int, maxPreviewKeys+3)
	for i := range maxPreviewKeys + 3 {
		args[fmt.Sprintf("k%02d", i)] = i
	}
	raw, err := json.Marshal(args)
	require.NoError(t, err)

	var preview map[string]any
	require.NoError(t, json.Unmarshal(argumentsPreview(raw), &preview))
	require.Len(t, preview, maxPreviewKeys+1)
	require.Contains(t, preview, "k00")
	require.NotContains(t, preview, fmt.Sprintf("k%02d", maxPreviewKeys))
	require.Equal(t, "arguments not shown: 3", preview[omittedArgumentsKey])
}

func TestArgumentsPreviewKeepsAnArgumentNamedLikeTheNote(t *testing.T) {
	t.Parallel()
	args := make(map[string]int, maxPreviewKeys+1)
	for i := range maxPreviewKeys - 1 {
		args[fmt.Sprintf("k%02d", i)] = i
	}
	args[omittedArgumentsKey] = 100
	args[omittedArgumentsKey+"z"] = 101
	raw, err := json.Marshal(args)
	require.NoError(t, err)

	var preview map[string]any
	require.NoError(t, json.Unmarshal(argumentsPreview(raw), &preview))
	require.InDelta(t, 100, preview[omittedArgumentsKey], 0)
	require.Equal(t, "arguments not shown: 1", preview[omittedArgumentsKey+"…"])
}

func TestHeldCallIgnoresAChatThatIsNotInTheProject(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	call := f.call(`{"title":"unknown chat"}`)
	call.ChatID = uuid.NewString()
	row, err := repo.New(f.db).GetApprovalByToken(t.Context(), f.hold(t, call))
	require.NoError(t, err)
	require.False(t, row.ChatID.Valid)
}

func TestHeldCallRecordsTheMCPServerOnlyWhenItIsInTheProject(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	serverID := f.addRemoteServer(t, f.projectID)

	onServer := f.call(`{"channel":"#releases"}`)
	onServer.ServerID = serverID.String()
	row, err := repo.New(f.db).GetApprovalByToken(t.Context(), f.hold(t, onServer))
	require.NoError(t, err)
	require.Equal(t, uuid.NullUUID{UUID: serverID, Valid: true}, row.McpServerID)

	// A real MCP server in another project of the organization is not recorded.
	otherProjectID, err := testrepo.New(f.db).CreateProjectFixture(t.Context(), testrepo.CreateProjectFixtureParams{
		ID:             uuid.New(),
		Name:           "Other project",
		Slug:           "other-" + uuid.NewString()[:8],
		OrganizationID: f.organizationID,
	})
	require.NoError(t, err)
	inOtherProject := f.call(`{"channel":"#random"}`)
	inOtherProject.ServerID = f.addRemoteServer(t, otherProjectID).String()
	row, err = repo.New(f.db).GetApprovalByToken(t.Context(), f.hold(t, inOtherProject))
	require.NoError(t, err)
	require.False(t, row.McpServerID.Valid)

	// A Platform MCP call carries a platform toolset id, not an MCP server.
	elsewhere := f.call(`{"channel":"#general"}`)
	elsewhere.ServerID = uuid.NewString()
	row, err = repo.New(f.db).GetApprovalByToken(t.Context(), f.hold(t, elsewhere))
	require.NoError(t, err)
	require.False(t, row.McpServerID.Valid)
}

func TestHeldCallNamesTheApprovalsMCPRoute(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	outcome, err := f.service.HoldCall(t.Context(), f.call(`{"title":"held"}`))
	require.NoError(t, err)
	require.Contains(t, outcome.UserMessage, "Call request_approval on the speakeasy-approvals MCP server (https://speakeasy.test/approvals-mcp)")
}
