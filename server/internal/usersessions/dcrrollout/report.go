// Package dcrrollout reports how an organization's inbound session issuers
// depend on Dynamic Client Registration (DCR), and changes their DCR admission
// mode, for staff moving organizations off DCR.
package dcrrollout

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const (
	// ActivityWindow is how recently a client must have had a session created
	// or used to count as active, and how far back registrations are counted.
	// Thirty days is the window the rollout's customer notices quote.
	ActivityWindow = 30 * 24 * time.Hour

	// MaxIssuers bounds the issuers one report or change covers. Organizations
	// own at most a few dozen; a larger report is marked truncated, and an
	// organization-wide change over more is refused rather than applied in
	// part.
	MaxIssuers = 500

	// MaxClientGroupsPerIssuer bounds the client name groups listed for one
	// issuer. Groups are ordered by activity, so the cut drops the least
	// active names; the issuer's counts still cover every group.
	MaxClientGroupsPerIssuer = 50

	// MaxClientNameLength is where client names are cut. /register bounds
	// only the request body, so a self-asserted name can run to tens of
	// kilobytes; a cut name ends in an ellipsis.
	MaxClientNameLength = 256

	// maxClientGroupRows bounds the grouped client rows one report reads: up
	// to MaxClientGroupsPerIssuer listed groups per issuer plus every active
	// DCR group the lockout check reads. Reaching it marks the report
	// incomplete, and disabling DCR from it is refused.
	maxClientGroupRows = 50000

	// maxCustomCIMDClients bounds the custom client ID metadata document URLs
	// one report reads for its catalog coverage check.
	maxCustomCIMDClients = 5000
)

// ClientKind is how an inbound session client came to exist.
type ClientKind string

const (
	// ClientKindDCR is a client that registered itself through /register.
	ClientKindDCR ClientKind = "dcr"

	// ClientKindOperator is a client an operator created through the
	// management API. It shares DCR's client ID shape and storage, and only
	// its creation audit entry tells it apart. Operator clients created
	// before 2026-11-20 have no such entry and are reported as DCR.
	ClientKindOperator ClientKind = "operator"

	// ClientKindCIMD is a client resolved from a client ID metadata document.
	ClientKindCIMD ClientKind = "cimd"

	// ClientKindFirstParty is a client Speakeasy provisions for itself: the
	// dashboard Inspect client and assistant workload clients.
	ClientKindFirstParty ClientKind = "first_party"
)

// CIMDCoverage is whether a DCR client's product could sign in with a client
// ID metadata document instead, once DCR is disabled.
type CIMDCoverage string

const (
	// CIMDCoverageNotApplicable marks a client that does not use DCR.
	CIMDCoverageNotApplicable CIMDCoverage = "not_applicable"

	// CIMDCoverageCatalog is a product with an enabled document in the AI
	// client catalog.
	CIMDCoverageCatalog CIMDCoverage = "catalog"

	// CIMDCoverageCustomURL is a product without an enabled catalog document
	// whose document the issuer admits as one of its own custom URLs.
	CIMDCoverageCustomURL CIMDCoverage = "custom_url"

	// CIMDCoverageNotInCatalog is a recognised product with no document the
	// catalog or the issuer admits.
	CIMDCoverageNotInCatalog CIMDCoverage = "not_in_catalog"

	// CIMDCoverageUnidentified is a client name no catalog product claims, so
	// staff must check it by hand.
	CIMDCoverageUnidentified CIMDCoverage = "unidentified"
)

// Warning is a reason disabling DCR on an issuer would leave new clients no
// automatic way to register. Clients already registered keep working, refresh included,
// because DCR admission governs only new registrations.
type Warning string

