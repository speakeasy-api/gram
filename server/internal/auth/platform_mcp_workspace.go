package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/emaildomain"
	"github.com/speakeasy-api/gram/server/internal/growthsignals"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	usersRepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// ErrUserHasPendingInvitation refuses organization creation for a user who has
// a live invitation from an organization with a verified domain matching the
// user's email domain.
var ErrUserHasPendingInvitation = errors.New("user has a pending organization invitation")

const pendingInvitationMessage = "You have a pending invitation to a Speakeasy organization. Accept it from your invitation email, then sign in again."

// ErrWorkspaceCreationInProgress refuses a Platform MCP workspace while
// another submit for the same user is still creating one.
var ErrWorkspaceCreationInProgress = errors.New("workspace creation already in progress")

// platformMCPWorkspaceLeaseTTL bounds how long a per-user workspace lease is
// held if its holder dies before releasing it. It is well above the time a
// provisioning takes, WorkOS call included.
const platformMCPWorkspaceLeaseTTL = 2 * time.Minute

// platformMCPClientProperty names the MCP client behind a Platform MCP signup
// on its analytics events.
const platformMCPClientProperty = "client"

// PlatformMCPWorkspaceNameSuggestion returns the name the Platform MCP
// workspace form starts with: the company from a work email domain, or the
// user's own name for a personal mailbox. An empty result leaves the field
// blank.
func (s *Service) PlatformMCPWorkspaceNameSuggestion(ctx context.Context, userID string) (string, error) {
	user, err := usersRepo.New(s.db).GetUser(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("read user for workspace name: %w", err)
	}
	return suggestWorkspaceName(user.Email, user.DisplayName), nil
}

func suggestWorkspaceName(email, displayName string) string {
	local, domain, _ := strings.Cut(strings.ToLower(strings.TrimSpace(email)), "@")
	candidates := make([]string, 0, 3)
	// A personal mailbox domain names a mail service, not the user's company,
	// so a workspace name suggested from one would be wrong for every user on it.
	if domain != "" && !emaildomain.IsFreeWebmail(domain) {
		candidates = append(candidates, capitalizeFirst(orgprovision.NameFromHostname(domain)))
	}
	if name := strings.TrimSpace(displayName); name != "" {
		candidates = append(candidates, name+"'s organization")
	}
	if local != "" {
		candidates = append(candidates, local+"'s organization")
	}
	for _, candidate := range candidates {
		if name, err := orgprovision.ValidateName(candidate); err == nil {
			return name
		}
	}
	return ""
}

func capitalizeFirst(value string) string {
	first, size := utf8.DecodeRuneInString(value)
	if first == utf8.RuneError {
		return value
	}
	return string(unicode.ToUpper(first)) + value[size:]
}

// ProvisionPlatformMCPWorkspace creates the first organization for a user who
// signed in through the Platform MCP OAuth flow and belongs to none. It runs
// the same provisioning as a dashboard signup: the WorkOS organization, the
// user as organization admin, the default entitlements (which include
// platform_mcp), and the 14-day enterprise trial, in one transaction. It then
// creates the Default project, so the agent has a project to work in straight
// away.
//
// clientName is the registered name of the OAuth client the user is
// connecting. It attributes the signup to that MCP client in analytics.
//
// It returns the organization ID and its stored name.
func (s *Service) ProvisionPlatformMCPWorkspace(ctx context.Context, userID, name, clientName string) (string, string, error) {
	orgName, err := orgprovision.ValidateName(name)
	if err != nil {
		return "", "", err
	}

	user, err := usersRepo.New(s.db).GetUser(ctx, userID)
	if err != nil {
		return "", "", fmt.Errorf("read user for workspace: %w", err)
	}

	org, err := s.provisionFirstOrgForUser(ctx, userID, orgName, user.Email)
	if err != nil {
		return "", "", err
	}

	if _, err := s.getProjectsOrSetupDefaults(ctx, org.ID); err != nil {
		return "", "", fmt.Errorf("setup default project: %w", err)
	}

	if err := s.trialNotifier.TrialStarted(ctx, org.ID); err != nil {
		s.logger.ErrorContext(ctx, "failed to notify trial started", attr.SlogError(err), attr.SlogOrganizationID(org.ID), attr.SlogUserID(userID))
	}

	s.captureSignupTelemetry(ctx, user.Email, org.Name, org, createdViaPlatformMCP, map[string]string{
		growthsignals.PropertySignupSource: createdViaPlatformMCP,
		platformMCPClientProperty:          clientName,
	}, nil)

	return org.ID, org.Name, nil
}

