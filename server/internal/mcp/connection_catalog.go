package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const (
	// connectionCatalogVersion identifies the record format.
	connectionCatalogVersion = 1
	// connectionCatalogMaxBytes bounds one Redis value to 16 MiB.
	connectionCatalogMaxBytes = 16 << 20
)

// errConnectionCatalogExpired requires a new consent instead of live discovery.
var errConnectionCatalogExpired = errors.New("connection catalog expired; give consent again to approve tools")

var errConnectionCatalogTooLarge = errors.New("approved tool definitions exceed the supported size")

// catalogMemberNotApproved explains a member outside the approved catalog
// when the catalog does not record which members consent showed.
const catalogMemberNotApproved = "This server was not approved. Reconnect this gateway in your AI app to add it."

// catalogMemberSkippedAtConsent explains a member consent showed but did not approve.
const catalogMemberSkippedAtConsent = "This server was left out when this gateway was approved because it was not connected or not available then. Reconnect this gateway in your AI app to add it."

// catalogMemberAddedSinceConsent explains a member that joined the gateway after consent.
const catalogMemberAddedSinceConsent = "This server was added to the gateway after it was approved. Reconnect this gateway in your AI app to add it."

// consentRejectionReason is the log reason for an approval that cannot serve a
// request. Clients see only a sign-in challenge or consent_required, so these
// values are how operators tell the causes apart.
type consentRejectionReason string

const (
	// consentRejectionNoCatalogReference is a gateway session without an approval reference.
	consentRejectionNoCatalogReference consentRejectionReason = "catalog_reference_missing"

	// consentRejectionCatalogNotFound is an approval missing from the store. The
	// store drops a record at its expiry, so this covers both expiry and eviction.
	consentRejectionCatalogNotFound consentRejectionReason = "catalog_not_found"

	// consentRejectionCatalogUnreadable is a stored approval that is oversized or does not decode.
	consentRejectionCatalogUnreadable consentRejectionReason = "catalog_unreadable"

	// consentRejectionCatalogBindingMismatch is an approval bound to another
	// version, organization, issuer, gateway, subject, or OAuth client.
	consentRejectionCatalogBindingMismatch consentRejectionReason = "catalog_binding_mismatch"

	// consentRejectionCatalogExpired is an approval past its recorded expiry.
	consentRejectionCatalogExpired consentRejectionReason = "catalog_expired"

	// consentRejectionMemberNotApproved is a member the approval does not name for its current server and project.
	consentRejectionMemberNotApproved consentRejectionReason = "member_not_approved"

	// consentRejectionAuthenticationChanged is a proxied member whose outbound client or registration changed.
	consentRejectionAuthenticationChanged consentRejectionReason = "authentication_changed"

	// consentRejectionConfigurationChanged is a member whose stored configuration hash changed.
	consentRejectionConfigurationChanged consentRejectionReason = "configuration_changed"
)

// connectionCatalogMember identifies the route and client verified at consent.
type connectionCatalogMember struct {
	// ServerID binds the source slug to its approved MCP server.
	ServerID uuid.UUID `json:"server_id"`
	// ProjectID scopes route and credential resolution to the member's project.
	ProjectID uuid.UUID `json:"project_id"`
	// BackendHash detects changes to destinations, headers, and server settings.
	BackendHash string `json:"backend_hash"`
	// TypedBackendHash detects the same changes without a proxied member's
	// derived authorization server. It is what the approval is compared on
	// where typed auth clients choose outbound authentication; an approval
	// stored before it was recorded has none.
	TypedBackendHash string `json:"typed_backend_hash,omitempty"`
	// TypedApproval means consent captured this member through typed offers.
	// Older catalogs still compare using their original rollout compatibility.
	TypedApproval bool `json:"typed_approval,omitempty"`
	// Auth binds a proxied member's shared-runtime choice; hosted members use
	// their toolset's authentication and leave this nil.
	Auth *connectionCatalogAuth `json:"auth,omitempty"`
}

// configurationChanged reports whether the member's stored configuration
// differs from the one approved. With typed, the organization chooses
// outbound authentication through typed auth clients, so an approval that
// recorded the fingerprint without the derived authorization server is
// compared on that one.
func (m connectionCatalogMember) configurationChanged(current memberConfiguration, typed bool) bool {
	compared := current.forMode(m.typedCompared(typed))
	return compared == "" || compared != m.approvedHash(typed)
}

// typedCompared reports whether the member is compared on its typed
// fingerprint: the organization chooses outbound authentication through typed
// auth clients and the approval recorded one.
func (m connectionCatalogMember) typedCompared(typed bool) bool {
	return (typed || m.TypedApproval) && m.TypedBackendHash != ""
}

// approvedHash is the approved fingerprint the member is compared on.
func (m connectionCatalogMember) approvedHash(typed bool) string {
	if m.typedCompared(typed) {
		return m.TypedBackendHash
	}
	return m.BackendHash
}