const (
	// WarningCIMDDisabled is an issuer whose CIMD admission is disabled, so
	// with DCR disabled no new client can sign in at all.
	WarningCIMDDisabled Warning = "cimd_disabled"

	// WarningPresetsCatalogGap is an issuer that admits only catalog CIMD
	// clients while some of its active DCR clients are not covered by a
	// catalog or custom document, so new sign-ins from those products would
	// fail.
	WarningPresetsCatalogGap Warning = "presets_catalog_gap"

	// WarningDCRModeUnrecognized is a stored DCR mode outside the enum. It
	// resolves to enabled.
	WarningDCRModeUnrecognized Warning = "dcr_mode_unrecognized"

	// WarningCIMDModeUnrecognized is a stored CIMD mode outside the enum. It
	// resolves to disabled.
	WarningCIMDModeUnrecognized Warning = "cimd_mode_unrecognized"
)

// Owner is the tier an issuer belongs to.
type Owner string

const (
	// OwnerProject is an issuer owned by one of the organization's projects.
	OwnerProject Owner = "project"

	// OwnerOrganization is an issuer owned by the organization itself.
	OwnerOrganization Owner = "organization"
)

// ClientCounts counts clients by kind.
type ClientCounts struct {
	// DCR counts clients registered through /register.
	DCR int

	// Operator counts clients operators created.
	Operator int

	// CIMD counts clients resolved from metadata documents.
	CIMD int

	// FirstParty counts clients Speakeasy provisioned for itself.
	FirstParty int
}

// ClientGroup is the live clients of one kind sharing one name on an issuer.
type ClientGroup struct {
	// Kind is how these clients came to exist.
	Kind ClientKind

	// Name is the self-asserted client name, untrusted third-party text, cut
	// to MaxClientNameLength characters and then ending in an ellipsis.
	Name string

	// Clients counts live clients in the group.
	Clients int

	// ActiveClients counts those with a session created or used in the window.
	ActiveClients int

	// LastActivityAt is the most recent session creation or use, nil when no
	// client in the group ever had a session.
	LastActivityAt *time.Time

	// ProductID is the AI client catalog product the name identifies, empty
	// when it identifies none or the group is not DCR.
	ProductID string

	// Coverage is whether the product could use CIMD instead of DCR.
	Coverage CIMDCoverage
}

// Issuer is one inbound session issuer's DCR usage.
type Issuer struct {
	// ID is the issuer's canonical ID.
	ID uuid.UUID

	// Slug is the issuer's slug, unique only within its owner.
	Slug string

	// Owner is the tier the issuer belongs to.
	Owner Owner

	// ProjectID is the owning project, set only for project issuers.
	ProjectID uuid.NullUUID

	// ProjectName is the owning project's name, empty for organization issuers.
	ProjectName string

	// ProjectSlug is the owning project's slug, empty for organization issuers.
	ProjectSlug string

	// UpdatedAt is when the issuer's settings last changed. A change's
	// fingerprint covers it, so any settings write since a preview makes the
	// preview stale.
	UpdatedAt time.Time

	// DCRModeStored is the stored DCR admission mode, nil when unset.
	DCRModeStored *string

	// DCRMode is the DCR admission mode in force.
	DCRMode dcr.Mode

	// DCRModeRecognized is false when the stored DCR mode is outside the enum.
	DCRModeRecognized bool

	// CIMDModeStored is the stored CIMD admission mode, nil when unset.
	CIMDModeStored *string

	// CIMDMode is the CIMD admission mode in force.
	CIMDMode admission.Mode

	// CIMDModeRecognized is false when the stored CIMD mode is outside the enum.
	CIMDModeRecognized bool

	// CustomCIMDClients counts the custom metadata document URLs the issuer
	// admits.
	CustomCIMDClients int

	// Clients counts live clients by kind.
	Clients ClientCounts

	// ActiveClients counts live clients by kind with a session created or used
	// in the window.
	ActiveClients ClientCounts

	// LastActivityAt is the most recent session creation or use by any of the
	// issuer's clients, nil when none ever had a session.
	LastActivityAt *time.Time

	// DCRRegistrations counts clients registered through /register in the
	// window, including ones deleted since.
	DCRRegistrations int

	// ClientGroups lists clients by kind and name, most active first.
	ClientGroups []ClientGroup

	// ClientGroupsTruncated reports groups beyond MaxClientGroupsPerIssuer.
	ClientGroupsTruncated bool

	// Warnings are reasons disabling DCR here would leave new clients no
	// automatic way to register, and stored modes outside their enums.
	Warnings []Warning
}