// provisionFirstOrgForUser serializes Platform MCP organization creation per
// user behind a Redis lease before delegating to provisionOrgForUser. Only one
// concurrent submit creates a workspace and a trial; the other is refused at
// once.
//
// The lease lives in Redis, not Postgres, so no database connection is held
// while provisioning calls WorkOS and takes its own connections. A lease that
// outlives its TTL lapses, so a provisioning slower than the TTL is not
// serialized.
func (s *Service) provisionFirstOrgForUser(ctx context.Context, userID, orgName, actorEmail string) (orgRepo.OrganizationMetadatum, error) {
	var empty orgRepo.OrganizationMetadatum

	leases, ok := s.nonceStore.(cache.LeaseCache)
	if !ok {
		return empty, errors.New("workspace lock store does not support leases")
	}
	key := "platform-mcp-workspace:" + userID
	owner := uuid.NewString()
	held, err := leases.AcquireLease(ctx, key, owner, platformMCPWorkspaceLeaseTTL)
	if err != nil {
		return empty, fmt.Errorf("acquire workspace lock: %w", err)
	}
	if !held {
		return empty, ErrWorkspaceCreationInProgress
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		released, err := leases.ReleaseLeaseIfOwner(releaseCtx, key, owner)
		switch {
		case err != nil:
			s.logger.ErrorContext(releaseCtx, "failed to release Platform MCP workspace lock", attr.SlogError(err), attr.SlogUserID(userID))
		case !released:
			s.logger.WarnContext(releaseCtx, "Platform MCP workspace lock expired or changed owner before release", attr.SlogUserID(userID))
		}
	}()

	org, err := s.provisionOrgForUser(ctx, userID, orgName, orgProvisionOptions{
		StripePromotionCodeID: "",
		Whitelisted:           true,
		ProvisionTrial:        true,
		PartnerCode:           "",
		ActorEmail:            actorEmail,
		CreationSource:        orgprovision.SourcePlatformMCP,
	})
	if err != nil {
		return empty, fmt.Errorf("provision workspace: %w", err)
	}
	return org, nil
}

// resolveActorEmail returns actorEmail trimmed, or the stored email of userID
// when actorEmail is empty. A user with no row yields an empty email. The
// address keeps its case, so the verified-domain check sees the domain as the
// identity provider reported it.
func (s *Service) resolveActorEmail(ctx context.Context, userID, actorEmail string) (string, error) {
	if email := strings.TrimSpace(actorEmail); email != "" {
		return email, nil
	}
	user, err := usersRepo.New(s.db).GetUser(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("read user for pending invitations: %w", err)
	}
	return strings.TrimSpace(user.Email), nil
}

// requireNoVerifiedDomainInvitation refuses organization creation with
// ErrUserHasPendingInvitation when email has a live invitation from an
// organization whose verified domain matches the email's domain. Invitations
// from any other organization do not refuse it: any organization can invite
// any address and names itself. The invitation lookup uses the normalized
// address; the domain match uses email as given, as the Platform MCP
// invitation view does.
func requireNoVerifiedDomainInvitation(ctx context.Context, queries *orgRepo.Queries, email string) error {
	normalized := conv.NormalizeEmail(email)
	if normalized == "" {
		return nil
	}

	invitations, err := queries.ListPendingInvitationsForEmail(ctx, normalized)
	if err != nil {
		return fmt.Errorf("list pending invitations: %w", err)
	}
	for _, invitation := range invitations {
		if emaildomain.MatchesVerifiedDomain(email, invitation.VerifiedDomains) {
			return ErrUserHasPendingInvitation
		}
	}
	return nil
}