type connectionCatalogAuth struct {
	ClientID       uuid.UUID     `json:"client_id"`
	RegistrationID uuid.NullUUID `json:"registration_id"`
}

// connectionCatalog freezes discovery for one approved OAuth connection.
// Explicit member reconnect consent can update just that member.
// Session validation and live authorization remain separate from this record.
type connectionCatalog struct {
	// Version controls the stored data contract.
	Version int `json:"version"`
	// ApprovalChallengeID recognizes a committed reconnect after a cache-write failure.
	ApprovalChallengeID string `json:"approval_challenge_id,omitempty"`
	// ID identifies this connection's catalog.
	ID uuid.UUID `json:"id"`
	// OrganizationID isolates the record's tenant.
	OrganizationID string `json:"organization_id"`
	// IssuerID binds the record to the inbound authorization server.
	IssuerID uuid.UUID `json:"issuer_id"`
	// ClientID binds approval to the requesting OAuth client.
	ClientID string `json:"client_id"`
	// Subject is the represented person or agent whose access was discovered.
	Subject urn.SessionSubject `json:"subject"`
	// Resource pins the gateway identity independently of its display slug.
	Resource string `json:"resource"`
	// Members contains only members with complete successful discovery.
	Members map[string]connectionCatalogMember `json:"members"`
	// MemberOutcomes records unavailable members without authorizing them.
	MemberOutcomes []consentMemberOutcome `json:"member_outcomes,omitempty"`
	// ShownServerIDs lists every member consent showed, approved or not, so
	// an unapproved member reads as skipped rather than added since. Nil in
	// catalogs approved before it was recorded.
	ShownServerIDs []uuid.UUID `json:"shown_server_ids,omitempty"`
	// Tools retains complete qualified tool definitions, sorted by name.
	Tools []*toolListEntry `json:"tools,omitempty"`
	// ExpiresAt covers the authorization lifetime and code redemption window.
	ExpiresAt time.Time `json:"expires_at"`
}

func connectionCatalogKey(organizationID string, id uuid.UUID) string {
	return fmt.Sprintf("mcpConnectionCatalog:v%d:%s:%s", connectionCatalogVersion, organizationID, id)
}

func (c connectionCatalog) CacheKey() string { return connectionCatalogKey(c.OrganizationID, c.ID) }

// approveInitialConnectionCatalog completes all fallible catalog work while the
// challenge remains retryable. A losing approval may leave an unreferenced
// record, which expires; an authorization code never names a partial record.
func (s *Service) approveInitialConnectionCatalog(ctx context.Context, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, inventory *consentToolInventory, selection *toolfilter.SessionSelection, mode toolfilter.CatalogMode, allTools bool, durationHours int, now time.Time) (*toolfilter.CatalogReference, error) {
	issuer, err := usersessionsrepo.New(s.db).GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{
		ID: endpoint.UserSessionIssuerID, ProjectID: endpoint.ProjectID, OrganizationID: endpoint.OrganizationID,
	})
	if err != nil {
		return nil, fmt.Errorf("load catalog authorization lifetime: %w", err)
	}
	lifetime, ok := conv.PGIntervalToDuration(issuer.SessionDuration)
	// The record's expiry adds the grant window, so leave room for it.
	if !ok || lifetime <= 0 || lifetime > math.MaxInt64-userSessionGrantTTL {
		return nil, fmt.Errorf("invalid catalog authorization lifetime")
	}
	if durationHours > 0 {
		lifetime = min(lifetime, time.Duration(durationHours)*time.Hour)
	}
	lifetime, err = s.gatewayMemberSessionLifetime(ctx, endpoint.OrganizationID, inventory, lifetime)
	if err != nil {
		return nil, err
	}
	catalog, err := s.freezeConnectionCatalog(ctx, endpoint, state, state.ClientID, inventory, selection, mode, now.Add(lifetime+userSessionGrantTTL))
	if err != nil {
		return nil, err
	}
	if err := s.publishConnectionCatalog(ctx, catalog, now); err != nil {
		return nil, err
	}
	return &toolfilter.CatalogReference{ID: catalog.ID, Mode: mode, AllTools: allTools}, nil
}

// gatewayMemberSessionLifetime extends lifetime to the longest maximum
// duration of the registrations the approved members sign in with. A
// registration is read with the reach rules member resolution uses, so a
// platform-global registration, which has no owner, is found.
func (s *Service) gatewayMemberSessionLifetime(ctx context.Context, organizationID string, inventory *consentToolInventory, lifetime time.Duration) (time.Duration, error) {
	remoteSessions := remotesessionsrepo.New(s.db)
	for _, member := range inventory.MemberBindings {
		if member.Auth == nil || !member.Auth.RegistrationID.Valid {
			continue
		}
		configured, err := remoteSessions.GetReachableRemoteSessionClientMaximumDuration(ctx, remotesessionsrepo.GetReachableRemoteSessionClientMaximumDurationParams{
			ProjectID:             member.ProjectID,
			OrganizationID:        organizationID,
			RemoteSessionClientID: member.Auth.RegistrationID.UUID,
		})
		if err != nil {
			return 0, fmt.Errorf("load gateway member session lifetime: %w", err)
		}
		if maximumDuration := time.Duration(configured.Int32) * time.Second; configured.Valid && maximumDuration > lifetime {
			if maximumDuration > math.MaxInt64-userSessionGrantTTL {
				return 0, fmt.Errorf("invalid gateway member session lifetime")
			}
			lifetime = maximumDuration
		}
	}
	return lifetime, nil
}