// Report is one organization's DCR usage.
type Report struct {
	// OrganizationID is the organization reported on.
	OrganizationID string

	// GeneratedAt is when the report was read.
	GeneratedAt time.Time

	// WindowStart is the start of the activity and registration window.
	WindowStart time.Time

	// Issuers are the organization's live issuers, ordered by ID.
	Issuers []Issuer

	// IssuersTruncated reports more than MaxIssuers issuers.
	IssuersTruncated bool

	// ClientsTruncated reports that the client or custom URL rows read
	// reached their cap, so the last issuers' counts and warnings may be
	// incomplete.
	ClientsTruncated bool
}

// clientLookup holds the values the client queries match operator-created
// and first-party clients on.
type clientLookup struct {
	firstPartyClientID   string
	clientSubjectType    string
	operatorCreateAction string
}

func newClientLookup() clientLookup {
	return clientLookup{
		firstPartyClientID:   usersessions.DashboardInspectClientID,
		clientSubjectType:    audit.UserSessionClientSubjectType(),
		operatorCreateAction: string(audit.ActionUserSessionClientCreate),
	}
}

// Describe reports the DCR usage of every live issuer the organization owns,
// directly or through its projects, or only of issuerID when it is set.
// catalog decides which products have a client ID metadata document.
func Describe(ctx context.Context, db repo.DBTX, catalog *aivendors.Snapshot, organizationID string, issuerID uuid.NullUUID, now time.Time) (Report, error) {
	q := repo.New(db)
	windowStart := now.Add(-ActivityWindow)
	report := Report{
		OrganizationID:   organizationID,
		GeneratedAt:      now,
		WindowStart:      windowStart,
		Issuers:          []Issuer{},
		IssuersTruncated: false,
		ClientsTruncated: false,
	}

	rows, err := q.ListDCRRolloutIssuers(ctx, repo.ListDCRRolloutIssuersParams{IssuerID: issuerID, OrganizationID: organizationID, LimitValue: MaxIssuers + 1})
	if err != nil {
		return Report{}, fmt.Errorf("list inbound session issuers: %w", err)
	}
	if len(rows) > MaxIssuers {
		rows = rows[:MaxIssuers]
		report.IssuersTruncated = true
	}
	if len(rows) == 0 {
		return report, nil
	}

	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	lookup := newClientLookup()
	window := conv.ToPGTimestamptz(windowStart)

	groups, err := q.ListDCRRolloutClientGroups(ctx, repo.ListDCRRolloutClientGroupsParams{
		WindowStart:          window,
		GroupsPerIssuer:      MaxClientGroupsPerIssuer,
		LimitValue:           maxClientGroupRows + 1,
		FirstPartyClientID:   lookup.firstPartyClientID,
		OrganizationID:       organizationID,
		ClientSubjectType:    lookup.clientSubjectType,
		OperatorCreateAction: lookup.operatorCreateAction,
		IssuerIds:            ids,
	})
	if err != nil {
		return Report{}, fmt.Errorf("list inbound session client groups: %w", err)
	}
	if len(groups) > maxClientGroupRows {
		groups = groups[:maxClientGroupRows]
		report.ClientsTruncated = true
	}

	registrations, err := q.CountDCRRolloutRegistrations(ctx, repo.CountDCRRolloutRegistrationsParams{
		IssuerIds:            ids,
		WindowStart:          window,
		FirstPartyClientID:   lookup.firstPartyClientID,
		OrganizationID:       organizationID,
		ClientSubjectType:    lookup.clientSubjectType,
		OperatorCreateAction: lookup.operatorCreateAction,
	})
	if err != nil {
		return Report{}, fmt.Errorf("count DCR registrations: %w", err)
	}

	custom, err := q.ListDCRRolloutCustomCIMDClients(ctx, repo.ListDCRRolloutCustomCIMDClientsParams{
		IssuerIds:      ids,
		OrganizationID: organizationID,
		LimitValue:     maxCustomCIMDClients + 1,
	})
	if err != nil {
		return Report{}, fmt.Errorf("list custom CIMD clients: %w", err)
	}
	if len(custom) > maxCustomCIMDClients {
		custom = custom[:maxCustomCIMDClients]
		report.ClientsTruncated = true
	}

	registrationsByIssuer := make(map[uuid.UUID]int, len(registrations))
	for _, row := range registrations {
		registrationsByIssuer[row.UserSessionIssuerID] = int(row.Registrations)
	}
	customProducts := make(map[uuid.UUID]map[string]struct{}, len(rows))
	customCounts := make(map[uuid.UUID]int, len(rows))
	for _, row := range custom {
		customCounts[row.UserSessionIssuerID]++
		if document, ok := catalog.CatalogDocument(row.ClientIDMetadataUri); ok {
			if customProducts[row.UserSessionIssuerID] == nil {
				customProducts[row.UserSessionIssuerID] = map[string]struct{}{}
			}
			customProducts[row.UserSessionIssuerID][document.ProductID] = struct{}{}
		}
	}
	groupsByIssuer := make(map[uuid.UUID][]repo.ListDCRRolloutClientGroupsRow, len(rows))
	for _, row := range groups {
		groupsByIssuer[row.UserSessionIssuerID] = append(groupsByIssuer[row.UserSessionIssuerID], row)
	}

	catalogProducts := catalogDocumentProducts(catalog)
	for _, row := range rows {
		issuer := newIssuer(row)
		issuer.CustomCIMDClients = customCounts[row.ID]
		issuer.DCRRegistrations = registrationsByIssuer[row.ID]
		for i, group := range groupsByIssuer[row.ID] {
			if i == 0 {
				// Every row carries its issuer's totals, which cover groups
				// the query left out.
				issuer.Clients = ClientCounts{DCR: int(group.IssuerDcrClients), Operator: int(group.IssuerOperatorClients), CIMD: int(group.IssuerCimdClients), FirstParty: int(group.IssuerFirstPartyClients)}
				issuer.ActiveClients = ClientCounts{DCR: int(group.IssuerActiveDcrClients), Operator: int(group.IssuerActiveOperatorClients), CIMD: int(group.IssuerActiveCimdClients), FirstParty: int(group.IssuerActiveFirstPartyClients)}
				issuer.LastActivityAt = conv.PtrFromPGTimestamptz(group.IssuerLastActivityAt)
				issuer.ClientGroupsTruncated = group.IssuerGroups > MaxClientGroupsPerIssuer
			}
			if group.IssuerRank > MaxClientGroupsPerIssuer {
				// An active DCR group past the listing cap, read only for the
				// lockout check.
				continue
			}
			kind := ClientKind(group.Kind)
			productID, coverage := "", CIMDCoverageNotApplicable
			if kind == ClientKindDCR {
				productID, coverage = cimdCoverage(catalog, catalogProducts, customProducts[row.ID], group.ClientName)
			}
			name := group.ClientName
			if group.NameTruncated {
				name += "…"
			}
			issuer.ClientGroups = append(issuer.ClientGroups, ClientGroup{
				Kind:           kind,
				Name:           name,
				Clients:        int(group.Clients),
				ActiveClients:  int(group.ActiveClients),
				LastActivityAt: conv.PtrFromPGTimestamptz(group.LastActivityAt),
				ProductID:      productID,
				Coverage:       coverage,
			})
		}
		issuer.Warnings = warnings(issuer, groupsByIssuer[row.ID], catalog, catalogProducts, customProducts[row.ID])
		report.Issuers = append(report.Issuers, issuer)
	}
	return report, nil
}

