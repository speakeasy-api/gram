package mcpconnectionhealth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth/repo"
	"github.com/speakeasy-api/gram/server/internal/sessionlifetime"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// maxPersonSignIns is how many of one person's sign-ins under one MCP sign-in are read.
const maxPersonSignIns = 50

// PersonSignInFilter selects one person's sign-ins under one MCP sign-in.
type PersonSignInFilter struct {
	OrganizationID string
	// ProjectID is the server's project; invalid for an organization gateway, which has none.
	ProjectID uuid.NullUUID
	IssuerID  uuid.UUID
	Subject   urn.SessionSubject
	// Resource is the server's resource indicator for a shared sign-in, empty for one that serves one server.
	Resource string
}

// PersonSignIn is one app's sign-in to Speakeasy for a server. It never carries the
// person or the session.
type PersonSignIn struct {
	// AppClientID is the app's registration, uuid.Nil when it is no longer known.
	AppClientID uuid.UUID
	// ResourceUnrecorded reports a sign-in that names no server, so it may be another server's on a shared sign-in.
	ResourceUnrecorded bool
	Lifetime           sessionlifetime.SignInLifetime
}

// PersonSignIns are one person's sign-ins, soonest deadline first.
type PersonSignIns struct {
	SignIns []PersonSignIn
	// Truncated reports more sign-ins than were read; the ones read have the soonest deadlines.
	Truncated bool
}

// ReadPersonSignIns returns when each of one person's apps must sign in to Speakeasy again.
func ReadPersonSignIns(ctx context.Context, db repo.DBTX, filter PersonSignInFilter, now time.Time) (PersonSignIns, error) {
	out := PersonSignIns{SignIns: nil, Truncated: false}
	if filter.OrganizationID == "" || filter.IssuerID == uuid.Nil || filter.Subject.IsZero() {
		return out, errors.New("a person's sign-ins need an organization, an MCP sign-in and a person")
	}
	rows, err := repo.New(db).ListPersonSignIns(ctx, repo.ListPersonSignInsParams{
		OrganizationID: filter.OrganizationID, ProjectID: filter.ProjectID, IssuerID: filter.IssuerID,
		SubjectUrn: filter.Subject, Resource: filter.Resource,
	})
	if err != nil {
		return out, fmt.Errorf("list person sign-ins: %w", err)
	}
	if len(rows) > maxPersonSignIns {
		rows, out.Truncated = rows[:maxPersonSignIns], true
	}
	for _, row := range rows {
		var timeout time.Duration
		if row.SessionInactivityTimeoutSeconds.Valid && row.SessionInactivityTimeoutSeconds.Int32 > 0 {
			timeout = time.Duration(row.SessionInactivityTimeoutSeconds.Int32) * time.Second
		}
		out.SignIns = append(out.SignIns, PersonSignIn{
			AppClientID:        row.UserSessionClientID.UUID,
			ResourceUnrecorded: row.ResourceUnrecorded,
			Lifetime: sessionlifetime.SignInLifetimeOf(sessionlifetime.SignIn{
				Refreshable:       row.Refreshable,
				RefreshExpiresAt:  row.RefreshExpiresAt.Time,
				ExpiresAt:         row.ExpiresAt.Time,
				InactivityTimeout: timeout,
				AbsoluteExpiresAt: instant(row.SessionAbsoluteExpiresAt),
			}, now),
		})
	}
	return out, nil
}

// PersonServiceConnectionFilter selects one person's connections to services, as the
// MCP sign-in of a server or gateway in a project reaches them.
type PersonServiceConnectionFilter struct {
	OrganizationID string
	ProjectID      uuid.UUID
	// IssuerID is the MCP sign-in of the server or gateway the person connects to.
	IssuerID uuid.UUID
	// GatewayID names the gateway when the connections are its members'.
	GatewayID uuid.NullUUID
	Subject   urn.SessionSubject
	// ServiceClientIDs are the service registrations the server, or the gateway's members,
	// offer now. Only these are read, so a grant left behind by a removed member or offer
	// never reads as one the person needs. Empty reads nothing.
	ServiceClientIDs []uuid.UUID
}

