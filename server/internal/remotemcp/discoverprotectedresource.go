package remotemcp

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	gen "github.com/speakeasy-api/gram/server/gen/remote_mcp"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/serveraccess"
	"github.com/speakeasy-api/gram/server/internal/oauth/protectedresource"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
)

// DiscoverProtectedResourceMetadata probes the upstream MCP server identified
// by payload.ID for an RFC 9728 protected-resource metadata document and
// returns either the parsed metadata or a typed unavailability reason.
// Probe failures (including 404 — the expected outcome for non-OAuth resource
// servers) are not errors at this layer; the handler always returns HTTP 200
// with available=false. Auth, validation, and failures to load the configured
// server are returned as errors. Recording the discovery outcome is best effort:
// a persistence failure is logged but does not change the diagnostic response.
func (s *Service) DiscoverProtectedResourceMetadata(ctx context.Context, payload *gen.DiscoverProtectedResourceMetadataPayload) (*gen.ProtectedResourceMetadataDiscovery, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	serverID, err := uuid.Parse(payload.RemoteMcpServerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote mcp server id").LogError(ctx, logger)
	}
	backendChecks, err := serveraccess.RemoteBackend(*authCtx.ProjectID, serverID).ManageChecks(ctx, s.db)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "check remote mcp server access").LogError(ctx, logger)
	}
	if err := s.authz.Require(ctx, backendChecks...); err != nil {
		return nil, err
	}

	server, err := repo.New(s.db).GetServerByID(ctx, repo.GetServerByIDParams{
		ID:        serverID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "remote mcp server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get remote mcp server").LogError(ctx, logger)
	}

	// The stored outcome is keyed by URL and read by every server proxying to
	// it, so only someone who manages all of them may replace it.
	record := s.managesEveryServerOnURL(ctx, logger, *authCtx.ProjectID, server.Url)

	doc, warnings, probeErr := wellknown.DiscoverProtectedResourceMetadata(ctx, s.policy, server.Url)
	if probeErr != nil {
		typed, ok := errors.AsType[*wellknown.ProtectedResourceDiscoveryError](probeErr)
		if !ok {
			// The helper always wraps in *ProtectedResourceDiscoveryError; an
			// untyped probe error is a programming bug, not a user-visible
			// upstream failure.
			return nil, oops.E(oops.CodeUnexpected, probeErr, "discover protected resource metadata").LogError(ctx, logger)
		}
		if record {
			if err := protectedresource.RecordFetchError(ctx, s.db, *authCtx.ProjectID, authCtx.ActiveOrganizationID, server.Url, typed); err != nil {
				logger.ErrorContext(ctx, "record protected resource fetch error", attr.SlogError(err))
			}
		}
		return &gen.ProtectedResourceMetadataDiscovery{
			Available: false,
			Metadata:  nil,
			Unavailable: &gen.ProtectedResourceMetadataUnavailable{
				Code:    typed.Code(),
				Message: typed.UserMessage(),
			},
			DiscoveryWarnings: []string{},
		}, nil
	}

	// Keep the diagnostic response even for invalid metadata, but record the
	// failed validation rather than refreshing the last successful fetch.
	if record {
		if err := protectedresource.Record(ctx, s.db, *authCtx.ProjectID, authCtx.ActiveOrganizationID, server.Url, doc); err != nil {
			logger.ErrorContext(ctx, "record protected resource", attr.SlogError(err))
		}
	}

	return &gen.ProtectedResourceMetadataDiscovery{
		Available: true,
		Metadata: &gen.ProtectedResourceMetadata{
			Resource:               conv.PtrEmpty(doc.Resource),
			AuthorizationServers:   doc.AuthorizationServers,
			ScopesSupported:        doc.ScopesSupported,
			BearerMethodsSupported: doc.BearerMethodsSupported,
			ResourceDocumentation:  conv.PtrEmpty(doc.ResourceDocumentation),
			ResourceName:           conv.PtrEmpty(doc.ResourceName),
			ResourcePolicyURI:      conv.PtrEmpty(doc.ResourcePolicyURI),
			ResourceTosURI:         conv.PtrEmpty(doc.ResourceTosURI),
		},
		Unavailable:       nil,
		DiscoveryWarnings: warnings,
	}, nil
}
