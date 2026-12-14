package auditapi_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/auditlogs"
	"github.com/speakeasy-api/gram/server/internal/audit"
)

func TestAuditService_List_AccessRequestSnapshotsNameTheSelector(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAuditService(t)
	authCtx := testAuthContext(t, ctx)

	targetID := uuid.NewString()
	snapshot := func(resourceID, name string) []byte {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"ID":           uuid.NewString(),
			"Scope":        "environment:write",
			"Status":       "pending",
			"Selector":     map[string]any{"ResourceKind": "environment", "ResourceID": resourceID},
			"ResourceName": name,
		})
		require.NoError(t, err)
		return raw
	}
	seed := func(action audit.Action, before, after []byte) uuid.UUID {
		t.Helper()
		return insertAuditLog(t, ctx, ti, auditLogSeed{
			organizationID:     authCtx.ActiveOrganizationID,
			projectID:          uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			actorID:            "user:requester",
			actorType:          "user",
			actorDisplayName:   nil,
			actorSlug:          nil,
			action:             string(action),
			subjectID:          uuid.NewString(),
			subjectType:        "access_request",
			subjectDisplayName: nil,
			subjectSlug:        nil,
			beforeSnapshot:     before,
			afterSnapshot:      after,
			metadata:           nil,
		})
	}
	// Entries written with the label their writer could see.
	concrete := seed(audit.ActionAccessRequestDeny, snapshot(targetID, "Private Target"), snapshot(targetID, "Private Target"))
	wildcard := seed(audit.ActionAccessRequestCreate, nil, snapshot("*", "Private Target"))

	result, err := ti.service.List(ctx, &gen.ListPayload{
		ApikeyToken: nil, SessionToken: nil, Cursor: nil, ProjectSlug: nil,
		ActorID: nil, Action: nil, SubjectType: new("access_request"), SubjectID: nil,
	})
	require.NoError(t, err)
	byID := make(map[string]*gen.AuditLog, len(result.Logs))
	for _, log := range result.Logs {
		byID[log.ID] = log
	}

	requireName := func(raw json.RawMessage, want string) {
		t.Helper()
		require.NotContains(t, string(raw), "Private Target")
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(raw, &decoded))
		require.Equal(t, want, decoded["ResourceName"])
	}
	requireName(byID[concrete.String()].BeforeSnapshot, targetID)
	requireName(byID[concrete.String()].AfterSnapshot, targetID)
	require.Nil(t, byID[wildcard.String()].BeforeSnapshot)
	requireName(byID[wildcard.String()].AfterSnapshot, "Every resource")
}

func TestAuditService_List_RiskPolicyBypassSnapshotsOmitTheNote(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAuditService(t)
	authCtx := testAuthContext(t, ctx)

	// An entry written while snapshots still carried the requester's note.
	snapshot := []byte(`{"id":"req-1","note":"quoted session content","status":"approved"}`)
	id := insertAuditLog(t, ctx, ti, auditLogSeed{
		organizationID:     authCtx.ActiveOrganizationID,
		projectID:          uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		actorID:            "user:approver",
		actorType:          "user",
		actorDisplayName:   nil,
		actorSlug:          nil,
		action:             string(audit.ActionRiskPolicyBypassRequestApprove),
		subjectID:          uuid.NewString(),
		subjectType:        "risk_policy",
		subjectDisplayName: nil,
		subjectSlug:        nil,
		beforeSnapshot:     snapshot,
		afterSnapshot:      snapshot,
		metadata:           nil,
	})

	result, err := ti.service.List(ctx, &gen.ListPayload{
		ApikeyToken: nil, SessionToken: nil, Cursor: nil, ProjectSlug: nil,
		ActorID: nil, Action: new(string(audit.ActionRiskPolicyBypassRequestApprove)), SubjectType: nil, SubjectID: nil,
	})
	require.NoError(t, err)
	var found bool
	for _, log := range result.Logs {
		if log.ID != id.String() {
			continue
		}
		found = true
		require.JSONEq(t, `{"id":"req-1","status":"approved"}`, string(log.BeforeSnapshot))
		require.JSONEq(t, `{"id":"req-1","status":"approved"}`, string(log.AfterSnapshot))
	}
	require.True(t, found)
}
