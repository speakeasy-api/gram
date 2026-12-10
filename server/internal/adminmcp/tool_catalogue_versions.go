//nolint:exhaustruct_v5 // MCP SDK manifests intentionally use documented optional defaults.
package adminmcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/speakeasy-api/gram/server/internal/remotemcp"
)

const (
	maxCatalogueVersionInstalls = 200
	maxCatalogueVersionMove     = 50
	maxCatalogueText            = 256

	catalogueVersionMoveSideEffects = "Changes each server's URL to the target version's remote and records the target version. Sign-in clients registered for the old URL follow it, and the customer's audit log shows each change as a server update. Agents and clients keep using the same MCP server; their next connection reaches the new URL. As after a customer's own URL change, users who signed in through the old URL may need to sign in again when the URL changes, if their existing sign-in can't be used for the new URL."
)

var errCatalogueVersionsUnavailable = errors.New("catalogue version information is unavailable")

// catalogueVersionService is the remote MCP staff service.
type catalogueVersionService interface {
	ListVersionInstalls(ctx context.Context, query remotemcp.VersionInstallQuery) ([]remotemcp.VersionInstall, bool, error)
	PrepareVersionMove(ctx context.Context, entry, from, to string) (remotemcp.VersionMovePlan, error)
	ApplyVersionMoveTx(ctx context.Context, tx pgx.Tx, plan remotemcp.VersionMovePlan, target remotemcp.VersionMoveTarget) (*remotemcp.VersionMove, error)
}

// CatalogueVersionInput names one version of a code catalogue entry.
type CatalogueVersionInput struct {
	RegistrySpecifier string `json:"registry_specifier" jsonschema:"Exact catalogue entry name, such as com.example/mcp"`
	Version           string `json:"version" jsonschema:"Exact catalogue entry version, such as 1.0.0"`
	ToVersion         string `json:"to_version,omitempty" jsonschema:"Optional version to preview a move to: each install then shows the URL the move would select, or why the catalogue rules out a move. URL validation and the organization's admission policy are checked only when moving"`
	After             string `json:"after,omitempty" jsonschema:"Optional next_after from the previous page"`
	Limit             int    `json:"limit,omitempty" jsonschema:"Installs to return, 1 to 200 (default 100)"`
}

// CatalogueVersionInstall is one server on the version.
type CatalogueVersionInstall struct {
	OrganizationID string `json:"organization_id"`
	ProjectID      string `json:"project_id"`
	ServerID       string `json:"server_id"`
	// Recorded is false when the server predates version tracking and only
	// its URL matches.
	Recorded   bool   `json:"recorded"`
	RemoteType string `json:"remote_type"`
	URL        string `json:"url"`
	TargetURL  string `json:"target_url,omitempty"`
	Refusal    string `json:"refusal,omitempty"`
}

// CatalogueVersionInstalls lists servers on one entry version.
type CatalogueVersionInstalls struct {
	Installs []CatalogueVersionInstall `json:"installs"`
	// NextAfter is set when more installs exist; pass it as after.
	NextAfter string `json:"next_after,omitempty"`
}

func validCatalogueText(values ...string) bool {
	for _, v := range values {
		if v == "" || len(v) > maxCatalogueText || strings.ContainsAny(v, " \t\r\n") {
			return false
		}
	}
	return true
}