// PersonServiceConnection is one connection of a person to a service. It never carries the person or the session.
type PersonServiceConnection struct {
	ServiceClientID uuid.UUID
	Lifetime        sessionlifetime.Lifetime
	Reconnect       sessionlifetime.Reconnect
}

// ReadPersonServiceConnections returns how long each of one person's connections to the
// services keeps working. It reads the grants the Connections view reads, which applies
// the registration's maximum duration and a passed inactivity limit, and adds the
// registration's inactivity limit so a connection that ends when unused never reads as
// having no set end.
func ReadPersonServiceConnections(ctx context.Context, db usersessionsrepo.DBTX, filter PersonServiceConnectionFilter, now time.Time) ([]PersonServiceConnection, error) {
	if filter.OrganizationID == "" || filter.ProjectID == uuid.Nil || filter.IssuerID == uuid.Nil || filter.Subject.IsZero() {
		return nil, errors.New("a person's service connections need an organization, a project, an MCP sign-in and a person")
	}
	if len(filter.ServiceClientIDs) == 0 {
		return nil, nil
	}
	// The shared grant query trusts the project to be the organization's; check it here.
	belongs, err := repo.New(db).ProjectInOrganization(ctx, repo.ProjectInOrganizationParams{ProjectID: filter.ProjectID, OrganizationID: filter.OrganizationID})
	if err != nil {
		return nil, fmt.Errorf("check project organization: %w", err)
	}
	if !belongs {
		return nil, nil
	}
	rows, err := usersessionsrepo.New(db).ListRemoteSessionUpstreamsForSubjects(ctx, usersessionsrepo.ListRemoteSessionUpstreamsForSubjectsParams{
		SubjectUrns: []string{filter.Subject.String()}, IssuerIds: []uuid.UUID{filter.IssuerID},
		OrganizationID: filter.OrganizationID, ProjectIds: []uuid.UUID{filter.ProjectID},
		GatewayID: filter.GatewayID, GatewayInventory: false,
	})
	if err != nil {
		return nil, fmt.Errorf("list person service connections: %w", err)
	}
	rows = slices.DeleteFunc(rows, func(row usersessionsrepo.ListRemoteSessionUpstreamsForSubjectsRow) bool {
		return row.SubjectUrn != filter.Subject.String() || !slices.Contains(filter.ServiceClientIDs, row.RemoteSessionClientID)
	})
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.RemoteSessionClientID)
	}
	idle := map[uuid.UUID]time.Duration{}
	if len(ids) > 0 {
		limits, err := repo.New(db).ListRegistrationIdleLimits(ctx, repo.ListRegistrationIdleLimitsParams{Ids: ids, ProjectID: filter.ProjectID, OrganizationID: filter.OrganizationID})
		if err != nil {
			return nil, fmt.Errorf("list registration idle limits: %w", err)
		}
		for _, limit := range limits {
			// The runtime enforces at least an hour.
			idle[limit.ID] = max(time.Duration(limit.SessionInactivityTimeoutSeconds.Int32)*time.Second, time.Hour)
		}
	}
	out := make([]PersonServiceConnection, 0, len(rows))
	for _, row := range rows {
		connection := sessionlifetime.Connection{
			AccessExpiresAt:        instant(row.AccessExpiresAt),
			RefreshExpiresAt:       instant(row.RefreshExpiresAt),
			AuthorizationExpiresAt: instant(row.AuthorizationExpiresAt),
			HasRefreshToken:        row.HasRefreshToken,
			IdleLimit:              idle[row.RemoteSessionClientID],
		}
		out = append(out, PersonServiceConnection{
			ServiceClientID: row.RemoteSessionClientID,
			Lifetime:        sessionlifetime.Of(connection, now),
			Reconnect:       sessionlifetime.ReconnectOf(connection, now),
		})
	}
	return out, nil
}

func instant(t pgtype.Timestamptz) sessionlifetime.Instant {
	if t.Valid && t.InfinityModifier != pgtype.Finite {
		return sessionlifetime.Unreadable()
	}
	return sessionlifetime.Maybe(t.Time, t.Valid)
}
