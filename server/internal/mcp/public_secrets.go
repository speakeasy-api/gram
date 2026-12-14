package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	featurerepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	"github.com/speakeasy-api/gram/server/internal/publicsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
)

// refuseAnonymousStoredSecrets refuses a tool call or resource read that an
// anonymous caller makes on a public server when the call would use a stored
// secret and the organization blocks public servers that use stored secrets.
// "Anonymous" means any caller outside the server's organization. Callers
// from the organization, and private servers, are not affected.
//
// systemEnv is the system environment the call is about to run with: what
// LoadSystemEnv returned, after the server's variable settings dropped the
// values the call does not send. Judging that same value, rather than reading
// the environments a second time, means the check sees exactly the stored
// secrets the call would send, and an edit made while the call is in flight
// cannot slip one past it.
//
// The organization setting is read from the database, not from the shared
// feature cache (which lags by up to 15 minutes), so an administrator who
// turns the block on stops these calls at once. The cost is one indexed
// lookup per anonymous call that would use a stored secret.
func refuseAnonymousStoredSecrets(
	ctx context.Context,
	logger *slog.Logger,
	db featurerepo.DBTX,
	payload *mcpInputs,
	organizationID string,
	toolsetIsPublic *bool,
	systemEnv *toolconfig.CaseInsensitiveEnv,
) error {
	if payload.authenticated || payload.effectiveMCPPrivate(toolsetIsPublic) {
		return nil
	}
	err := publicsecrets.CheckAnonymousCall(ctx, db, organizationID, systemEnv.StoredSecretNames())
	if err == nil {
		return nil
	}

	// Name the server, so a refusal can be traced to the server it protects.
	logger = logger.With(
		attr.SlogOrganizationID(organizationID),
		attr.SlogProjectID(payload.projectID.String()),
		attr.SlogToolsetSlug(payload.toolset),
	)
	if serverID := payload.servingServerID(); serverID != nil {
		logger = logger.With(attr.SlogMcpServerID(serverID.String()))
	}
	if errors.Is(err, publicsecrets.ErrAnonymousCallBlocked) {
		logger.InfoContext(ctx, "refused anonymous call to a public MCP server that uses stored secrets")
	} else {
		logger.ErrorContext(ctx, "check public MCP server stored secrets", attr.SlogError(err))
	}
	return fmt.Errorf("check public server stored secrets: %w", err)
}

// refuseAnonymousRemoteCredentials refuses a request that an anonymous caller
// makes to a public server over a remote MCP server when the request would
// send a stored credential header upstream and the organization blocks public
// servers that use stored secrets. The caller decides that the server is
// public and the caller anonymous (outside the server's organization).
//
// headers are the configured headers the request sends: the built proxy's, or
// remotemcp.SentHeaders for the same inputs. upstreamToken reports a resolved
// upstream token, which replaces any configured Authorization header, so that
// header is not sent. Every request to a remote server carries its headers,
// listing included, so the refusal covers every method.
func refuseAnonymousRemoteCredentials(
	ctx context.Context,
	logger *slog.Logger,
	db featurerepo.DBTX,
	organizationID string,
	serverID uuid.UUID,
	headers []proxy.ConfiguredHeader,
	upstreamToken bool,
) error {
	err := publicsecrets.CheckAnonymousCall(ctx, db, organizationID, storedCredentialHeaderNames(headers, upstreamToken))
	if err == nil {
		return nil
	}

	logger = logger.With(attr.SlogOrganizationID(organizationID), attr.SlogMcpServerID(serverID.String()))
	if errors.Is(err, publicsecrets.ErrAnonymousCallBlocked) {
		logger.InfoContext(ctx, "refused anonymous call to a public MCP server that sends stored credentials")
	} else {
		logger.ErrorContext(ctx, "check public MCP server stored credentials", attr.SlogError(err))
	}
	return fmt.Errorf("check public server stored credentials: %w", err)
}

// storedCredentialHeaderNames returns the names of the configured headers that
// send a stored credential (publicsecrets.IsStoredCredentialHeader). With a
// resolved upstream token the configured Authorization is not sent, so it is
// left out.
func storedCredentialHeaderNames(headers []proxy.ConfiguredHeader, upstreamToken bool) []string {
	var names []string
	for _, header := range headers {
		// The proxy sends the token in place of any configured Authorization,
		// matching the name as it does (proxy.IsCredentialHeader).
		if upstreamToken && proxy.IsCredentialHeader(header.Name, false, false) {
			continue
		}
		if publicsecrets.IsStoredCredentialHeader(header.Name, header.IsSecret, header.StaticValue, header.ValueFromRequestHeader) {
			names = append(names, header.Name)
		}
	}
	return names
}

// callerInOrganization reports whether the caller presented a Speakeasy
// credential of the organization. Every other caller of a public server is
// anonymous to it.
func callerInOrganization(ctx context.Context, organizationID string) bool {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	return ok && authCtx != nil && authCtx.ActiveOrganizationID != "" && authCtx.ActiveOrganizationID == organizationID
}

// memberSecretsBlockedError is a gateway member refused because its
// organization blocks anonymous use of the stored secrets it would send. The
// gateway answers it as the member's failure, and keeps serving the others.
type memberSecretsBlockedError struct {
	*metaMemberError
}

func (e memberSecretsBlockedError) Unwrap() error { return e.metaMemberError }

// memberSecretsBlocked names the member in the refusal an anonymous gateway
// caller sees. Any other error is returned unchanged.
func memberSecretsBlocked(member metaMember, err error) error {
	if !errors.Is(err, publicsecrets.ErrAnonymousCallBlocked) {
		return err
	}
	return memberSecretsBlockedError{&metaMemberError{message: fmt.Sprintf(
		"server %q uses stored secrets, and its organization blocks anonymous use of them. "+
			"Sign in to the server's organization to use it, or ask the server's owner to remove the stored secrets", member.slug)}}
}
