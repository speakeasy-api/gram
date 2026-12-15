package organizations_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	orgserver "github.com/speakeasy-api/gram/server/gen/http/organizations/server"
	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// invalidDomainAddresses parse with net/mail but break hostname label rules.
var invalidDomainAddresses = []string{
	"admin@-example.com",
	"admin@example-.com",
	"admin@sub.-example.com",
	"admin@exa_mple.com",
	"admin@example.123",
	"admin@[192.0.2.1]",
	"admin@example.com.",
	"\u0130pek@example.com",
	"admin@\u212Aexample.com",
}

// The request schema bounds each onboarding recipient to the 254-byte mailbox
// limit the server applies.
func TestSendEnterpriseAdminOnboardingEmailRequestBody_RecipientLengthMatchesServerLimit(t *testing.T) {
	t.Parallel()

	domain := strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 57) + ".com"
	atLimit := strings.Repeat("a", 254-len(domain)-1) + "@" + domain
	require.Len(t, atLimit, 254)

	require.NoError(t, orgserver.ValidateSendEnterpriseAdminOnboardingEmailRequestBody(&orgserver.SendEnterpriseAdminOnboardingEmailRequestBody{
		Recipients: []string{atLimit},
	}))

	overLimit := "a" + atLimit
	err := orgserver.ValidateSendEnterpriseAdminOnboardingEmailRequestBody(&orgserver.SendEnterpriseAdminOnboardingEmailRequestBody{
		Recipients: []string{overLimit},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "254")
}

// The invitation and setup-task assignee request schemas accept every address
// email.NormalizeMailbox accepts up to the 254-byte mailbox limit, and reject
// longer values before the handler runs.
func TestEmailRequestBodies_MatchServerMailboxRule(t *testing.T) {
	t.Parallel()

	domain := strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 57) + ".com"
	atLimit := strings.Repeat("a", 254-len(domain)-1) + "@" + domain
	require.Len(t, atLimit, 254)

	validate := map[string]func(string) error{
		"sendInvite": func(address string) error {
			return orgserver.ValidateSendInviteRequestBody(&orgserver.SendInviteRequestBody{Email: &address, RoleID: nil})
		},
		"setupTaskAssignee": func(address string) error {
			return orgserver.ValidateSetupTaskAssigneeInputRequestBody(&orgserver.SetupTaskAssigneeInputRequestBody{UserID: nil, Email: &address})
		},
	}

	accepted := []string{
		"person@example.com",
		"Person.Name+tag@Sub.Example.COM",
		" person@example.com ",
		atLimit,
	}
	for name, check := range validate {
		for _, address := range accepted {
			_, ok := email.NormalizeMailbox(address)
			require.True(t, ok, "server rule must accept %q", address)
			require.NoError(t, check(address), "%s schema must accept %q", name, address)
		}

		err := check("a" + atLimit)
		require.Error(t, err, "%s schema must reject a value over 254 characters", name)
		require.Contains(t, err.Error(), "254")

		require.Error(t, check("not-an-address"), "%s schema must reject a value that is not an address", name)
	}
}

func TestService_SendEnterpriseAdminOnboardingEmail_RefusesInvalidHostnameLabels(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)
	sent := recordLoopsSends(t, ti.loops)
	staffCtx := platformAdminContext(t, ctx)

	for _, address := range invalidDomainAddresses {
		t.Run(address, func(t *testing.T) {
			t.Parallel()

			res, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
				Recipients: []string{address},
			})
			require.Nil(t, res)
			requireOopsCode(t, err, oops.CodeBadRequest)
			require.Empty(t, sent())
		})
	}
}

func TestService_SendInvite_RefusesInvalidEmailAddresses(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)
	sent := recordLoopsSends(t, ti.loops)

	invalid := append([]string{
		"Alice <alice@example.com>",
		"alice@example.com (comment)",
		"user@localhost",
		strings.Repeat("a", 65) + "@example.com",
	}, invalidDomainAddresses...)
	for _, address := range invalid {
		t.Run(address, func(t *testing.T) {
			t.Parallel()

			res, err := ti.service.SendInvite(ctx, &gen.SendInvitePayload{Email: address})
			require.Nil(t, res)
			requireOopsCode(t, err, oops.CodeBadRequest)
			require.Empty(t, sent())
		})
	}
}

func TestService_SendInvite_AcceptsValidEmailAddress(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)
	recordLoopsSends(t, ti.loops)

	valid := fmt.Sprintf("Invitee-%s@Sub.Example.COM", uuid.NewString()[:8])
	res, err := ti.service.SendInvite(ctx, &gen.SendInvitePayload{Email: valid})
	require.NoError(t, err)
	require.Equal(t, strings.ToLower(valid), res.Email)
}

func TestService_UpdateSetupTask_RefusesInvalidAssigneeEmailAddresses(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)
	recordLoopsSends(t, ti.loops)

	for _, address := range append([]string{"Alice <alice@example.com>", "user@localhost"}, invalidDomainAddresses...) {
		t.Run(address, func(t *testing.T) {
			t.Parallel()

			res, err := ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{
				TaskKey:  "instrument-agents",
				Assignee: &gen.SetupTaskAssigneeInput{Email: conv.PtrEmpty(address)},
			})
			require.Nil(t, res)
			requireOopsCode(t, err, oops.CodeBadRequest)
		})
	}
}
