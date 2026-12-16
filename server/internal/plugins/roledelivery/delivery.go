// Package roledelivery applies event-scoped role access changes to plugin contents.
// It never reconciles contents during publication or records separate ownership.
//
// Only plugins with auto_add_servers_enabled take part. For any other plugin,
// role and audience changes neither add nor remove servers; admins manage its
// server list by hand.
package roledelivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/speakeasy-api/gram/server/internal/authz"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// Snapshot captures effective-grant inputs before the caller changes a role.
func Snapshot(ctx context.Context, tx pgx.Tx, organizationID, roleURN string) ([]authz.Grant, error) {
	p, err := urn.ParsePrincipal(roleURN)
	if err != nil {
		return nil, fmt.Errorf("parse role principal: %w", err)
	}
	grants, err := authz.LoadGrants(ctx, tx, organizationID, []urn.Principal{p})
	if err != nil {
		return nil, fmt.Errorf("load role delivery grants: %w", err)
	}
	return grants, nil
}

type server = pluginsrepo.ListRoleDeliveryServersRow

func servers(ctx context.Context, tx pgx.Tx, org string, projectID uuid.UUID) ([]server, error) {
	candidates, err := pluginsrepo.New(tx).ListRoleDeliveryServers(ctx, pluginsrepo.ListRoleDeliveryServersParams{OrganizationID: org, ProjectID: projectID})
	if err != nil {
		return nil, fmt.Errorf("list role delivery server candidates: %w", err)
	}
	for i := range candidates {
		s := &candidates[i]
		// Keep the row for removals; only automatic additions use eligibility.
		if HasPlatformTool(s.ToolUrns) {
			s.Eligible = false
		}
	}
	return candidates, nil
}

// allowed reports whether grants deliver s. Only connect (or root) grants
// deliver, matching the endpoint, where mcp:read and mcp:write do not satisfy
// mcp:connect.
func allowed(grants []authz.Grant, s server) (bool, error) {
	allowed, err := authz.GrantsAuthorize(grants, authz.MCPServer(authz.MCPServerIDOf(s.ResourceID), authz.ProjectIDOf(s.ProjectID)).Connect())
	if err != nil {
		return false, fmt.Errorf("evaluate role delivery Use access: %w", err)
	}
	return allowed, nil
}

// IsRole reports whether an audience principal is a role, the only audience
// kind that delivers servers.
func IsRole(principal string) bool {
	return strings.HasPrefix(principal, "role:organization:") || strings.HasPrefix(principal, "role:global:")
}

func roleGrants(ctx context.Context, tx pgx.Tx, org string, roles []string) (map[string][]authz.Grant, error) {
	result := make(map[string][]authz.Grant)
	for _, role := range roles {
		if !IsRole(role) {
			continue
		}
		grants, err := Snapshot(ctx, tx, org, role)
		if err != nil {
			return nil, err
		}
		result[role] = grants
	}
	return result, nil
}

func supplied(grants map[string][]authz.Grant, s server) (bool, error) {
	for _, g := range grants {
		yes, err := allowed(g, s)
		if err != nil {
			return false, err
		}
		if yes {
			return true, nil
		}
	}
	return false, nil
}

func apply(ctx context.Context, tx pgx.Tx, org string, pluginID uuid.UUID, s server, add, preserveRemoval bool, guard *admission.Guard) (bool, error) {
	if !add {
		memberships, err := pluginsrepo.New(tx).ListPluginServers(ctx, pluginID)
		if err != nil {
			return false, fmt.Errorf("list plugin memberships for role removal: %w", err)
		}
		changed := false
		for _, membership := range memberships {
			if !membership.McpServerID.Valid || membership.McpServerID.UUID != s.ID {
				continue
			}
			removed, err := pluginsrepo.New(tx).RemovePluginServer(ctx, pluginsrepo.RemovePluginServerParams{ID: membership.ID, PluginID: pluginID})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return false, fmt.Errorf("remove role-delivered membership: %w", err)
			}
			if err := auditChange(ctx, tx, org, s.ProjectID, pluginID, removed, false); err != nil {
				return false, err
			}
			changed = true
		}
		return changed, nil
	}
	if !s.Eligible {
		return false, nil
	}
	exists, err := pluginsrepo.New(tx).HasRoleDeliveryMembership(ctx, pluginsrepo.HasRoleDeliveryMembershipParams{PluginID: pluginID, OrganizationID: org, ProjectID: s.ProjectID, McpServerID: uuid.NullUUID{UUID: s.ID, Valid: true}, LegacyToolsetID: s.LegacyToolsetID, PreserveRemoval: preserveRemoval})
	if err != nil {
		return false, fmt.Errorf("check existing role delivery membership: %w", err)
	}
	if exists {
		return false, nil
	}
	// CheckAttachment applies only to provenance-bound remotes; other
	// backends pass untouched. For those remotes it fails closed: it refuses
	// when the project's Shadow MCP policy does not permit the audience, and
	// also when provenance or the policy cannot be evaluated.
	if err := checkAttachment(ctx, tx, guard, org, s.ProjectID, pluginID, s.ID); err != nil {
		return false, err
	}
	// Choose an unused display name from the current inventory, including when
	// another entry already occupies the stable backend suffix.
	memberships, err := pluginsrepo.New(tx).ListPluginServers(ctx, pluginID)
	if err != nil {
		return false, fmt.Errorf("list role delivery display names: %w", err)
	}
	names := make(map[string]bool, len(memberships))
	for _, membership := range memberships {
		names[membership.DisplayName] = true
	}
	name := s.Name
	if names[name] {
		base := s.Name + " (" + s.ID.String() + ")"
		name = base
		for suffix := 2; names[name]; suffix++ {
			name = fmt.Sprintf("%s %d", base, suffix)
		}
	}
	params := pluginsrepo.AddPluginServerParams{PluginID: pluginID, DisplayName: name, Policy: "required", SortOrder: 0, McpServerID: uuid.NullUUID{UUID: s.ID, Valid: true}}
	added, err := pluginsrepo.New(tx).AddPluginServer(ctx, params)
	if err != nil {
		return false, fmt.Errorf("add role-delivered membership: %w", err)
	}
	if err := auditChange(ctx, tx, org, s.ProjectID, pluginID, added, true); err != nil {
		return false, err
	}
	return true, nil
}