// Publish an immutable snapshot before committing its reference. A losing
// approval can leave an unreferenced snapshot, which expires naturally.
func (s *Service) publishConnectionCatalog(ctx context.Context, catalog *connectionCatalog, now time.Time) error {
	ttl := catalog.ExpiresAt.Sub(now)
	if ttl <= 0 {
		return errConnectionCatalogExpired
	}
	raw, err := catalog.marshal()
	if err != nil {
		return err
	}
	conditional, ok := s.connectionCatalogCache.(cache.ConditionalCache)
	if !ok {
		return fmt.Errorf("connection catalog store does not support atomic publication")
	}
	stored, err := conditional.SetIfAbsent(ctx, catalog.CacheKey(), raw, ttl)
	if err != nil {
		return fmt.Errorf("publish connection catalog: %w", err)
	}
	if !stored {
		return fmt.Errorf("connection catalog publication conflict")
	}
	return nil
}

// upstreamChoices records only reviewed members, even when their issuer also
// serves other gateways. An empty scope must stay non-nil: nil means issuer-wide.
func (c *connectionCatalog) upstreamChoices(credentialID uuid.UUID) usersessionsrepo.RecordIssuedAuthClientChoicesParams {
	picks := usersessionsrepo.RecordIssuedAuthClientChoicesParams{
		UserSessionIssuerID: c.IssuerID,
		CredentialID:        credentialID,
		ScopeMcpServerIds:   make([]uuid.UUID, 0, len(c.Members)),
		ExcludeMcpServerIds: nil,
		PickedExplicit:      nil,
		PickedMcpServerIds:  nil,
		PickedClientIds:     nil,
		PickedAuthClientIds: nil,
		AllowSoleOffer:      false,
	}
	for _, member := range c.Members {
		picks.ScopeMcpServerIds = append(picks.ScopeMcpServerIds, member.ServerID)
		if member.Auth != nil {
			picks.PickedMcpServerIds = append(picks.PickedMcpServerIds, member.ServerID)
			// The approved catalog binds the exact client used for the tool
			// preview, whether preselected or named in the picker.
			picks.PickedExplicit = append(picks.PickedExplicit, true)
			picks.PickedClientIds = append(picks.PickedClientIds, member.Auth.RegistrationID.UUID)
			picks.PickedAuthClientIds = append(picks.PickedAuthClientIds, member.Auth.ClientID)
		}
	}
	return picks
}