func newIssuer(row repo.ListDCRRolloutIssuersRow) Issuer {
	dcrMode, dcrRecognized := dcr.ResolveMode(row.DynamicClientRegistrationAdmissionMode.String, row.DynamicClientRegistrationAdmissionMode.Valid)
	cimdMode, cimdRecognized := admission.ResolveMode(row.ClientIDMetadataAdmissionMode.String, row.ClientIDMetadataAdmissionMode.Valid)
	owner := OwnerOrganization
	if row.ProjectID.Valid {
		owner = OwnerProject
	}
	return Issuer{
		ID:                    row.ID,
		Slug:                  row.Slug,
		Owner:                 owner,
		ProjectID:             row.ProjectID,
		ProjectName:           row.ProjectName.String,
		ProjectSlug:           row.ProjectSlug.String,
		UpdatedAt:             row.UpdatedAt.Time,
		DCRModeStored:         conv.FromPGText[string](row.DynamicClientRegistrationAdmissionMode),
		DCRMode:               dcrMode,
		DCRModeRecognized:     dcrRecognized,
		CIMDModeStored:        conv.FromPGText[string](row.ClientIDMetadataAdmissionMode),
		CIMDMode:              cimdMode,
		CIMDModeRecognized:    cimdRecognized,
		CustomCIMDClients:     0,
		Clients:               ClientCounts{DCR: 0, Operator: 0, CIMD: 0, FirstParty: 0},
		ActiveClients:         ClientCounts{DCR: 0, Operator: 0, CIMD: 0, FirstParty: 0},
		LastActivityAt:        nil,
		DCRRegistrations:      0,
		ClientGroups:          []ClientGroup{},
		ClientGroupsTruncated: false,
		Warnings:              []Warning{},
	}
}