// AudienceChanged applies only newly added/removed role audiences. Replacing an
// unchanged audience is a no-op even when an administrator removed contents.
// Callers skip it for plugins without auto_add_servers_enabled.
func AudienceChanged(ctx context.Context, tx pgx.Tx, org string, projectID, pluginID uuid.UUID, before, after []string, guard *admission.Guard) (bool, error) {
	old, err := roleGrants(ctx, tx, org, before)
	if err != nil {
		return false, err
	}
	next, err := roleGrants(ctx, tx, org, after)
	if err != nil {
		return false, err
	}
	added, removed := map[string][]authz.Grant{}, map[string][]authz.Grant{}
	for r, g := range next {
		if _, ok := old[r]; !ok {
			added[r] = g
		}
	}
	for r, g := range old {
		if _, ok := next[r]; !ok {
			removed[r] = g
		}
	}
	if len(added) == 0 && len(removed) == 0 {
		return false, nil
	}
	candidates, err := servers(ctx, tx, org, projectID)
	if err != nil {
		return false, err
	}
	changed := false
	for _, s := range candidates {
		add, err := supplied(added, s)
		if err != nil {
			return false, err
		}
		remove, err := supplied(removed, s)
		if err != nil {
			return false, err
		}
		survives, err := supplied(next, s)
		if err != nil {
			return false, err
		}
		if !add && (!remove || survives) {
			continue
		}
		did, err := apply(ctx, tx, org, pluginID, s, add, false, guard)
		if err != nil {
			return false, err
		}
		changed = changed || did
	}
	return changed, nil
}

// Populate is bounded setup/backfill, not an ongoing reconciliation. Deleted
// membership history is respected here but not by a later explicit assignment.
// Callers run it only for plugins with auto_add_servers_enabled: role setup,
// and turning the setting on.
func Populate(ctx context.Context, tx pgx.Tx, org string, projectID, pluginID uuid.UUID, role string, guard *admission.Guard) (bool, error) {
	grants, err := Snapshot(ctx, tx, org, role)
	if err != nil {
		return false, err
	}
	candidates, err := servers(ctx, tx, org, projectID)
	if err != nil {
		return false, err
	}
	changed := false
	for _, s := range candidates {
		yes, err := allowed(grants, s)
		if err != nil {
			return false, err
		}
		if !yes {
			continue
		}
		did, err := apply(ctx, tx, org, pluginID, s, true, true, guard)
		if err != nil {
			return false, err
		}
		changed = changed || did
	}
	return changed, nil
}

// RoleChanged applies a single role's effective Use delta to existing audiences
// of plugins with auto_add_servers_enabled.
// It does not create plugins or restore admin removals on unchanged replay.
// New applicable grants can restore contents; revocation requires losing
// effective Use. Returned projects need publication.
func RoleChanged(ctx context.Context, tx pgx.Tx, org, role string, before []authz.Grant, guard *admission.Guard) ([]uuid.UUID, error) {
	return RolesChanged(ctx, tx, org, map[string][]authz.Grant{role: before}, guard)
}