// freezeConnectionCatalog validates the captured routes, credentials and tool
// definitions for both initial approval and a member's reconnect approval.
func (s *Service) freezeConnectionCatalog(ctx context.Context, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, clientID string, inventory *consentToolInventory, selection *toolfilter.SessionSelection, mode toolfilter.CatalogMode, expiresAt time.Time) (*connectionCatalog, error) {
	if inventory == nil || !inventory.Complete || inventory.StateID != state.ID || inventory.Resource != endpointToolSelectionResource(endpoint) {
		return nil, fmt.Errorf("a completed gateway catalog is required; reload consent")
	}
	if !inventory.TypedGateway {
		return nil, fmt.Errorf("gateway preview predates typed credentials: %w", errConsentConfigurationChanged)
	}
	if state.Subject == nil || state.Subject.IsZero() || (mode != toolfilter.CatalogModeCached && mode != toolfilter.CatalogModeLive) {
		return nil, fmt.Errorf("invalid connection catalog approval")
	}
	ids := make([]uuid.UUID, 0, len(inventory.MemberBindings))
	seen := make(map[uuid.UUID]bool, len(inventory.MemberBindings))
	for _, member := range inventory.MemberBindings {
		if seen[member.ServerID] {
			return nil, errConsentConfigurationChanged
		}
		seen[member.ServerID] = true
		ids = append(ids, member.ServerID)
	}
	hashes, otherHashes, err := s.catalogMemberConfigurations(ctx, endpoint.OrganizationID, ids)
	if err != nil {
		return nil, err
	}
	// Each member's credential is judged for the consenting person, as their
	// requests will be.
	subjectCtx, err := s.contextForSessionSubject(ctx, endpoint, *state.Subject, "consent:"+state.ID, clientID)
	if err != nil {
		return nil, fmt.Errorf("stamp consent subject context: %w", err)
	}
	subjectCtx = withMandatoryAdmission(subjectCtx)
	members := make(map[string]connectionCatalogMember, len(inventory.MemberBindings))
	for slug, member := range inventory.MemberBindings {
		if member.ServerID != uuid.Nil {
			typedCompared := member.typedCompared(true)
			s.recordUpstreamIssuerReconsent(ctx, s.logger, upstreamIssuerReconsentCheck{
				organizationID: endpoint.OrganizationID,
				serverID:       member.ServerID,
				site:           upstreamIssuerReconsentSiteCatalogFreeze,
				consenter:      state.Subject.String(),
				outcome:        upstreamIssuerReconsent(member.approvedHash(true), hashes[member.ServerID].forMode(typedCompared), otherHashes[member.ServerID].forMode(typedCompared), nil),
			})
		}
		if member.ServerID == uuid.Nil || member.configurationChanged(hashes[member.ServerID], true) {
			return nil, fmt.Errorf("gateway member configuration changed: %w", errConsentConfigurationChanged)
		}
		if member.Auth != nil {
			if err := s.validateCatalogMemberAuth(subjectCtx, endpoint, *state.Subject, member); err != nil {
				return nil, fmt.Errorf("validate gateway member credential: %w", err)
			}
		}
		member.TypedApproval = true
		members[slug] = member
	}
	var shown []uuid.UUID
	for _, outcome := range inventory.MemberOutcomes {
		if outcome.ServerID != uuid.Nil {
			shown = append(shown, outcome.ServerID)
		}
	}
	tools := make([]*toolListEntry, 0, len(inventory.Tools))
	var outcomes []consentMemberOutcome
	if mode == toolfilter.CatalogModeCached {
		outcomes = inventory.MemberOutcomes
		for _, tool := range inventory.Tools {
			if tool.Definition == nil || tool.Definition.Name != tool.Name || consentEvidenceHash(tool.Definition) != tool.DefinitionHash {
				return nil, fmt.Errorf("gateway catalog is incomplete; reload consent")
			}
			slug, _, err := metamcp.SplitQualifiedName(tool.Name)
			if err != nil || members[slug].ServerID == uuid.Nil {
				return nil, fmt.Errorf("gateway tool has no verified source")
			}
			allowed := selection == nil || selection.AllowsName(tool.Name)
			if allowed {
				tools = append(tools, tool.Definition)
			}
		}
	}
	slices.SortFunc(tools, func(a, b *toolListEntry) int { return strings.Compare(a.Name, b.Name) })
	catalog := connectionCatalog{
		Version: connectionCatalogVersion, ApprovalChallengeID: "", ID: uuid.New(), OrganizationID: endpoint.OrganizationID,
		IssuerID: endpoint.UserSessionIssuerID, ClientID: clientID, Subject: *state.Subject,
		Resource: inventory.Resource, Members: members, MemberOutcomes: outcomes, ShownServerIDs: shown, Tools: tools,
		ExpiresAt: expiresAt,
	}
	return &catalog, nil
}

func (c *connectionCatalog) marshal() ([]byte, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("encode approved catalog: %w", err)
	}
	if len(raw) > connectionCatalogMaxBytes {
		return nil, errConnectionCatalogTooLarge
	}
	return raw, nil
}

// loadConnectionCatalog never substitutes a live upstream fetch for a missing
// snapshot. A cache outage is an operational error; eviction needs consent.
func (s *Service) loadConnectionCatalog(ctx context.Context, endpoint *ResolvedMcpEndpoint, subject urn.SessionSubject, reference *toolfilter.CatalogReference, now time.Time) (*connectionCatalog, error) {
	if reference == nil || reference.ID == uuid.Nil {
		return nil, s.rejectConnectionCatalog(ctx, endpoint, reference, consentRejectionNoCatalogReference, nil, time.Time{})
	}
	var raw []byte
	err := s.connectionCatalogCache.Get(ctx, connectionCatalogKey(endpoint.OrganizationID, reference.ID), &raw)
	if errors.Is(err, redisCache.ErrCacheMiss) {
		return nil, s.rejectConnectionCatalog(ctx, endpoint, reference, consentRejectionCatalogNotFound, nil, time.Time{})
	}
	if err != nil {
		return nil, fmt.Errorf("load connection catalog: %w", err)
	}
	var catalog connectionCatalog
	if len(raw) > connectionCatalogMaxBytes || json.Unmarshal(raw, &catalog) != nil {
		return nil, s.rejectConnectionCatalog(ctx, endpoint, reference, consentRejectionCatalogUnreadable, nil, time.Time{})
	}
	clientID, _ := contextvalues.GetOAuthClientID(ctx)
	bindings := map[string]bool{
		"version_matches":      catalog.Version == connectionCatalogVersion,
		"id_matches":           catalog.ID == reference.ID,
		"organization_matches": catalog.OrganizationID == endpoint.OrganizationID,
		"issuer_matches":       catalog.IssuerID == endpoint.UserSessionIssuerID,
		"resource_matches":     catalog.Resource == endpointToolSelectionResource(endpoint),
		"subject_matches":      catalog.Subject == subject,
		"client_matches":       catalog.ClientID == clientID,
	}
	for _, matches := range bindings {
		if !matches {
			return nil, s.rejectConnectionCatalog(ctx, endpoint, reference, consentRejectionCatalogBindingMismatch, bindings, catalog.ExpiresAt)
		}
	}
	if !now.Before(catalog.ExpiresAt) {
		return nil, s.rejectConnectionCatalog(ctx, endpoint, reference, consentRejectionCatalogExpired, nil, catalog.ExpiresAt)
	}
	return &catalog, nil
}

