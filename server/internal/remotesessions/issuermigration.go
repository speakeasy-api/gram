package remotesessions

import (
	"bytes"
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/issuerurl"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

// Issuer migration (AIS-290) consolidates two remote_session_issuers that
// describe the same outbound authorization server. It re-points every active
// remote_session_client off the source issuer and onto the target, then
// soft-deletes the source.
//
// No user re-authenticates, because the operation is a foreign-key re-point
// rather than a copy of any credential:
//
//   - remote_session_clients is the only table with a foreign key to
//     remote_session_issuers, and remote_sessions reference the client, so a
//     client's sessions and its user_session_issuer bindings travel with it.
//   - Tokens are encrypted under one global key, not a per-issuer key, so the
//     stored ciphertext stays decryptable.
//   - client_id/client_secret belong to the upstream URL, not to Speakeasy's issuer
//     row, so refresh tokens stay bound to an unchanged client_id.
//
// Ordering inside the transaction is load-bearing: re-point before
// soft-deleting the source, because the runtime resolution query filters
// `i.deleted IS FALSE` and would stop resolving any client still pointing at a
// tombstoned issuer.

// issuerScope ranks an issuer by the breadth of the tenancy it serves. A
// migration may only move clients onto an issuer that is at least as broad as
// the one they leave, so a client never loses visibility of its issuer.
type issuerScope int

const (
	// issuerScopeProject is a project-specific issuer (project_id set), visible
	// only to that project.
	issuerScopeProject issuerScope = iota
	// issuerScopeOrganization is an organization-level issuer (project_id NULL,
	// organization_id set), inherited by every project in the organization.
	issuerScopeOrganization
	// issuerScopeGlobal is a platform-level issuer (both NULL), visible to every
	// organization. Only the platform-admin migrate surface may name one: the
	// org-admin surface loads both ends through org-scoped queries, so a global
	// issuer is not addressable there at all.
	issuerScopeGlobal
)

func scopeOf(issuer repo.RemoteSessionIssuer) issuerScope {
	return scopeOfTenancy(issuer.ProjectID, issuer.OrganizationID)
}

// scopeOfTenancy ranks a row from its two tenancy columns alone, for callers
// holding a narrow projection rather than a whole issuer record. scopeOf is the
// form to reach for when a full record is in hand; both must agree, so the
// ladder is defined once, here.
func scopeOfTenancy(projectID uuid.NullUUID, organizationID pgtype.Text) issuerScope {
	switch {
	case projectID.Valid:
		return issuerScopeProject
	case organizationID.Valid:
		return issuerScopeOrganization
	default:
		return issuerScopeGlobal
	}
}

func (s issuerScope) String() string {
	switch s {
	case issuerScopeProject:
		return "project-specific"
	case issuerScopeOrganization:
		return "organization-level"
	case issuerScopeGlobal:
		return "platform-level"
	default:
		return "unknown"
	}
}

// migrationScopeError reports a source/target pair the scope ladder forbids. The
// handler maps it to a 400: the request names two real issuers, but no
// migration between them is defined.
type migrationScopeError struct{ reason string }

func (e migrationScopeError) Error() string { return e.reason }

// validateMigrationScope enforces the tenancy ladder: a migration may move
// "upward" to a broader scope (project to organization, project or organization
// to platform) or "sideways" within the same tenant (project to the same
// project, organization to the same organization). It may never move downward
// into a narrower scope, nor sideways across tenants.
//
// Cross-tenant migration is forbidden outright. Moving downward is forbidden
// because the runtime resolution query joins the issuer only for endpoint
// metadata and never filters on the issuer's own project_id: re-pointing a
// project A client onto a project B issuer would keep resolving at runtime while
// listing that client under another project's issuer in the org-admin UI.
func validateMigrationScope(source, target repo.RemoteSessionIssuer) error {
	sourceScope, targetScope := scopeOf(source), scopeOf(target)

	if targetScope < sourceScope {
		return migrationScopeError{fmt.Sprintf(
			"cannot migrate a %s issuer onto a %s issuer: the target must be at least as broad as the source",
			sourceScope, targetScope,
		)}
	}

	if sourceScope != targetScope {
		// Moving upward. The broader target must still contain the source's
		// tenant: an organization-level target has to belong to the source's
		// organization. A platform-level target belongs to no tenant and
		// contains every one of them, so there is nothing further to check.
		if targetScope == issuerScopeOrganization && source.OrganizationID.String != target.OrganizationID.String {
			return migrationScopeError{"cannot migrate an issuer into another organization"}
		}
		return nil
	}

	// Moving sideways. Both issuers must name the same tenant.
	switch sourceScope {
	case issuerScopeProject:
		if source.ProjectID.UUID != target.ProjectID.UUID {
			return migrationScopeError{"cannot migrate an issuer into another project; move it to the target project first, or migrate onto an organization-level issuer"}
		}
		if source.OrganizationID.String != target.OrganizationID.String {
			return migrationScopeError{"cannot migrate an issuer into another organization"}
		}
	case issuerScopeOrganization:
		if source.OrganizationID.String != target.OrganizationID.String {
			return migrationScopeError{"cannot migrate an issuer into another organization"}
		}
	case issuerScopeGlobal:
		// Two platform-level issuers share the single platform tenant.
	}

	return nil
}

// issuerFieldMismatch is one issuer field whose value differs between the source
// and the target of a consolidation, carrying both sides' values so an
// administrator can see what they are accepting rather than only which field
// disagrees.
//
// Scalar and list values are carried in separate pairs rather than collapsed
// into one, because a scalar's absence is load-bearing: pgTextEqual treats a set
// value and an unset one as a mismatch, so "the target declares no token
// endpoint" has to stay distinguishable from "the target declares an empty one".
// A single string-slice pair could not express that difference.
type issuerFieldMismatch struct {
	// field names the differing issuer field in its wire spelling: issuer,
	// token_endpoint, authorization_endpoint, oidc, passthrough,
	// scopes_supported, static_headers, or tunneled_mcp_server_id.
	field string

	// sourceValue is the source issuer's value for a scalar field. Nil when the
	// source leaves the field unset, and nil for a list-valued field.
	sourceValue *string

	// targetValue is the target issuer's value for a scalar field. Nil when the
	// target leaves the field unset, and nil for a list-valued field.
	targetValue *string

	// sourceValues holds the source issuer's entries for a list-valued field.
	// Nil for a scalar field.
	sourceValues []string

	// targetValues holds the target issuer's entries for a list-valued field.
	// Nil for a scalar field.
	targetValues []string
}

// mismatchFieldNames reduces a mismatch set to its field names, for the error
// messages that say what disagrees without room to show the values.
func mismatchFieldNames(mismatches []issuerFieldMismatch) []string {
	names := make([]string, 0, len(mismatches))
	for _, mismatch := range mismatches {
		names = append(names, mismatch.field)
	}

	return names
}

// textFieldMismatch describes a nullable text column's divergence, keeping the
// NULL-versus-empty distinction that pgTextEqual compares on.
func textFieldMismatch(field string, source, target pgtype.Text) issuerFieldMismatch {
	return issuerFieldMismatch{
		field:        field,
		sourceValue:  conv.FromPGText[string](source),
		targetValue:  conv.FromPGText[string](target),
		sourceValues: nil,
		targetValues: nil,
	}
}

// boolFieldMismatch describes a boolean column's divergence. Both sides are
// always set, so neither value is ever nil.
func boolFieldMismatch(field string, source, target bool) issuerFieldMismatch {
	sourceValue, targetValue := strconv.FormatBool(source), strconv.FormatBool(target)

	return issuerFieldMismatch{
		field:        field,
		sourceValue:  &sourceValue,
		targetValue:  &targetValue,
		sourceValues: nil,
		targetValues: nil,
	}
}

// uuidFieldMismatch describes a nullable UUID reference's divergence. An unset
// reference stays nil so it remains distinguishable from any set value.
func uuidFieldMismatch(field string, source, target uuid.NullUUID) issuerFieldMismatch {
	var sourceValue, targetValue *string
	if source.Valid {
		v := source.UUID.String()
		sourceValue = &v
	}
	if target.Valid {
		v := target.UUID.String()
		targetValue = &v
	}

	return issuerFieldMismatch{
		field:        field,
		sourceValue:  sourceValue,
		targetValue:  targetValue,
		sourceValues: nil,
		targetValues: nil,
	}
}

// issuerFieldMismatchViews renders a mismatch set for the wire.
func issuerFieldMismatchViews(mismatches []issuerFieldMismatch) []*types.IssuerFieldMismatch {
	views := make([]*types.IssuerFieldMismatch, 0, len(mismatches))
	for _, mismatch := range mismatches {
		views = append(views, &types.IssuerFieldMismatch{
			Field:        mismatch.field,
			SourceValue:  mismatch.sourceValue,
			TargetValue:  mismatch.targetValue,
			SourceValues: mismatch.sourceValues,
			TargetValues: mismatch.targetValues,
		})
	}

	return views
}

// endpointMismatches reports the authorization-server metadata fields that
// differ between source and target, with both sides' values. Any difference
// blocks the migration: the migrated clients' live sessions were established
// against the source's endpoints, and silently re-pointing them at a different
// authorization server would break token refresh without the user ever being
// asked to re-authenticate.
//
// A field is equal when both sides are unset or both are set to the same value.
// One side set and the other unset is a mismatch, not a match, so a target that
// merely omits an endpoint the source declares cannot absorb its clients.
//
// The issuer identifier is compared canonically while the two endpoints are
// compared literally. Only the issuer is an identity: RFC 8414 makes it the name
// of the authorization server, and two spellings that differ solely by a
// trailing slash or an explicit default port name the same one. Duplicates that
// differ that way are the population consolidation exists to clean up, and
// discovery finds candidates by the same canonical equality, so comparing the
// issuer literally here would surface candidates this check could only ever
// refuse. The endpoints are request targets rather than identities, so they stay
// literal: an equivalent-but-differently-spelled endpoint changes nothing about
// where tokens are exchanged, and leaving it strict keeps the guard narrow.
func endpointMismatches(source, target repo.RemoteSessionIssuer) []issuerFieldMismatch {
	var mismatches []issuerFieldMismatch

	if !issuerURLsCanonicallyEqual(source.Issuer, target.Issuer) {
		mismatches = append(mismatches, issuerFieldMismatch{
			field:        "issuer",
			sourceValue:  &source.Issuer,
			targetValue:  &target.Issuer,
			sourceValues: nil,
			targetValues: nil,
		})
	}
	if !pgTextEqual(source.TokenEndpoint, target.TokenEndpoint) {
		mismatches = append(mismatches, textFieldMismatch("token_endpoint", source.TokenEndpoint, target.TokenEndpoint))
	}
	if !pgTextEqual(source.AuthorizationEndpoint, target.AuthorizationEndpoint) {
		mismatches = append(mismatches, textFieldMismatch("authorization_endpoint", source.AuthorizationEndpoint, target.AuthorizationEndpoint))
	}
	if source.TunneledMcpServerID != target.TunneledMcpServerID {
		mismatches = append(mismatches, uuidFieldMismatch("tunneled_mcp_server_id", source.TunneledMcpServerID, target.TunneledMcpServerID))
	}

	return mismatches
}

func pgTextEqual(a, b pgtype.Text) bool {
	if a.Valid != b.Valid {
		return false
	}
	return !a.Valid || a.String == b.String
}

// issuerURLsCanonicallyEqual reports whether two issuer identifiers name the
// same outbound authorization server, collapsing the trailing-slash and
// default-port spellings that issuerurl.Parse treats as equivalent.
//
// A value that does not parse as an issuer identifier is only ever equal to an
// identical string. Migration must not widen an identity comparison on input it
// could not understand, and rows predating validation can hold anything.
func issuerURLsCanonicallyEqual(a, b string) bool {
	if a == b {
		return true
	}

	canonicalA, err := issuerurl.Parse(a)
	if err != nil {
		return false
	}

	canonicalB, err := issuerurl.Parse(b)
	if err != nil {
		return false
	}

	return canonicalA.String() == canonicalB.String()
}

// migrationWarnings reports issuer fields that diverge without blocking the
// migration, with both sides' values. The target's values become authoritative
// for every migrated client, so these are surfaced in the preflight for the
// admin to accept.
//
// These are advisory rather than blocking by design, but they are not inert:
// the runtime resolution query reads oidc, passthrough, and scopes_supported off
// the issuer, so a divergent target does change how already-authenticated
// sessions refresh and exchange tokens. The preflight is the only place an admin
// sees that before it happens.
func migrationWarnings(source, target repo.RemoteSessionIssuer) []issuerFieldMismatch {
	var warnings []issuerFieldMismatch

	if source.Oidc != target.Oidc {
		warnings = append(warnings, boolFieldMismatch("oidc", source.Oidc, target.Oidc))
	}
	if source.Passthrough != target.Passthrough {
		warnings = append(warnings, boolFieldMismatch("passthrough", source.Passthrough, target.Passthrough))
	}
	if !stringSetsEqual(source.ScopesSupported, target.ScopesSupported) {
		warnings = append(warnings, issuerFieldMismatch{
			field:        "scopes_supported",
			sourceValue:  nil,
			targetValue:  nil,
			sourceValues: source.ScopesSupported,
			targetValues: target.ScopesSupported,
		})
	}

	return warnings
}

// stringSetsEqual reports whether two lists offer the same entries, ignoring
// both their order and how many times each one appears.
//
// scopes_supported is a set in RFC 8414, and neither position nor repetition
// changes what it offers: an issuer that lists the same scopes in a different
// order, or lists one of them twice, grants the migrated clients exactly what
// they had. Warning on either would name a difference the admin cannot act on,
// and one the preflight could not draw as a delta, because no scope has been
// gained or lost.
func stringSetsEqual(a, b []string) bool {
	return slices.Equal(sortedUnique(a), sortedUnique(b))
}

// sortedUnique returns the distinct entries of a list in order, leaving the
// caller's slice untouched.
func sortedUnique(values []string) []string {
	unique := slices.Clone(values)
	slices.Sort(unique)

	return slices.Compact(unique)
}

// migratePreflight is the impact summary shared by getIssuerMigratePreflight and
// by migrateIssuer's own guards, so the dialog an admin confirms and the
// mutation that runs cannot disagree about what blocks a migration.
type migratePreflight struct {
	emaBindingCount               int64
	clientCount                   int64
	mcpServerNames                []string
	endpointMismatches            []issuerFieldMismatch
	conflictingMcpServerNames     []string
	warnings                      []issuerFieldMismatch
	trustedUserSessionIssuerCount int64
	trustedUserSessionIssuers     []trustedUserSessionIssuerReference
	trustedClientCount            int64
}

func (p migratePreflight) canMigrate() bool {
	return p.emaBindingCount == 0 && len(p.endpointMismatches) == 0 && len(p.conflictingMcpServerNames) == 0 && p.trustedUserSessionIssuerCount == 0 && p.trustedClientCount == 0
}

type trustedUserSessionIssuerReference struct {
	id   uuid.UUID
	slug string
}

// newIssuerHeaders canonicalizes names and requires a single nonempty value per key.
func migrationHeadersEqual(source, target issuerHeaders) bool {
	if source.host != target.host || len(source.values) != len(target.values) {
		return false
	}
	equal := 1
	for name := range source.values {
		equal &= subtle.ConstantTimeCompare([]byte(source.values.Get(name)), []byte(target.values.Get(name)))
	}
	return equal == 1
}

// buildMigratePreflight computes every blocker and impact figure for migrating
// source onto target. The caller has already loaded both issuers scoped to the
// organization and validated the scope ladder.
func (s *Service) buildMigratePreflight(ctx context.Context, db repo.DBTX, source, target repo.RemoteSessionIssuer) (migratePreflight, error) {
	r := repo.New(db)
	// Grants resolve credentials by issuer ID. Compare the effective headers
	// again on the locked transaction, never copying them to the target.
	sourceHeaders, err := loadIssuerHeaders(ctx, db, s.secrets, source.ID)
	if err != nil {
		return migratePreflight{}, fmt.Errorf("load source issuer headers: %w", err)
	}
	targetHeaders, err := loadIssuerHeaders(ctx, db, s.secrets, target.ID)
	if err != nil {
		return migratePreflight{}, fmt.Errorf("load target issuer headers: %w", err)
	}
	mismatches := endpointMismatches(source, target)
	if !migrationHeadersEqual(sourceHeaders, targetHeaders) {
		var mismatch issuerFieldMismatch
		mismatch.field = "static_headers"
		if len(sourceHeaders.values) > 0 {
			mismatch.sourceValue = new("[redacted]")
		}
		if len(targetHeaders.values) > 0 {
			mismatch.targetValue = new("[redacted]")
		}
		mismatches = append(mismatches, mismatch)
	}

	emaCount, err := r.CountActiveEMABindingsForIssuer(ctx, repo.CountActiveEMABindingsForIssuerParams{IssuerID: source.ID, OrganizationID: source.OrganizationID.String, ProjectID: source.ProjectID.UUID})
	if err != nil {
		return migratePreflight{}, fmt.Errorf("count identity-chaining bindings: %w", err)
	}

	clientCount, err := r.CountRemoteSessionClientsByIssuerID(ctx, source.ID)
	if err != nil {
		return migratePreflight{}, fmt.Errorf("count source issuer clients: %w", err)
	}

	nameRows, err := r.ListOrganizationMcpServerNamesForIssuer(ctx, source.ID)
	if err != nil {
		return migratePreflight{}, fmt.Errorf("list mcp server names for source issuer: %w", err)
	}
	names := make([]string, 0, len(nameRows))
	for _, row := range nameRows {
		names = append(names, orgDisplayName(conv.FromPGText[string](row.Name), row.Url))
	}

	conflictRows, err := r.ListConflictingClientBindingsForIssuerMigration(ctx, repo.ListConflictingClientBindingsForIssuerMigrationParams{
		SourceIssuerID: source.ID,
		TargetIssuerID: target.ID,
	})
	if err != nil {
		return migratePreflight{}, fmt.Errorf("detect conflicting client bindings: %w", err)
	}

	// A conflicting user_session_issuer that gates no MCP server, or one whose
	// server has neither a name nor a URL to show, still blocks the migration. So
	// fall back to its id rather than emitting a blank label: a caller that saw an
	// empty entry beside a 409 would have nothing to act on.
	conflicts := make([]string, 0, len(conflictRows))
	for _, row := range conflictRows {
		label := orgDisplayName(conv.FromPGText[string](row.McpServerName), row.McpServerUrl)
		if strings.TrimSpace(label) == "" {
			label = fmt.Sprintf("MCP sign-in %s", row.UserSessionIssuerID)
		}
		conflicts = append(conflicts, label)
	}
	sort.Strings(conflicts)
	conflicts = slices.Compact(conflicts)

	trustedCount, err := r.CountTrustedUserSessionIssuersByRemoteSessionIssuerID(ctx, source.ID)
	if err != nil {
		return migratePreflight{}, fmt.Errorf("count inbound session issuers that trust source issuer: %w", err)
	}

	trustedRows, err := r.ListOrganizationTrustedUserSessionIssuersByRemoteSessionIssuerID(ctx, repo.ListOrganizationTrustedUserSessionIssuersByRemoteSessionIssuerIDParams{
		RemoteSessionIssuerID: source.ID,
		OrganizationID:        conv.FromPGTextOrEmpty[string](source.OrganizationID),
	})
	if err != nil {
		return migratePreflight{}, fmt.Errorf("list inbound session issuers that trust source issuer: %w", err)
	}
	trusted := make([]trustedUserSessionIssuerReference, 0, len(trustedRows))
	for _, row := range trustedRows {
		trusted = append(trusted, trustedUserSessionIssuerReference{id: row.ID, slug: row.Slug})
	}

	trustedClientCount, err := r.CountTrustedUserSessionIssuersForRemoteSessionIssuerClients(ctx, source.ID)
	if err != nil {
		return migratePreflight{}, fmt.Errorf("count inbound session issuers that trust source issuer clients: %w", err)
	}

	return migratePreflight{
		emaBindingCount:               emaCount,
		clientCount:                   clientCount,
		mcpServerNames:                names,
		endpointMismatches:            mismatches,
		conflictingMcpServerNames:     conflicts,
		warnings:                      migrationWarnings(source, target),
		trustedUserSessionIssuerCount: trustedCount,
		trustedUserSessionIssuers:     trusted,
		trustedClientCount:            trustedClientCount,
	}, nil
}

// lockIssuersForMigration takes the transaction-scoped advisory locks that
// serialize a re-point against a concurrent client attach on either issuer.
// Locks are taken in ascending issuer id order so two concurrent migrations
// touching the same pair cannot deadlock.
func lockIssuersForMigration(ctx context.Context, r *repo.Queries, issuerIDs ...uuid.UUID) error {
	ordered := slices.Clone(issuerIDs)
	slices.SortFunc(ordered, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })

	for _, id := range ordered {
		if err := r.LockRemoteSessionIssuerForClientBinding(ctx, id); err != nil {
			return fmt.Errorf("lock outbound session issuer %s for client binding: %w", id, err)
		}
	}

	return nil
}

