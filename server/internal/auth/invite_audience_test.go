package auth_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/cache"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

type audienceEnrollment struct {
	recipient string
	userID    string
}

type recordingAudienceEnroller struct {
	mu      sync.Mutex
	entries []audienceEnrollment
}

func (r *recordingAudienceEnroller) AddToAudience(_ context.Context, recipient, userID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = append(r.entries, audienceEnrollment{recipient: recipient, userID: userID})
}

func (r *recordingAudienceEnroller) Entries() []audienceEnrollment {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]audienceEnrollment(nil), r.entries...)
}

// failingDeleteCache lets the first Delete through and fails every later one.
// Sign-in invalidates the user-info cache once during membership
// reconciliation and again after accepting a pending invitation, so only the
// invitation's invalidation fails.
type failingDeleteCache struct {
	cache.Cache
	deletes *atomic.Int32
}

var errCacheDeleteFailed = errors.New("cache delete failed")

func (c failingDeleteCache) Delete(ctx context.Context, key string) error {
	if c.deletes.Add(1) > 1 {
		return errCacheDeleteFailed
	}
	if err := c.Cache.Delete(ctx, key); err != nil {
		return fmt.Errorf("delete %q: %w", key, err)
	}
	return nil
}

func TestE2E_Callback_EnrollsAcceptedInviteeInAudience(t *testing.T) {
	t.Parallel()

	ctx, inst := newE2EAuthService(t, inviteAudienceUserInfo(), inviteAudienceFetcher())
	requireCallbackEnrollsInvitee(t, ctx, inst)
}

func TestE2E_Callback_EnrollsAcceptedInviteeWhenCacheInvalidationFails(t *testing.T) {
	t.Parallel()

	deletes := &atomic.Int32{}
	ctx, inst := newE2EAuthServiceWithResolverCache(t, inviteAudienceUserInfo(), inviteAudienceFetcher(), func(c cache.Cache) cache.Cache {
		return failingDeleteCache{Cache: c, deletes: deletes}
	})
	requireCallbackEnrollsInvitee(t, ctx, inst)
	require.Greater(t, deletes.Load(), int32(1), "the invitation's cache invalidation must run and fail")
}

const (
	inviteAudienceWorkOSUserID = "user_01WORKOS_INVITE_AUDIENCE"
	inviteAudienceWorkOSOrgID  = "org_01INVITE_AUDIENCE"
	inviteAudienceGramOrgID    = "gram_org_invite_audience"
)

func inviteAudienceFetcher() *mockWorkOSFetcher {
	return &mockWorkOSFetcher{
		members: map[string][]workos.Member{
			inviteAudienceWorkOSUserID: {
				{ID: "om_INVITE_AUDIENCE", UserID: inviteAudienceWorkOSUserID, OrganizationID: inviteAudienceWorkOSOrgID, Organization: "Invite Audience", RoleSlugs: []string{"member"}},
			},
		},
		orgs: map[string]*workos.Organization{
			inviteAudienceWorkOSOrgID: {ID: inviteAudienceWorkOSOrgID, Name: "Invite Audience"},
		},
	}
}

func inviteAudienceUserInfo() *MockUserInfo {
	return &MockUserInfo{
		UserID:         inviteAudienceWorkOSUserID,
		Email:          "invite-audience@example.com",
		OrganizationID: inviteAudienceWorkOSOrgID,
		Organizations:  []MockOrganizationEntry{},
	}
}

func requireCallbackEnrollsInvitee(t *testing.T, ctx context.Context, inst *e2eInstance) {
	t.Helper()

	enroller := &recordingAudienceEnroller{}
	inst.service.SetAudienceEnroller(enroller)

	workosID := inviteAudienceWorkOSOrgID
	require.NoError(t, inst.createTestOrganization(ctx, MockOrganizationEntry{
		ID:       inviteAudienceGramOrgID,
		Name:     "Invite Audience",
		Slug:     "invite-audience",
		WorkosID: &workosID,
	}, ""))

	email := inviteAudienceUserInfo().Email
	_, err := orgRepo.New(inst.conn).CreateInvitation(ctx, orgRepo.CreateInvitationParams{
		OrganizationID: inviteAudienceGramOrgID,
		Email:          email,
		TokenHash:      "invite-audience-token-hash",
		InviterUserID:  pgtype.Text{String: "", Valid: false},
		RoleSlug:       pgtype.Text{String: "member", Valid: true},
		ExpiresInDays:  7,
	})
	require.NoError(t, err)

	result, err := inst.callbackWithNonce(ctx, t)
	require.NoError(t, err)
	require.NotContains(t, result.Location, "signin_error=")

	entries := enroller.Entries()
	require.Len(t, entries, 1)
	require.Equal(t, email, entries[0].recipient)
	require.NotEmpty(t, entries[0].userID)
}