// rejectConnectionCatalog logs why a stored approval cannot serve this request
// before callers turn it into a bare sign-in challenge. It returns the shared
// sentinel unchanged: its text reaches clients in WWW-Authenticate.
func (s *Service) rejectConnectionCatalog(ctx context.Context, endpoint *ResolvedMcpEndpoint, reference *toolfilter.CatalogReference, reason consentRejectionReason, bindings map[string]bool, expiresAt time.Time) error {
	attrs := []slog.Attr{
		attr.SlogReason(string(reason)),
		attr.SlogOrganizationID(endpoint.OrganizationID),
		attr.SlogProjectID(endpoint.ProjectID.String()),
	}
	if endpoint.MetaMcpServerID.Valid {
		attrs = append(attrs, attr.SlogMetaMcpServerID(endpoint.MetaMcpServerID.UUID.String()))
	}
	if reference != nil {
		attrs = append(attrs, attr.SlogMcpConsentCatalogID(reference.ID.String()), attr.SlogMcpConsentCatalogMode(string(reference.Mode)))
	}
	if bindings != nil {
		attrs = append(attrs, attr.SlogMcpConsentComparisons(bindings))
	}
	if !expiresAt.IsZero() {
		attrs = append(attrs, attr.SlogMcpConsentExpiresAt(expiresAt))
	}
	s.logger.LogAttrs(ctx, slog.LevelInfo, "gateway connection catalog rejected", attrs...)
	return errConnectionCatalogExpired
}

// describeCachedMember applies current tool permissions to stored definitions.
// It never resolves outbound tokens or starts an MCP session.
func (s *Service) describeCachedMember(ctx context.Context, gate *metaGateContext, member metaMember) (*memberCatalog, error) {
	catalog := &memberCatalog{entries: nil, byName: map[string]*toolListEntry{}, local: nil, incomplete: false, instructions: ""}
	checks := []authz.Check{}
	var dispositions map[string]string
	private := member.visibility != "public"
	if member.backend == metaMemberBackendHosted {
		_, hosting, _, err := s.loadMemberToolset(ctx, s.logger, gate, member)
		if err != nil {
			return nil, err
		}
		private = gate.authenticated && !hosting.Public
	}
	if private && member.backend == metaMemberBackendProxied {
		var err error
		dispositions, err = s.remoteProxyManager.Dispositions(ctx, member.serverID.String(), member.projectID.String())
		if err != nil {
			return nil, fmt.Errorf("read cached member tool permissions: %w", err)
		}
	}
	for _, stored := range gate.catalog.Tools {
		slug, name, err := metamcp.SplitQualifiedName(stored.Name)
		if err != nil || slug != member.slug {
			continue
		}
		entry := *stored
		entry.Name = name
		catalog.entries = append(catalog.entries, &entry)
		if private {
			resourceID := member.serverID
			disposition := dispositions[name]
			switch member.backend {
			case metaMemberBackendHosted:
				resourceID = member.toolsetID.UUID
				// Cached discovery keeps consented annotations; execution checks the live tool disposition.
				disposition = dispositionFromAnnotations(entry.Annotations)
			case metaMemberBackendPlatform:
				disposition = dispositionFromAnnotations(entry.Annotations)
			case metaMemberBackendProxied:
			}
			checks = append(checks, authz.MCPServer(authz.MCPServerIDOf(resourceID), authz.ProjectIDOf(member.projectID)).ToolCall(name, disposition))
		}
	}
	if len(checks) > 0 {
		decisions, err := s.authz.Decide(ctx, checks...)
		if err != nil {
			return nil, fmt.Errorf("authorize cached member tools: %w", err)
		}
		kept := catalog.entries[:0]
		for i, entry := range catalog.entries {
			if decisions.Each[i].Allowed {
				kept = append(kept, entry)
			}
		}
		catalog.entries = kept
	}
	for _, entry := range catalog.entries {
		catalog.byName[entry.Name] = entry
	}
	return catalog, nil
}

// approvedMembers keeps the members this catalog approved, matched by their
// stable server and project identity rather than by display slug: a derived
// gateway qualifies a slug only while another member shares it, so the slug
// can change after consent. Each approved member keeps the slug it was
// approved under, so stored tool names, selections and outcomes still
// resolve. The remaining members serve only status reporting; discovery and
// execution never see them.
func (c *connectionCatalog) approvedMembers(members []metaMember) (approved, unapproved []metaMember) {
	slugs := make(map[uuid.UUID]string, len(c.Members))
	for slug, member := range c.Members {
		slugs[member.ServerID] = slug
	}
	for _, member := range members {
		slug, found := slugs[member.serverID]
		if !found || c.Members[slug].ProjectID != member.projectID {
			unapproved = append(unapproved, member)
			continue
		}
		member.slug = slug
		approved = append(approved, member)
	}
	return approved, unapproved
}