// RolesChanged evaluates a replacement as one write. Before delivering any
// role, capture the persisted changes for every role that the write touched.
// Multi-role callers must first lock the union of delivery projects in order.
func RolesChanged(ctx context.Context, tx pgx.Tx, org string, before map[string][]authz.Grant, guard *admission.Guard) ([]uuid.UUID, error) {
	roles := slices.Sorted(maps.Keys(before))
	changes := make(map[string]grantChange, len(roles))
	for _, role := range roles {
		after, err := Snapshot(ctx, tx, org, role)
		if err != nil {
			return nil, err
		}
		changes[role] = newGrantChange(before[role], after)
	}
	// Several changed roles can target the same plugin. Evaluate it once,
	// with the complete set of roles receiving Use in this write.
	var targets []pluginsrepo.ListRoleDeliveryPluginsRow
	seen := make(map[uuid.UUID]bool)
	for _, role := range roles {
		plugins, err := pluginsrepo.New(tx).ListRoleDeliveryPlugins(ctx, pluginsrepo.ListRoleDeliveryPluginsParams{OrganizationID: org, PrincipalUrn: role})
		if err != nil {
			return nil, fmt.Errorf("list matching role plugins: %w", err)
		}
		for _, plugin := range plugins {
			if !seen[plugin.ID] {
				seen[plugin.ID] = true
				targets = append(targets, plugin)
			}
		}
	}
	return applyRoleChanges(ctx, tx, org, targets, changes, guard)
}

type grantChange struct {
	before, after, fresh []authz.Grant
}

func newGrantChange(before, after []authz.Grant) grantChange {
	fresh := make([]authz.Grant, 0)
	for _, candidate := range after {
		found := slices.ContainsFunc(before, func(old authz.Grant) bool {
			return old.PrincipalUrn == candidate.PrincipalUrn && old.Scope == candidate.Scope && maps.Equal(old.Selector, candidate.Selector)
		})
		if !found {
			fresh = append(fresh, candidate)
		}
	}
	return grantChange{before: before, after: after, fresh: fresh}
}

// delivery returns whether to add or remove the server. An applicable new
// grant can restore a manual removal, but a replay or a blocked grant cannot.
func (change grantChange) delivery(s server) (add, remove bool, err error) {
	was, err := allowed(change.before, s)
	if err != nil {
		return false, false, err
	}
	now, err := allowed(change.after, s)
	if err != nil {
		return false, false, err
	}
	if !now {
		return false, was, nil
	}
	if !was {
		return true, false, nil
	}
	fresh, err := allowed(change.fresh, s)
	return fresh, false, err
}

func applyRoleChanges(ctx context.Context, tx pgx.Tx, org string, targets []pluginsrepo.ListRoleDeliveryPluginsRow, changes map[string]grantChange, guard *admission.Guard) ([]uuid.UUID, error) {
	changed := []uuid.UUID{}
	// Match audience/content writers: admission lock, then exact plugin row.
	lockedProjects := map[uuid.UUID]bool{}
	for _, p := range targets {
		if !lockedProjects[p.ProjectID] {
			if err := admission.LockProject(ctx, tx, p.ProjectID); err != nil {
				return nil, fmt.Errorf("lock role delivery project admission: %w", err)
			}
			lockedProjects[p.ProjectID] = true
		}
	}
	for _, p := range targets {
		_, err := pluginsrepo.New(tx).LockRoleDeliveryPlugin(ctx, pluginsrepo.LockRoleDeliveryPluginParams{PluginID: p.ID, OrganizationID: org, ProjectID: p.ProjectID})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("lock role delivery plugin: %w", err)
		}
		assignments, err := pluginsrepo.New(tx).ListPluginAssignments(ctx, pluginsrepo.ListPluginAssignmentsParams{PluginID: p.ID, OrganizationID: org, ProjectID: p.ProjectID})
		if err != nil {
			return nil, fmt.Errorf("list role delivery audiences: %w", err)
		}
		roles := make([]string, 0, len(assignments))
		var touchedRoles []string
		for _, assignment := range assignments {
			roles = append(roles, assignment.PrincipalUrn)
			if _, ok := changes[assignment.PrincipalUrn]; ok {
				touchedRoles = append(touchedRoles, assignment.PrincipalUrn)
			}
		}
		if len(touchedRoles) == 0 {
			continue
		}
		remaining, err := roleGrants(ctx, tx, org, roles)
		if err != nil {
			return nil, err
		}
		candidates, err := servers(ctx, tx, org, p.ProjectID)
		if err != nil {
			return nil, err
		}
		for _, s := range candidates {
			var granted []string
			lostUse := false
			for _, role := range touchedRoles {
				add, remove, err := changes[role].delivery(s)
				if err != nil {
					return nil, err
				}
				if add {
					granted = append(granted, role)
				}
				lostUse = lostUse || remove
			}
			if len(granted) == 0 {
				if !lostUse {
					continue
				}
				survives, err := supplied(remaining, s)
				if err != nil {
					return nil, err
				}
				if survives {
					continue
				}
			}
			did, err := apply(ctx, tx, org, p.ID, s, len(granted) > 0, false, guard.ForRoleGrants(granted...))
			if err != nil {
				return nil, fmt.Errorf("apply role server delivery: %w", err)
			}
			if did && !slices.Contains(changed, p.ProjectID) {
				changed = append(changed, p.ProjectID)
			}
		}
	}
	return changed, nil
}
