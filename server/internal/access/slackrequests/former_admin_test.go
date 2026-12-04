package slackrequests_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/access"
	"github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/access/slackrequests"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	userrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// removeMember ends the member's organization membership and keeps every
// other row, as removing someone from the organization does.
func (f *fixture) removeMember(t *testing.T, userID string) {
	t.Helper()
	err := testrepo.New(f.db).ForceSoftDeleteOrganizationUserRelationship(t.Context(), testrepo.ForceSoftDeleteOrganizationUserRelationshipParams{
		OrganizationID: f.organizationID,
		UserID:         conv.ToPGText(userID),
	})
	require.NoError(t, err)
}

func TestFinishClosesCardsOfRecipientsOutsideTheAdministrators(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	project, err := projectsrepo.New(f.db).CreateProject(t.Context(), projectsrepo.CreateProjectParams{
		Name:           "Former Admin Project",
		Slug:           "former-admin-" + uuid.NewString()[:8],
		OrganizationID: f.organizationID,
	})
	require.NoError(t, err)
	// Every user may read the project, so a lookup for anyone names it.
	projectSelector, err := authz.NewSelector(authz.ScopeProjectRead, project.ID.String()).MarshalJSON()
	require.NoError(t, err)
	_, err = repo.New(f.db).UpsertPrincipalGrant(t.Context(), repo.UpsertPrincipalGrantParams{
		OrganizationID: f.organizationID,
		PrincipalUrn:   authz.AllUsersPrincipal(),
		Scope:          string(authz.ScopeProjectRead),
		Selectors:      projectSelector,
	})
	require.NoError(t, err)

	secondAdminID, secondAdminEmail := f.addMember(t, "Second Admin")
	f.makeAdmin(t, secondAdminID)
	f.slack.mapUser(secondAdminEmail, "UADMIN2")

	row, err := repo.New(f.db).InsertAccessRequest(t.Context(), repo.InsertAccessRequestParams{
		OrganizationID:  f.organizationID,
		RequesterUserID: f.requesterID,
		Scope:           string(authz.ScopeLogRead),
		Selector:        []byte(`{"resource_kind":"project","resource_id":"` + project.ID.String() + `"}`),
		ResourceName:    conv.ToPGText("Former Admin Project"),
		Message:         conv.ToPGTextEmpty(""),
		ChallengeIds:    []string{},
		ExpiresAt:       conv.ToPGTimestamptz(time.Now().Add(24 * time.Hour)),
	})
	require.NoError(t, err)
	target := slackrequests.Target{OrganizationID: f.organizationID, RequestID: row.ID}
	_, err = f.notifier.Notify(t.Context(), target)
	require.NoError(t, err)
	require.Len(t, f.slack.callsTo("chat.postMessage"), 2)

	f.removeMember(t, secondAdminID)
	f.decide(t, target, access.AccessRequestStatusDenied)
	require.NoError(t, f.notifier.Finish(t.Context(), target))

	byChannel := make(map[string]slackCall)
	for _, update := range f.slack.callsTo("chat.update") {
		byChannel[update.Form.Get("channel")] = update
	}
	require.Len(t, byChannel, 2, "both DMs lose their buttons")

	current := byChannel["DUADMIN"]
	require.Contains(t, current.Form.Get("text"), "Denied")
	require.Contains(t, current.Form.Get("blocks"), "Former Admin Project")

	former := byChannel["DUADMIN2"]
	for _, field := range []string{"text", "blocks"} {
		body := former.Form.Get(field)
		require.Contains(t, body, "closed")
		require.NotContains(t, body, "Former Admin Project")
		require.NotContains(t, body, project.ID.String())
		require.NotContains(t, body, "Ada Member")
		require.NotContains(t, body, "Denied")
		require.NotContains(t, body, "Grace Admin")
	}
}

func TestClickOnADecidedRequestByAFormerAdministratorShowsAClosedCard(t *testing.T) {
	t.Parallel()
	c := newClickFixture(t)
	c.decide(t, c.target, access.AccessRequestStatusDenied)
	c.removeMember(t, c.adminID)
	c.decider.err = access.ErrAccessRequestNotPending

	c.click(t, "UADMIN", "access_request.deny", c.target.RequestID.String())
	reply := c.responder.only(t)
	require.True(t, reply.ReplaceOriginal)
	require.Contains(t, reply.Text, "closed")
	require.NotContains(t, reply.Text, "Ada Member")
	require.NotContains(t, reply.Text, "Denied")
}

func TestFinishClosesCardsOfBlockedAdministrators(t *testing.T) {
	t.Parallel()
	for name, block := range map[string]func(t *testing.T, f *fixture){
		"org admin blocked": func(t *testing.T, f *fixture) {
			t.Helper()
			selector, err := authz.NewSelector(authz.ScopeOrgBlockedAdmin, f.organizationID).MarshalJSON()
			require.NoError(t, err)
			_, err = repo.New(f.db).UpsertPrincipalGrant(t.Context(), repo.UpsertPrincipalGrantParams{
				OrganizationID: f.organizationID,
				PrincipalUrn:   urn.NewPrincipal(urn.PrincipalTypeUser, f.adminID),
				Scope:          string(authz.ScopeOrgBlockedAdmin),
				Selectors:      selector,
			})
			require.NoError(t, err)
		},
		"account blocked": func(t *testing.T, f *fixture) {
			t.Helper()
			require.NoError(t, userrepo.New(f.db).SetUserBlacklisted(t.Context(), userrepo.SetUserBlacklistedParams{Blacklisted: true, ID: f.adminID}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newClickFixture(t)
			block(t, c.fixture)
			c.decide(t, c.target, access.AccessRequestStatusDenied)

			require.NoError(t, c.notifier.Finish(t.Context(), c.target))
			updates := c.slack.callsTo("chat.update")
			require.Len(t, updates, 1)
			require.Equal(t, "This access request is closed.", updates[0].Form.Get("text"))
			require.NotContains(t, updates[0].Form.Get("blocks"), "Ada Member")

			c.decider.err = access.ErrAccessRequestNotPending
			c.click(t, "UADMIN", "access_request.deny", c.target.RequestID.String())
			reply := c.responder.only(t)
			require.Equal(t, "This access request is closed.", reply.Text)
		})
	}
}

func TestClickWithAPastEndOfDayOnAClosedRequestShowsTheClosedCard(t *testing.T) {
	t.Parallel()
	c := newClickFixture(t)
	require.NoError(t, userrepo.New(c.db).SetUserBlacklisted(t.Context(), userrepo.SetUserBlacklistedParams{Blacklisted: true, ID: c.adminID}))
	c.decide(t, c.target, access.AccessRequestStatusDenied)

	past := strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)
	c.clickWithWindow(t, "UADMIN", "access_request.allow", c.target.RequestID.String(), "eod|"+past)
	require.Empty(t, c.decider.inputs)
	reply := c.responder.only(t)
	require.True(t, reply.ReplaceOriginal)
	require.Equal(t, "This access request is closed.", reply.Text)
}