// notApprovedMessage says why a member is outside this catalog: consent
// showed it and left it out, or it joined the gateway since. A catalog that
// predates the shown list, or approved this server under another project,
// keeps the message that covers both.
func (c *connectionCatalog) notApprovedMessage(serverID uuid.UUID) string {
	approvedElsewhere := false
	for _, member := range c.Members {
		approvedElsewhere = approvedElsewhere || member.ServerID == serverID
	}
	switch {
	case c.ShownServerIDs == nil || approvedElsewhere:
		return catalogMemberNotApproved
	case slices.Contains(c.ShownServerIDs, serverID):
		return catalogMemberSkippedAtConsent
	default:
		return catalogMemberAddedSinceConsent
	}
}

// catalogCheckRecording says whether a member check counts toward the re-consent forecast and writes diagnostics.
type catalogCheckRecording string

const (
	// catalogCheckRecorded gates a real list, describe or call.
	catalogCheckRecorded catalogCheckRecording = "recorded"
	// catalogCheckUnrecorded only reads a member's state for status.
	catalogCheckUnrecorded catalogCheckRecording = "unrecorded"
)

// validateCatalogMember prevents a changed destination from inheriting consent.
func (s *Service) validateCatalogMember(ctx context.Context, gate *metaGateContext, member metaMember, recording catalogCheckRecording) error {
	if gate.catalog == nil {
		return nil
	}
	approved, found := gate.catalog.Members[member.slug]
	if !found || approved.ServerID != member.serverID || approved.ProjectID != member.projectID {
		return s.rejectCatalogMember(ctx, gate, member, recording, consentRejectionMemberNotApproved, gate.catalog.notApprovedMessage(member.serverID),
			map[string]bool{"member_recorded": found, "server_id_matches": found && approved.ServerID == member.serverID, "project_id_matches": found && approved.ProjectID == member.projectID})
	}

	if member.backend == metaMemberBackendProxied && (gate.execute || gate.catalogRef.Mode == toolfilter.CatalogModeLive) {
		clientID := uuid.Nil
		if member.authClient != nil {
			clientID = member.authClient.clientID
		}
		if member.upstreamUnavailable != nil {
			return member.upstreamUnavailable
		}
		if approved.Auth == nil || approved.Auth.RegistrationID != member.chosenClientID || approved.Auth.ClientID != clientID {
			return s.rejectCatalogMember(ctx, gate, member, recording, consentRejectionAuthenticationChanged, "This server's authentication changed. Reconnect this gateway in your AI app to approve it.",
				map[string]bool{"auth_recorded": approved.Auth != nil, "registration_id_matches": approved.Auth != nil && approved.Auth.RegistrationID == member.chosenClientID, "auth_client_id_matches": approved.Auth != nil && approved.Auth.ClientID == clientID})
		}
	}
	typedChoices, err := s.consentAuthChoicesEnforced(ctx, gate.organizationID)
	if err != nil {
		s.logger.ErrorContext(ctx, "read outbound auth enforcement for an approved member", attr.SlogMcpServerID(member.serverID.String()), attr.SlogError(err))
		return memberDiscoveryError{metaMemberError: &metaMemberError{message: connectionNotCheckedMessage}, status: 0, retryable: false, retryAfter: 0}
	}
	typedCompared := approved.typedCompared(typedChoices)
	if recording == catalogCheckRecorded {
		s.recordUpstreamIssuerReconsent(ctx, s.logger, upstreamIssuerReconsentCheck{
			organizationID: gate.organizationID,
			serverID:       member.serverID,
			site:           upstreamIssuerReconsentSiteCatalogMember,
			consenter:      gate.userID,
			outcome:        upstreamIssuerReconsent(approved.approvedHash(typedChoices), member.configuration.forMode(typedCompared), member.otherConfiguration.forMode(typedCompared), nil),
		})
	}
	if approved.configurationChanged(member.configuration, typedChoices) {
		return s.rejectCatalogMember(ctx, gate, member, recording, consentRejectionConfigurationChanged, "This server's configuration changed. Reconnect this gateway in your AI app to approve it.",
			map[string]bool{"configuration_hash_present": member.configuration.hash != "", "approved_hash_recorded": approved.BackendHash != "", "typed_compared": typedCompared})
	}
	return nil
}