func registerCatalogueVersionTools(server *mcp.Server, versions catalogueVersionService) {
	if versions == nil {
		return
	}
	mcp.AddTool(server, &mcp.Tool{
		Name: "list_catalogue_version_installs", Title: "List Catalogue Version Installs",
		Description: "List, across organizations, the remote MCP servers installed from one version of a code catalogue entry: servers that recorded the version, and older servers whose URL no other entry version lists. Returns exact organization, project and server IDs and each server's URL for move_catalogue_version_installs. With to_version, also shows the URL a move would select for each server, or why the catalogue rules out a move; URL validation and the organization's admission policy are checked only by the move itself. Pages with after and next_after. Changes nothing.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input CatalogueVersionInput) (*mcp.CallToolResult, CatalogueVersionInstalls, error) {
		out := CatalogueVersionInstalls{Installs: []CatalogueVersionInstall{}}
		if !verifiedStaff(ctx) {
			return nil, out, errCatalogueVersionsUnavailable
		}
		if !validCatalogueText(input.RegistrySpecifier, input.Version) || input.Limit < 0 || input.Limit > maxCatalogueVersionInstalls {
			return nil, out, errors.New("provide an exact registry_specifier and version, and a limit from 1 to 200")
		}
		if input.ToVersion != "" && !validCatalogueText(input.ToVersion) {
			return nil, out, errors.New("to_version must be an exact catalogue entry version")
		}
		after := uuid.Nil
		if input.After != "" {
			parsed, err := uuid.Parse(input.After)
			if err != nil {
				return nil, out, errors.New("after must be next_after from the previous page")
			}
			after = parsed
		}
		limit := input.Limit
		if limit == 0 {
			limit = 100
		}
		installs, more, err := versions.ListVersionInstalls(ctx, remotemcp.VersionInstallQuery{
			Entry: input.RegistrySpecifier, Version: input.Version, ToVersion: input.ToVersion, After: after, Limit: limit,
		})
		if err != nil {
			return nil, out, fmt.Errorf("list catalogue version installs: %w", err)
		}
		for _, install := range installs {
			out.Installs = append(out.Installs, CatalogueVersionInstall{
				OrganizationID: install.OrganizationID, ProjectID: install.ProjectID.String(), ServerID: install.ServerID.String(),
				Recorded: install.Recorded, RemoteType: install.RemoteType,
				URL: install.URL, TargetURL: install.TargetURL, Refusal: install.Refusal,
			})
		}
		if more && len(installs) > 0 {
			out.NextAfter = installs[len(installs)-1].ServerID.String()
		}
		return nil, out, nil
	})
}

// MoveCatalogueVersionInstallsInput is one exact move.
type MoveCatalogueVersionInstallsInput struct {
	OrganizationID    string   `json:"organization_id" jsonschema:"Exact canonical organization ID from list_catalogue_version_installs, not a slug"`
	ProjectID         string   `json:"project_id" jsonschema:"Exact project ID from list_catalogue_version_installs"`
	RegistrySpecifier string   `json:"registry_specifier" jsonschema:"Exact catalogue entry name"`
	FromVersion       string   `json:"from_version" jsonschema:"Version the servers are on now"`
	ToVersion         string   `json:"to_version" jsonschema:"Version to move them to"`
	ServerIDs         []string `json:"server_ids" jsonschema:"Exact server IDs from list_catalogue_version_installs, all in this project, 1 to 50"`
}

// MovedCatalogueServer is one server's before and after state.
type MovedCatalogueServer struct {
	ServerID      string `json:"server_id"`
	Moved         bool   `json:"moved"`
	BeforeURL     string `json:"before_url"`
	AfterURL      string `json:"after_url"`
	BeforeVersion string `json:"before_version,omitempty"`
	AfterVersion  string `json:"after_version"`
}

type catalogueVersionMoveReceipt struct {
	OrganizationID    string                 `json:"organization_id"`
	ProjectID         string                 `json:"project_id"`
	RegistrySpecifier string                 `json:"registry_specifier"`
	FromVersion       string                 `json:"from_version"`
	ToVersion         string                 `json:"to_version"`
	Servers           []MovedCatalogueServer `json:"servers"`
	SideEffects       string                 `json:"side_effects"`
}

// catalogueVersionMoveWriter moves servers between catalogue versions. A
// server already on the target version is reported unchanged, so repeating a
// move is safe.
type catalogueVersionMoveWriter struct {
	runner   *writeRunner
	versions catalogueVersionService
	writes   WriteConfig
}