// runIssuerMigration applies the guards every migration shares and then
// re-points the source's clients onto the target, returning how many moved. It
// is the whole of the operation apart from soft-deleting the source, which each
// surface does with its own scoped delete query.
//
// The four guards are the reason this is shared rather than duplicated. Endpoint
// parity is what keeps an already-authenticated session refreshing against the
// authorization server it was established with, and a self client's token
// endpoint in place, and the binding-conflict check
// is the only thing enforcing the at-most-one-client-per-(user_session_issuer,
// remote_session_issuer) invariant, which no database constraint expresses.
// Trusted inbound session-issuer references must be explicitly unlinked or
// re-linked rather than silently following a migration. EMA bindings likewise
// require explicit unlinking before migration. A surface that drifted
// on any guard would not merely behave differently, it would be less safe.
//
// Callers must already hold the advisory locks from lockIssuersForMigration and
// have re-read both issuers under a row lock, so that the rows validated here
// cannot change before the transaction commits.
func (s *Service) runIssuerMigration(ctx context.Context, db repo.DBTX, logger *slog.Logger, source, target repo.RemoteSessionIssuer) (int64, error) {
	r := repo.New(db)
	if err := guardEMABindingsForIssuer(ctx, r, source.OrganizationID.String, source.ProjectID.UUID, source.ID); err != nil {
		return 0, err
	}

	preflight, err := s.buildMigratePreflight(ctx, db, source, target)
	if err != nil {
		return 0, issuerHeadersError(ctx, logger, err, "build Authorization Server migrate preflight")
	}

	// Names the fields without their values, unlike the preflight the admin
	// confirmed. This message reaches someone who lost the race between reading
	// that preflight and running the mutation, and the fix is to reopen the
	// dialog and read the values there rather than to parse them out of a toast.
	if len(preflight.endpointMismatches) > 0 {
		return 0, oops.E(oops.CodeConflict, nil, "source and target issuers describe different authorization servers (%s differ); migration would break existing sessions", strings.Join(mismatchFieldNames(preflight.endpointMismatches), ", ")).LogError(ctx, logger)
	}

	if len(preflight.conflictingMcpServerNames) > 0 {
		return 0, oops.E(oops.CodeConflict, nil, "both issuers already have a client bound to the same MCP server (%s); detach one client per server and retry", strings.Join(preflight.conflictingMcpServerNames, ", ")).LogError(ctx, logger)
	}

	if preflight.trustedUserSessionIssuerCount > 0 {
		return 0, oops.E(oops.CodeConflict, nil, "source Authorization Server is trusted by active MCP sign-ins; unlink or re-link them before migrating").LogError(ctx, logger)
	}

	// The per-client federated redirect URI is what binds a login response to one issuer (RFC 9700 4.4.2); moving a trusted client would re-point it.
	if preflight.trustedClientCount > 0 {
		return 0, oops.E(oops.CodeConflict, nil, "a client of the source Authorization Server is an MCP sign-in's trusted sign-in client; its sign-in callback identifies this issuer, so unlink it before migrating").LogError(ctx, logger)
	}

	clientsMigrated, err := r.UpdateRemoteSessionClientsToRemoteSessionIssuer(ctx, repo.UpdateRemoteSessionClientsToRemoteSessionIssuerParams{
		TargetIssuerID: target.ID,
		SourceIssuerID: source.ID,
	})
	if err != nil {
		return 0, oops.E(oops.CodeUnexpected, err, "repoint Clients to target issuer").LogError(ctx, logger)
	}

	return clientsMigrated, nil
}