// Log before discovery collapses the refusal into consent_required. Keep the
// record to correlation IDs and comparison results: never log the catalog,
// credentials, configuration hashes, headers, or tool definitions.
func (s *Service) rejectCatalogMember(ctx context.Context, gate *metaGateContext, member metaMember, recording catalogCheckRecording, reason consentRejectionReason, message string, comparisons map[string]bool) error {
	err := catalogConsentError{metaMemberError: &metaMemberError{message: message}, reason: reason}
	if recording != catalogCheckRecorded {
		return err
	}
	if gate.consentDiagnostics != nil {
		key := consentDiagnosticKey{catalogID: gate.catalog.ID, memberID: member.serverID, reason: reason}
		if _, seen := gate.consentDiagnostics.seen.LoadOrStore(key, struct{}{}); seen {
			return err
		}
	}
	catalogMode := ""
	if gate.catalogRef != nil {
		catalogMode = string(gate.catalogRef.Mode)
	}
	s.logger.LogAttrs(ctx, slog.LevelInfo, "gateway consent validation failed",
		attr.SlogMetaMcpServerID(gate.metaServerID.String()),
		attr.SlogMcpServerID(member.serverID.String()),
		attr.SlogProjectID(gate.projectID.String()),
		attr.SlogMcpConsentMemberProjectID(member.projectID.String()),
		attr.SlogReason(string(reason)),
		attr.SlogMcpConsentCatalogID(gate.catalog.ID.String()),
		attr.SlogMcpConsentCatalogMode(catalogMode),
		attr.SlogMcpConsentDiscoveryMode(string(gate.discoveryMode)),
		attr.SlogMcpConsentExecute(gate.execute),
		attr.SlogMcpConsentComparisons(comparisons))
	return err
}

// A Code Mode execution can validate the same member concurrently through
// several helpers. Keep its diagnostic set shared across refreshed gate copies.
type consentDiagnostics struct{ seen sync.Map }

type consentDiagnosticKey struct {
	catalogID uuid.UUID
	memberID  uuid.UUID
	reason    consentRejectionReason
}

// catalogConsentError is a member whose approval no longer matches it. Only a
// new consent fixes it; retrying or changing the call cannot.
type catalogConsentError struct {
	*metaMemberError

	// reason names which part of the approval no longer matches.
	reason consentRejectionReason
}

func (e catalogConsentError) Unwrap() error { return e.metaMemberError }

// needsNewConsent reports a consent mismatch or a stale choice; the latter may need an administrator instead.
func needsNewConsent(err error) bool {
	if _, consent := errors.AsType[catalogConsentError](err); consent {
		return true
	}
	_, stale := errors.AsType[memberStaleChoiceError](err)
	return stale
}

// catalogConsentRemedy says who can restore a member's approval. A new consent restores it
// unless consent would offer the person no usable connection; then only an administrator can.
// It is unchecked when that lookup fails.
func (s *Service) catalogConsentRemedy(ctx context.Context, logger *slog.Logger, gate *metaGateContext, member metaMember) staleChoiceRemedy {
	authentication := gate.authentication
	switch {
	case authentication == nil || authentication.subject.Kind != urn.SessionSubjectKindUser:
		// Whoever approved this connection gives consent again.
		return staleChoiceReconnect
	case !authentication.refreshableUserSession, gate.memberChoices == nil:
		return staleChoiceReconnectThenAdmin
	case member.backend != metaMemberBackendProxied:
		return staleChoiceReconnect
	}
	fixable, err := s.consentCanReplaceChoice(ctx, gate, member)
	switch {
	case err != nil:
		logger.WarnContext(ctx, "check whether consent can approve a changed member", attr.SlogMcpServerID(member.serverID.String()), attr.SlogError(err))
		return staleChoiceUnchecked
	case fixable:
		return staleChoiceReconnect
	}
	return staleChoiceAskAdmin
}

// catalogConsentMessage names the server when server is set; Code Mode carries the untrusted slug separately.
// An unchecked remedy reads as reconnect, then ask an administrator.
func catalogConsentMessage(server string, reason consentRejectionReason, remedy staleChoiceRemedy, person bool) string {
	what := "settings"
	if reason == consentRejectionAuthenticationChanged {
		what = "sign-in"
	}
	subject := fmt.Sprintf("The %s for this server", what)
	if server != "" {
		subject = fmt.Sprintf("The %s for the %q server", what, server)
	}
	switch {
	case !person:
		return subject + " changed since this connection was approved. Ask whoever set up this connection to approve it again."
	case remedy == staleChoiceAskAdmin:
		return subject + " changed, and you can't approve it again yourself. Ask your administrator to finish setting it up or give you access."
	case remedy == staleChoiceReconnectThenAdmin, remedy == staleChoiceUnchecked:
		return subject + " changed since you approved it. Reconnect this gateway in your AI app and approve it again. If that doesn't help, ask your administrator."
	}
	return subject + " changed since you approved it. Reconnect this gateway in your AI app and approve it again."
}

// catalogConsentRefusal words a member whose approval no longer matches, without recording it.
func (s *Service) catalogConsentRefusal(ctx context.Context, logger *slog.Logger, gate *metaGateContext, member metaMember, consent catalogConsentError, named bool) (string, staleChoiceRemedy) {
	if consent.reason != consentRejectionAuthenticationChanged && consent.reason != consentRejectionConfigurationChanged {
		return consent.message, staleChoiceReconnect
	}
	remedy := s.catalogConsentRemedy(ctx, logger, gate, member)
	server := ""
	if named {
		server = member.slug
	}
	person := gate.authentication != nil && gate.authentication.subject.Kind == urn.SessionSubjectKindUser
	return catalogConsentMessage(server, consent.reason, remedy, person), remedy
}