func (w *catalogueVersionMoveWriter) apply(ctx context.Context, input MoveCatalogueVersionInstallsInput) (catalogueVersionMoveReceipt, error) {
	authority, err := requireWriteAuthority(ctx, w.writes, OperationMoveCatalogueVersionInstalls)
	if err != nil {
		return catalogueVersionMoveReceipt{}, err
	}
	if err := checkWriteTarget(input.OrganizationID); err != nil {
		return catalogueVersionMoveReceipt{}, err
	}
	projectID, err := parseExactProjectID(input.ProjectID)
	if err != nil {
		return catalogueVersionMoveReceipt{}, err
	}
	if !validCatalogueText(input.RegistrySpecifier, input.FromVersion, input.ToVersion) {
		return catalogueVersionMoveReceipt{}, errors.New("provide an exact registry_specifier, from_version and to_version")
	}
	if len(input.ServerIDs) == 0 || len(input.ServerIDs) > maxCatalogueVersionMove {
		return catalogueVersionMoveReceipt{}, errors.New("provide 1 to 50 exact server IDs")
	}
	serverIDs := make([]uuid.UUID, 0, len(input.ServerIDs))
	for _, raw := range input.ServerIDs {
		id, err := uuid.Parse(raw)
		if err != nil {
			return catalogueVersionMoveReceipt{}, errors.New("server_ids must be exact server UUIDs from list_catalogue_version_installs")
		}
		if !containsUUID(serverIDs, id) {
			serverIDs = append(serverIDs, id)
		}
	}

	var move *remotemcp.VersionMove
	staffCtx, actor, displayName := staffMutation(ctx, authority)
	target := writeTarget{OrganizationID: input.OrganizationID, ResourceKind: "project", ResourceID: projectID.String()}
	receipt, err := runCheckedWrite(ctx, w.runner, authority, target,
		func(ctx context.Context) (remotemcp.VersionMovePlan, error) {
			return w.versions.PrepareVersionMove(ctx, input.RegistrySpecifier, input.FromVersion, input.ToVersion)
		},
		func(ctx context.Context, tx pgx.Tx, plan remotemcp.VersionMovePlan) (catalogueVersionMoveReceipt, error) {
			ctx, _, _ = staffMutation(ctx, authority)
			applied, err := w.versions.ApplyVersionMoveTx(ctx, tx, plan, remotemcp.VersionMoveTarget{
				OrganizationID: input.OrganizationID, ProjectID: projectID, ServerIDs: serverIDs,
				Actor: actor, ActorDisplayName: displayName,
			})
			switch {
			case errors.Is(err, remotemcp.ErrNotOnVersion):
				return catalogueVersionMoveReceipt{}, fmt.Errorf("%w: %w", ErrStaleState, err)
			case err != nil:
				return catalogueVersionMoveReceipt{}, fmt.Errorf("move catalogue version installs: %w", err)
			}
			move = applied
			out := catalogueVersionMoveReceipt{
				OrganizationID: input.OrganizationID, ProjectID: projectID.String(), RegistrySpecifier: input.RegistrySpecifier,
				FromVersion: input.FromVersion, ToVersion: input.ToVersion, Servers: make([]MovedCatalogueServer, 0, len(applied.Servers)),
				SideEffects: catalogueVersionMoveSideEffects,
			}
			for _, s := range applied.Servers {
				out.Servers = append(out.Servers, MovedCatalogueServer{
					ServerID: s.ServerID.String(), Moved: s.Moved, BeforeURL: s.BeforeURL, AfterURL: s.AfterURL,
					BeforeVersion: s.BeforeVersion, AfterVersion: s.AfterVersion,
				})
			}
			return out, nil
		})
	if err != nil {
		return catalogueVersionMoveReceipt{}, err
	}
	// The sign-in display re-probe runs after commit, as after a customer's
	// own URL change, and is attributed to the Admin MCP like the move.
	move.RefreshAfterCommit(context.WithoutCancel(staffCtx))
	return receipt, nil
}

func containsUUID(ids []uuid.UUID, id uuid.UUID) bool {
	return slices.Contains(ids, id)
}

func (w *catalogueVersionMoveWriter) register(server *mcp.Server) {
	addWriteTool(server, &mcp.Tool{Name: string(OperationMoveCatalogueVersionInstalls), Title: "Move Catalogue Version Installs", Description: "Move exact remote MCP servers in one project of one exact organization from one version of a code catalogue entry to another, for when a provider retires an endpoint. " + catalogueVersionMoveSideEffects + " Refused when the versions' sign-in settings differ (those installs need reinstalling), when the target URL is templated, when the organization's admission policy would refuse the new URL, when a server is on neither version, or when a server's endpoint can't be chosen safely (its transport differs from the catalogue's, the target has several remotes of that transport, or the remote's headers change). Servers already on the target version are reported with moved false. Read list_catalogue_version_installs with to_version first to see each server's current and new URL."}, w.apply)
}