// warnings lists why disabling DCR on the issuer would leave new clients no
// automatic way to register. It reads every client group, not just the listed ones.
func warnings(issuer Issuer, groups []repo.ListDCRRolloutClientGroupsRow, catalog *aivendors.Snapshot, catalogProducts, customProducts map[string]struct{}) []Warning {
	out := []Warning{}
	if !issuer.DCRModeRecognized {
		out = append(out, WarningDCRModeUnrecognized)
	}
	if !issuer.CIMDModeRecognized {
		out = append(out, WarningCIMDModeUnrecognized)
	}
	switch issuer.CIMDMode {
	case admission.ModeDisabled:
		out = append(out, WarningCIMDDisabled)
	case admission.ModePresets:
		for _, group := range groups {
			if ClientKind(group.Kind) != ClientKindDCR || group.ActiveClients == 0 {
				continue
			}
			if _, coverage := cimdCoverage(catalog, catalogProducts, customProducts, group.ClientName); coverage != CIMDCoverageCatalog && coverage != CIMDCoverageCustomURL {
				out = append(out, WarningPresetsCatalogGap)
				break
			}
		}
	case admission.ModeReporting, admission.ModeOpen:
		// Both admit every spec-valid CIMD client.
	}
	return out
}

// catalogDocumentProducts is the set of products with an enabled catalog
// document.
func catalogDocumentProducts(catalog *aivendors.Snapshot) map[string]struct{} {
	products := map[string]struct{}{}
	for _, preset := range catalog.Catalog() {
		if preset.Enabled {
			products[preset.ProductID] = struct{}{}
		}
	}
	return products
}

// cimdCoverage identifies a DCR client's product from its name and reports
// whether the catalog or the issuer's custom URLs admit a document for it.
func cimdCoverage(catalog *aivendors.Snapshot, catalogProducts, customProducts map[string]struct{}, name string) (string, CIMDCoverage) {
	identity, ok := catalog.Identify(name)
	if !ok {
		return "", CIMDCoverageUnidentified
	}
	if _, ok := catalogProducts[identity.ProductID]; ok {
		return identity.ProductID, CIMDCoverageCatalog
	}
	if _, ok := customProducts[identity.ProductID]; ok {
		return identity.ProductID, CIMDCoverageCustomURL
	}
	return identity.ProductID, CIMDCoverageNotInCatalog
}
