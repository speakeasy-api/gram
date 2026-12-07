package assistantmemories

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	authzv1 "github.com/speakeasy-api/gram/infra/gen/gram/authz/v1"
	gen "github.com/speakeasy-api/gram/server/gen/assistant_memories"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/memory/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

// challengeView is the part of a recorded access challenge that the
// organization's challenge listing shows.
type challengeView struct {
	operation    string
	outcome      string
	reason       string
	scope        string
	resourceKind string
	resourceID   string
	selector     string
}

// takeChallenges returns the access challenges recorded since the previous
// call, as the listing shows them, along with their raw payloads.
func takeChallenges(t *testing.T, conn *pgxpool.Pool, seen *int64) ([]challengeView, [][]byte) {
	t.Helper()

	rows, err := testrepo.New(conn).ListPublishOutboxRows(t.Context())
	require.NoError(t, err)

	var views []challengeView
	var raw [][]byte
	for _, row := range rows {
		if row.ID <= *seen {
			continue
		}
		*seen = row.ID
		if row.Topic != string(proto.MessageName(&authzv1.Challenge{})) {
			continue
		}
		message := &authzv1.Challenge{}
		require.NoError(t, proto.Unmarshal(row.Message, message))
		views = append(views, challengeView{
			operation:    message.GetOperation(),
			outcome:      message.GetOutcome(),
			reason:       message.GetReason(),
			scope:        message.GetScope(),
			resourceKind: message.GetResourceKind(),
			resourceID:   message.GetResourceId(),
			selector:     message.GetSelector(),
		})
		raw = append(raw, row.Message)
	}

	return views, raw
}

func TestAssistantMemories_DeniedLookupChallengesMatchMissingMemory(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "assistant_memories_challenges")
	require.NoError(t, err)

	orgID := "org_" + uuid.NewString()
	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Test Organization",
		Slug:        orgID,
		WorkosID:    conv.ToPGText(orgID),
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)

	projectID := uuid.New()
	assistantA := uuid.New()
	assistantB := uuid.New()
	memoryB := uuid.New()
	missing := uuid.New()
	createdAt := time.Date(2026, 5, 5, 12, 0, 0, 0, time.UTC)

	mem := &fakeMemory{listFn: nil, deleteFn: nil, getFn: func(_ context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
		if id == memoryB {
			return repo.GetAssistantMemoryByIDRow(makeRepoMemory(memoryB, assistantB, projectID, createdAt)), nil
		}
		return repo.GetAssistantMemoryByIDRow{}, oops.E(oops.CodeNotFound, nil, "memory not found")
	}}
	svc := &Service{
		tracer: tracerProvider.Tracer("test"),
		logger: logger,
		auth:   nil,
		authz:  authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysEnabled, workos.NewStubClient()),
		memory: mem,
	}

	sessionID := "session-test"
	projectSlug := "project-test"
	callerCtx := contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
		ActiveOrganizationID:  orgID,
		UserID:                "user-test",
		ExternalUserID:        "",
		APIKeyID:              "",
		SessionID:             &sessionID,
		ProjectID:             &projectID,
		OrganizationSlug:      orgID,
		Email:                 nil,
		AccountType:           "enterprise",
		HasActiveSubscription: false,
		Whitelisted:           false,
		ProjectSlug:           &projectSlug,
		APIKeyScopes:          nil,
		IsAdmin:               false,
	})

	grantSets := map[string][]authz.Grant{
		"no grant on the owning assistant": {
			authz.NewGrant(authz.ScopeAssistantWrite, assistantA.String()),
		},
		"grant and a block on the owning assistant": {
			authz.NewGrant(authz.ScopeAssistantWrite, assistantB.String()),
			authz.NewGrant(authz.ScopeAssistantBlockedRead, assistantB.String()),
			authz.NewGrant(authz.ScopeAssistantBlockedWrite, assistantB.String()),
		},
	}

	var seen int64
	for name, grants := range grantSets {
		grantedCtx := authz.GrantsToContext(callerCtx, grants)

		lookups := map[string]func(id uuid.UUID) error{
			"get": func(id uuid.UUID) error {
				_, err := svc.GetAssistantMemory(grantedCtx, &gen.GetAssistantMemoryPayload{ID: id.String(), SessionToken: nil, ProjectSlugInput: nil})
				return err
			},
			"delete": func(id uuid.UUID) error {
				return svc.DeleteAssistantMemory(grantedCtx, &gen.DeleteAssistantMemoryPayload{ID: id.String(), SessionToken: nil, ProjectSlugInput: nil})
			},
		}

		for op, lookup := range lookups {
			requireOopsCode(t, lookup(missing), oops.CodeForbidden)
			absent, _ := takeChallenges(t, conn, &seen)

			requireOopsCode(t, lookup(memoryB), oops.CodeForbidden)
			denied, deniedRaw := takeChallenges(t, conn, &seen)

			require.NotEmpty(t, absent, "%s %s: missing memory challenge", name, op)
			require.Equal(t, absent, denied, "%s %s: challenges", name, op)
			for _, payload := range deniedRaw {
				require.False(t, bytes.Contains(payload, []byte(assistantB.String())), "%s %s: challenge names the owning assistant", name, op)
			}
		}
	}
}
