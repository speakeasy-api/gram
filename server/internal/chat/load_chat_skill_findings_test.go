package chat_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/chat"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	seedrepo "github.com/speakeasy-api/gram/server/internal/demoseed/repo"
	hooksrepo "github.com/speakeasy-api/gram/server/internal/hooks/repo"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/skills"
	skillsrepo "github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestLoadChatSkillFindings(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)
	const sessionID = "legacy-session"
	chatID, err := repo.New(ti.conn).UpsertChat(ctx, repo.UpsertChatParams{
		ID: chat.SessionIDToChatID(sessionID), ProjectID: ti.projectID, OrganizationID: ti.orgID,
		UserID: conv.ToPGText("owner"), ExternalUserID: pgtype.Text{}, Title: conv.ToPGText("session"),
	})
	require.NoError(t, err)
	seedNMessages(t, ctx, ti, chatID, 1)
	policies := riskrepo.New(ti.conn)
	policyID := uuid.New()
	_, err = policies.CreateRiskPolicy(ctx, riskrepo.CreateRiskPolicyParams{
		ID:             policyID,
		ProjectID:      ti.projectID,
		OrganizationID: ti.orgID,
		Name:           "Prompt injection",
		Sources:        []string{"prompt_injection"},
		Enabled:        true,
		Action:         "flag",
		AudienceType:   "everyone",
		AutoName:       false,
	})
	require.NoError(t, err)
	observe := func(name, actor, nativeID string, reconciled bool) *skills.CaptureResult {
		t.Helper()
		version, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, "---\nname: "+name+"\ndescription: Example.\n---\n\nOriginal.\n")
		require.NoError(t, err)
		now := conv.ToPGTimestamptz(time.Now())
		stamp := now
		stamp.Valid = reconciled
		err = seedrepo.New(ti.conn).SkillsInsertActivation(ctx, seedrepo.SkillsInsertActivationParams{
			ID:             uuid.New(),
			ProjectID:      ti.projectID,
			IdempotencyKey: uuid.NewString(),
			UserID:         actor,
			UserEmail:      "",
			Hostname:       "",
			SessionID:      nativeID,
			SkillName:      name,
			SkillVersionID: version.SkillVersionID,
			SkillID:        version.SkillID,
			SeenAt:         now,
			ReconciledAt:   stamp,
			SyncedAt:       stamp,
		})
		require.NoError(t, err)
		err = policies.RecordSkillPromptInjectionScan(ctx, riskrepo.RecordSkillPromptInjectionScanParams{
			SkillVersionID: uuid.NullUUID{UUID: version.SkillVersionID, Valid: true},
			ProjectID:      ti.projectID,
			Source:         "prompt_injection",
			Found:          true,
			RuleID:         conv.ToPGText("prompt_injection"),
			Description:    conv.ToPGText("Override instructions."),
			Confidence:     pgtype.Float8{Float64: 0.95, Valid: true},
		})
		require.NoError(t, err)
		return version
	}
	version := observe("runbook", "owner", sessionID, true)
	observe("runbook", "owner", sessionID, true)
	blocked := observe("blocked", "owner", sessionID, true)
	observe("foreign", "other", sessionID, true)
	observe("unattributed", "", sessionID, true)
	observe("unrelated", "owner", "different-session", true)
	observe("pending", "owner", sessionID, false)
	_, err = skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, "---\nname: runbook\ndescription: Example.\n---\n\nReplacement.\n")
	require.NoError(t, err)
	_, err = skillsrepo.New(ti.conn).ArchiveSkill(ctx, skillsrepo.ArchiveSkillParams{ProjectID: ti.projectID, ID: version.SkillID})
	require.NoError(t, err)
	load := func(chatID uuid.UUID, grants ...authz.Grant) []*gen.ChatSkillFinding {
		t.Helper()
		viewer := authztest.WithExactGrants(t, ctx, append(grants, authz.NewGrant(authz.ScopeChatRead, chatID.String()))...)
		got, err := ti.service.LoadChat(viewer, loadPayload(chatID.String()))
		require.NoError(t, err)
		require.Nil(t, got.SkillFindingsUnavailable)
		return got.SkillFindings
	}
	read := authz.NewGrant(authz.ScopeSkillRead, ti.projectID.String())
	require.Empty(t, load(chatID))
	require.Len(t, load(chatID, read), 2)
	got := load(chatID, read, authz.NewGrant(authz.ScopeSkillBlockedRead, blocked.SkillID.String()))
	require.Equal(t, []*gen.ChatSkillFinding{{
		SkillID:        version.SkillID.String(),
		SkillName:      "runbook",
		SkillVersionID: version.SkillVersionID.String(),
		RuleID:         "prompt_injection",
		Description:    "Override instructions.",
		Confidence:     0.95,
	}}, got)
	// Agent hooks use a reserved session namespace, not a human actor.
	agentID := seedAgent(t, ctx, ti, "owner", "Captured agent")
	agentSession := urn.NewPrincipal(urn.PrincipalTypeAgent, agentID.String()).String() + ":native"
	agentChatID, err := repo.New(ti.conn).UpsertChat(ctx, repo.UpsertChatParams{
		ID: chat.SessionIDToChatID(agentSession), ProjectID: ti.projectID, OrganizationID: ti.orgID,
		UserID: pgtype.Text{}, ExternalUserID: pgtype.Text{}, Title: conv.ToPGText("agent session"),
	})
	require.NoError(t, err)
	seedNMessages(t, ctx, ti, agentChatID, 1)
	agentVersion := observe("agent-runbook", "", agentSession, true)
	require.Empty(t, load(agentChatID, read))
	_, err = hooksrepo.New(ti.conn).LinkChatActingAgent(ctx, hooksrepo.LinkChatActingAgentParams{
		AgentID: uuid.NullUUID{UUID: agentID, Valid: true}, ID: agentChatID, ProjectID: ti.projectID,
	})
	require.NoError(t, err)
	agentFindings := load(agentChatID, read)
	require.Len(t, agentFindings, 1)
	require.Equal(t, agentVersion.SkillVersionID.String(), agentFindings[0].SkillVersionID)

	_, err = policies.BumpRiskPolicyVersion(ctx, riskrepo.BumpRiskPolicyVersionParams{ID: policyID, ProjectID: ti.projectID})
	require.NoError(t, err)
	require.Empty(t, load(chatID, read))
}