// catalogApproval is one check of a member against its catalog; message and remedy are set when changed.
type catalogApproval struct {
	err     error
	changed bool
	message string
	remedy  staleChoiceRemedy
}

// checkCatalogApproval reads member's approval for status and words a changed one, recording nothing.
func (s *Service) checkCatalogApproval(ctx context.Context, logger *slog.Logger, gate *metaGateContext, member metaMember) catalogApproval {
	approval := catalogApproval{err: s.validateCatalogMember(ctx, gate, member, catalogCheckUnrecorded), changed: false, message: "", remedy: staleChoiceReconnect}
	if consent, ok := errors.AsType[catalogConsentError](approval.err); ok {
		approval.changed = true
		approval.message, approval.remedy = s.catalogConsentRefusal(ctx, logger, gate, member, consent, false)
	}
	return approval
}

// refuseCatalogConsentCall records and words a call refused because its approval no longer matches.
func (s *Service) refuseCatalogConsentCall(ctx context.Context, logger *slog.Logger, gate *metaGateContext, member metaMember, consent catalogConsentError, named bool) (string, staleChoiceRemedy) {
	message, remedy := s.catalogConsentRefusal(ctx, logger, gate, member, consent, named)
	s.recordMemberFailure(ctx, gate, member, uuid.Nil, consentRefusalHappened(remedy), mcpconnectionattempts.Detail(string(consent.reason)))
	return message, remedy
}

// memberConfiguration is one server's stored-configuration fingerprints.
type memberConfiguration struct {
	// hash covers the server's outbound issuer.
	hash string

	// typedHash leaves a proxied server's outbound issuer out.
	typedHash string
}

// forMode is the fingerprint compared in one enforcement mode.
func (c memberConfiguration) forMode(typed bool) string {
	if typed {
		return c.typedHash
	}
	return c.hash
}

// catalogMemberConfigurations returns each server's consent configuration
// fingerprints with its outbound issuer from the source the organization's
// flag makes authoritative, and the fingerprints from the other source for the
// re-consent forecast.
func (s *Service) catalogMemberConfigurations(ctx context.Context, organizationID string, ids []uuid.UUID) (map[uuid.UUID]memberConfiguration, map[uuid.UUID]memberConfiguration, error) {
	hashes := make(map[uuid.UUID]memberConfiguration, len(ids))
	others := make(map[uuid.UUID]memberConfiguration, len(ids))
	if len(ids) == 0 {
		return hashes, others, nil
	}
	rows, err := mcpserversrepo.New(s.db).ListMCPServerConsentConfigurations(ctx, mcpserversrepo.ListMCPServerConsentConfigurationsParams{OrganizationID: organizationID, McpServerIds: ids})
	if err != nil {
		return nil, nil, fmt.Errorf("read approved server configurations: %w", err)
	}
	fromAssociations := feature.UpstreamIssuerFromAssociations(ctx, s.features, organizationID)
	for _, row := range rows {
		column := memberConfiguration{hash: row.ConfigurationHash, typedHash: row.TypedConfigurationHash}
		association := memberConfiguration{hash: row.AssociationConfigurationHash, typedHash: row.TypedAssociationConfigurationHash}
		hashes[row.ID], others[row.ID] = column, association
		if fromAssociations {
			hashes[row.ID], others[row.ID] = association, column
		}
	}
	return hashes, others, nil
}

// validateCatalogMemberAuth rechecks the exact captured option; a registration
// is never used to infer a new selection.
func (s *Service) validateCatalogMemberAuth(ctx context.Context, endpoint *ResolvedMcpEndpoint, subject urn.SessionSubject, member connectionCatalogMember) error {
	if member.Auth.ClientID == uuid.Nil {
		resolved, err := s.resolveNoAuthChoice(withTypedConsentAuth(ctx), endpoint.OrganizationID, member.ServerID)
		if err != nil {
			return err
		}
		if enforcedCompatibility(resolved).outcome != authClientNoAuth || member.Auth.RegistrationID.Valid {
			return errConsentConfigurationChanged
		}
		return nil
	}
	resolved, err := s.resolveAuthClientChoiceForConsent(withTypedConsentAuth(ctx), endpoint.OrganizationID, member.ServerID, member.ProjectID, member.Auth.ClientID, subject)
	if err != nil {
		return err
	}
	resolved = enforcedCompatibility(resolved)
	if (resolved.outcome != authClientResolved && resolved.outcome != authClientLegacy) || resolved.clientID != member.Auth.ClientID || resolved.choice.clientID != member.Auth.RegistrationID {
		return errConsentConfigurationChanged
	}
	return nil
}
