// Package publicsecrets enforces the organization setting that blocks public
// MCP servers from using stored secrets (DNO-1697).
//
// A public server lets anyone with its URL call its tools. Without the block,
// those anonymous calls run with the secrets stored for the server, so anyone
// could call the owner's APIs as the owner. A server over a toolset stores
// them in its environments; a server over a remote MCP server stores them as
// headers it sends upstream. The setting is the product feature
// public_secret_servers_blocked. It is on for
// organizations with no row for it (new organizations) and off only when an
// administrator turned it off; organizations that existed before the setting
// shipped were recorded as off.
//
// While the block is on:
//   - a server whose anonymous call path uses a stored secret cannot be made
//     public (CheckPublishable), and
//   - a server that is already public refuses anonymous tool calls and
//     resource reads that would use a stored secret (CheckAnonymousCall).
//
// Callers from the server's own organization are not affected.
//
// The publish check reads names and the is_secret flag only, without
// decrypting. The call check reads the names marked on the environment the
// call already loaded, or on the headers the remote call is about to send.
// Neither logs or returns a secret value.
package publicsecrets

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/environments"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	featurerepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

// DBTX is the database access every check needs. Both *pgxpool.Pool and
// pgx.Tx satisfy it.
type DBTX interface {
	featurerepo.DBTX
	toolsetsrepo.DBTX
	remotemcprepo.DBTX
}

// SettingName is how the setting is named to users in errors.
const SettingName = "Block public MCP servers that use stored secrets"

// Blocked reports whether the organization blocks public servers that use
// stored secrets. It reads the database directly, without the shared feature
// cache, so a change takes effect on the next request rather than after the
// cache expires.
func Blocked(ctx context.Context, db featurerepo.DBTX, organizationID string) (bool, error) {
	blocked, err := featurerepo.New(db).IsFeatureEnabled(ctx, featurerepo.IsFeatureEnabledParams{
		OrganizationID: organizationID,
		FeatureName:    string(productfeatures.FeaturePublicSecretServersBlocked),
	})
	if err != nil {
		return false, fmt.Errorf("read public secret server block: %w", err)
	}
	return blocked, nil
}

// ToolsetSecretNames returns the names of the stored secrets an anonymous call
// to the toolset could send. A call runs with the environment of its own
// source, the toolset's linked environment and the system-provided variables
// of the attached environment, so each source behind the toolset's tools and
// resources is resolved on its own, the way its calls are, and the results are
// combined. A stored secret the server's variable settings make every call
// drop is left out, as it is when a call runs. A toolset with no sources is
// judged on its toolset layers alone. The names are sorted and unique.
func ToolsetSecretNames(ctx context.Context, db DBTX, projectID uuid.UUID, toolsetID uuid.UUID) ([]string, error) {
	sources, err := toolsetSources(ctx, db, toolsetID)
	if err != nil {
		return nil, err
	}
	if len(sources) == 0 {
		sources = []environments.SystemSource{{Kind: "", Slug: ""}}
	}

	bySource, err := environments.LoadSystemEnvEntryNames(ctx, db, projectID, toolsetID, sources)
	if err != nil {
		return nil, fmt.Errorf("load toolset environment names: %w", err)
	}
	var names []string
	for _, entries := range bySource {
		names = append(names, environments.StoredSecretNames(entries)...)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// CheckPublishable refuses to make the toolset's server public when the
// organization blocks public servers that use stored secrets and the toolset
// uses at least one. Call it inside the transaction that writes the new
// visibility, after the caller has checked that the toolset belongs to
// projectID.
//
// The refusal does not name the secrets. Managing a server does not grant
// environment:read, so the names stay with the people who may read the
// project's environments.
func CheckPublishable(ctx context.Context, db DBTX, organizationID string, projectID uuid.UUID, toolsetID uuid.UUID) error {
	return checkPublishable(ctx, db, organizationID, "Remove the stored secrets from the server's environments", func() ([]string, error) {
		return ToolsetSecretNames(ctx, db, projectID, toolsetID)
	})
}

// CheckRemotePublishable refuses to make a server over the remote MCP server
// public when the organization blocks public servers that use stored secrets
// and the remote server sends at least one stored credential header. Call it
// inside the transaction that writes the new visibility, after the caller has
// checked that the remote server belongs to projectID. Like CheckPublishable,
// the refusal names no header.
func CheckRemotePublishable(ctx context.Context, db DBTX, organizationID string, projectID uuid.UUID, remoteMCPServerID uuid.UUID) error {
	return checkPublishable(ctx, db, organizationID, "Remove the stored credentials from the server's headers", func() ([]string, error) {
		return RemoteSecretNames(ctx, db, projectID, remoteMCPServerID)
	})
}

// checkPublishable refuses publishing when the organization blocks public
// servers that use stored secrets and secretNames finds any. fix tells the
// user how to clear them.
func checkPublishable(ctx context.Context, db DBTX, organizationID string, fix string, secretNames func() ([]string, error)) error {
	blocked, err := Blocked(ctx, db, organizationID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check public MCP server secret policy")
	}
	if !blocked {
		return nil
	}
	names, err := secretNames()
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check public MCP server secrets")
	}
	if len(names) == 0 {
		return nil
	}
	return oops.E(oops.CodeConflict, ErrNotPublishable,
		"this MCP server can't be made public: it uses stored secrets and your organization has %q turned on. "+
			"%s, or ask an organization admin to allow it in organization settings",
		SettingName, fix)
}

// RemoteSecretNames returns the names of the stored credential headers a call
// through the remote MCP server sends (IsStoredCredentialHeader). They are
// sorted and unique. It never decrypts a value and never returns one.
//
// It counts every stored credential header, including one that a caller's
// own sign-in would replace, since a caller without one gets the stored
// value.
func RemoteSecretNames(ctx context.Context, db DBTX, projectID uuid.UUID, remoteMCPServerID uuid.UUID) ([]string, error) {
	headers, err := remotemcprepo.New(db).ListServerHeaders(ctx, remotemcprepo.ListServerHeadersParams{
		RemoteMcpServerID: remoteMCPServerID,
		ProjectID:         projectID,
	})
	if err != nil {
		return nil, fmt.Errorf("list remote MCP server headers: %w", err)
	}
	var names []string
	for _, header := range headers {
		if IsStoredCredentialHeader(header.Name, header.IsSecret, header.Value.String, header.ValueFromRequestHeader.String) {
			names = append(names, header.Name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// IsStoredCredentialHeader reports whether a remote MCP server header sends a
// credential the organization stored: a fixed, non-empty value, not one copied
// from the caller's request, on a header stored as a secret or named
// Authorization. It is the rule the remote proxy uses to tell a credential an
// administrator set from the caller's own (proxy.IsCredentialHeader). An
// empty secret is stored as an empty string, so value is non-empty for every
// secret with a value, sealed or not.
func IsStoredCredentialHeader(name string, secret bool, value string, valueFromRequestHeader string) bool {
	return value != "" && valueFromRequestHeader == "" && proxy.IsCredentialHeader(name, secret, false)
}

// CheckAnonymousCall refuses an anonymous call to a public server when the
// call would use a stored secret and the organization blocks public servers
// that use stored secrets. storedSecretNames comes from the environment the
// call is about to run with (CaseInsensitiveEnv.StoredSecretNames), so the
// check judges exactly what the call would use. The refusal does not name the
// secrets, since the caller is anonymous.
func CheckAnonymousCall(ctx context.Context, db featurerepo.DBTX, organizationID string, storedSecretNames []string) error {
	if len(storedSecretNames) == 0 {
		return nil
	}
	blocked, err := Blocked(ctx, db, organizationID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check public MCP server secret policy")
	}
	if !blocked {
		return nil
	}
	return oops.E(oops.CodeForbidden, ErrAnonymousCallBlocked, "%s", ErrAnonymousCallBlocked.Error())
}

// ErrNotPublishable marks the refusal from CheckPublishable, so a caller that
// maps errors can pass it through unchanged.
var ErrNotPublishable = errors.New("public MCP server would use stored secrets")

// ErrAnonymousCallBlocked is the refusal an anonymous caller sees.
var ErrAnonymousCallBlocked = errors.New(
	"this public MCP server uses stored secrets, and its organization blocks anonymous use of them. " +
		"Sign in to the server's organization to use it, or ask the server's owner to remove the stored secrets")

// toolsetSources lists the distinct sources behind the tools and resources of
// the toolset's latest version.
func toolsetSources(ctx context.Context, db toolsetsrepo.DBTX, toolsetID uuid.UUID) ([]environments.SystemSource, error) {
	version, err := toolsetsrepo.New(db).GetLatestToolsetVersion(ctx, toolsetID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("get latest toolset version: %w", err)
	}

	sources := make([]environments.SystemSource, 0, len(version.ToolUrns)+len(version.ResourceUrns))
	for _, tool := range version.ToolUrns {
		sources = append(sources, environments.SystemSource{Kind: string(tool.Kind), Slug: tool.Source})
	}
	for _, resource := range version.ResourceUrns {
		sources = append(sources, environments.SystemSource{Kind: string(resource.Kind), Slug: resource.Source})
	}
	slices.SortFunc(sources, func(a, b environments.SystemSource) int {
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.Slug, b.Slug)
	})
	return slices.Compact(sources), nil
}
