package dcrrollout_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcrrollout"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

var staffActor = dcrrollout.Actor{Principal: urn.NewPrincipal(urn.PrincipalTypeUser, "staff-subject"), DisplayName: new("Staff Member")}

func everyIssuer(f fixture, mode dcr.Mode) dcrrollout.Change {
	return dcrrollout.Change{OrganizationID: f.organizationID, IssuerID: uuid.NullUUID{}, Mode: mode}
}

func oneIssuer(f fixture, id uuid.UUID, mode dcr.Mode) dcrrollout.Change {
	return dcrrollout.Change{OrganizationID: f.organizationID, IssuerID: uuid.NullUUID{UUID: id, Valid: true}, Mode: mode}
}

// apply runs Apply in its own committed transaction.
func apply(t *testing.T, f fixture, change dcrrollout.Change, fingerprint string) (dcrrollout.Plan, error) {
	t.Helper()
	tx, err := f.conn.Begin(t.Context()) //nolint:glint // notestingrawsql: Apply runs in the caller's transaction
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(t.Context()) }()
	plan, err := dcrrollout.Apply(t.Context(), tx, audit.NewLogger(), staffActor, testCatalog(), change, fingerprint, f.now)
	if err != nil {
		return plan, err //nolint:wrapcheck // Tests assert Apply's own errors.
	}
	require.NoError(t, tx.Commit(t.Context()))
	return plan, nil
}

func storedDCRMode(t *testing.T, f fixture, id uuid.UUID) *string {
	t.Helper()
	issuer, err := repo.New(f.conn).GetUserSessionIssuerByID(t.Context(), repo.GetUserSessionIssuerByIDParams{ID: id, ProjectID: uuid.Nil, OrganizationID: f.organizationID})
	if err != nil {
		issuer, err = repo.New(f.conn).GetProjectUserSessionIssuerByID(t.Context(), repo.GetProjectUserSessionIssuerByIDParams{ID: id, ProjectID: f.projectID})
	}
	require.NoError(t, err)
	return conv.FromPGText[string](issuer.DynamicClientRegistrationAdmissionMode)
}

func TestApplyDisablesEveryIssuerAndRecordsAudit(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	projectIssuer := f.projectIssuer(t, f.projectID, "mcp")
	organizationIssuer := f.organizationIssuer(t, "default")
	f.setDCRMode(t, organizationIssuer, conv.ToPGText(string(dcr.ModeEnabled)))
	f.setCIMDMode(t, projectIssuer, f.projectID, string(admission.ModeDisabled))

	plan, err := dcrrollout.Preview(t.Context(), f.conn, testCatalog(), everyIssuer(f, dcr.ModeDisabled), f.now)
	require.NoError(t, err)
	require.Len(t, plan.Issuers, 2)
	require.NotEmpty(t, plan.Fingerprint)
	for _, issuer := range plan.Issuers {
		require.True(t, issuer.Changed)
		require.Equal(t, dcr.ModeEnabled, issuer.Before)
		require.Equal(t, dcr.ModeDisabled, issuer.After)
		if issuer.ID == projectIssuer {
			require.Nil(t, issuer.BeforeStored)
			require.Equal(t, []dcrrollout.Warning{dcrrollout.WarningCIMDDisabled}, issuer.Warnings)
		} else {
			require.Equal(t, new(string(dcr.ModeEnabled)), issuer.BeforeStored)
			require.Empty(t, issuer.Warnings)
		}
	}

	before, err := audittest.AuditLogCountByAction(t.Context(), f.conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)

	applied, err := apply(t, f, everyIssuer(f, dcr.ModeDisabled), plan.Fingerprint)
	require.NoError(t, err)
	require.Len(t, applied.Issuers, 2)
	for i, issuer := range applied.Issuers {
		require.True(t, issuer.Changed)
		require.Equal(t, dcr.ModeDisabled, issuer.After)
		require.Equal(t, plan.Issuers[i].Warnings, issuer.Warnings, "the receipt repeats the warnings rechecked under the locks")
	}
	require.Equal(t, new(string(dcr.ModeDisabled)), storedDCRMode(t, f, projectIssuer))
	require.Equal(t, new(string(dcr.ModeDisabled)), storedDCRMode(t, f, organizationIssuer))

	after, err := audittest.AuditLogCountByAction(t.Context(), f.conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)
	require.Equal(t, before+2, after, "one audit entry per changed issuer")

	entry, err := audittest.LatestAuditLogByActionAndSubject(t.Context(), f.conn, audit.ActionUserSessionIssuerUpdate, projectIssuer.String())
	require.NoError(t, err)
	require.Equal(t, "staff-subject", entry.ActorID)
	beforeSnapshot, err := audittest.DecodeAuditData(entry.BeforeSnapshot)
	require.NoError(t, err)
	afterSnapshot, err := audittest.DecodeAuditData(entry.AfterSnapshot)
	require.NoError(t, err)
	require.Equal(t, string(dcr.ModeEnabled), beforeSnapshot["DynamicClientRegistrationAdmissionMode"])
	require.Equal(t, string(dcr.ModeDisabled), afterSnapshot["DynamicClientRegistrationAdmissionMode"])
	require.Equal(t, string(admission.ModeDisabled), afterSnapshot["ClientIDMetadataAdmissionMode"], "other settings are left as stored")
}

func TestApplyRefusesAReusedPreview(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.projectIssuer(t, f.projectID, "mcp")

	plan, err := dcrrollout.Preview(t.Context(), f.conn, testCatalog(), everyIssuer(f, dcr.ModeDisabled), f.now)
	require.NoError(t, err)
	_, err = apply(t, f, everyIssuer(f, dcr.ModeDisabled), plan.Fingerprint)
	require.NoError(t, err)

	_, err = apply(t, f, everyIssuer(f, dcr.ModeDisabled), plan.Fingerprint)
	require.ErrorIs(t, err, dcrrollout.ErrStale, "the stored mode no longer matches the preview")
}

func TestApplyRefusesAnIssuerAddedSincePreview(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.projectIssuer(t, f.projectID, "mcp")

	plan, err := dcrrollout.Preview(t.Context(), f.conn, testCatalog(), everyIssuer(f, dcr.ModeDisabled), f.now)
	require.NoError(t, err)
	added := f.organizationIssuer(t, "default")

	_, err = apply(t, f, everyIssuer(f, dcr.ModeDisabled), plan.Fingerprint)
	require.ErrorIs(t, err, dcrrollout.ErrStale)
	require.Nil(t, storedDCRMode(t, f, added))
}

func TestApplyRefusesAFingerprintForAnotherMode(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.projectIssuer(t, f.projectID, "mcp")

	plan, err := dcrrollout.Preview(t.Context(), f.conn, testCatalog(), everyIssuer(f, dcr.ModeEnabled), f.now)
	require.NoError(t, err)
	_, err = apply(t, f, everyIssuer(f, dcr.ModeDisabled), plan.Fingerprint)
	require.ErrorIs(t, err, dcrrollout.ErrStale)
}

func TestApplyOneIssuerLeavesTheOthers(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	target := f.projectIssuer(t, f.projectID, "mcp")
	other := f.organizationIssuer(t, "default")

	plan, err := dcrrollout.Preview(t.Context(), f.conn, testCatalog(), oneIssuer(f, target, dcr.ModeDisabled), f.now)
	require.NoError(t, err)
	require.Len(t, plan.Issuers, 1)
	require.Equal(t, target, plan.Issuers[0].ID)
	require.Equal(t, dcrrollout.OwnerProject, plan.Issuers[0].Owner)

	_, err = apply(t, f, oneIssuer(f, target, dcr.ModeDisabled), plan.Fingerprint)
	require.NoError(t, err)
	require.Equal(t, new(string(dcr.ModeDisabled)), storedDCRMode(t, f, target))
	require.Nil(t, storedDCRMode(t, f, other))
}

func TestApplyReversesAChange(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.organizationIssuer(t, "default")
	f.setDCRMode(t, issuerID, conv.ToPGText(string(dcr.ModeDisabled)))

	plan, err := dcrrollout.Preview(t.Context(), f.conn, testCatalog(), oneIssuer(f, issuerID, dcr.ModeEnabled), f.now)
	require.NoError(t, err)
	require.Equal(t, dcr.ModeDisabled, plan.Issuers[0].Before)
	require.Empty(t, plan.Issuers[0].Warnings, "enabling DCR stops no client")

	applied, err := apply(t, f, oneIssuer(f, issuerID, dcr.ModeEnabled), plan.Fingerprint)
	require.NoError(t, err)
	require.Equal(t, dcr.ModeEnabled, applied.Issuers[0].After)
	require.Equal(t, new(string(dcr.ModeEnabled)), storedDCRMode(t, f, issuerID))
}

func TestApplySkipsAnIssuerAlreadyInTheMode(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.projectIssuer(t, f.projectID, "mcp")
	f.setDCRMode(t, issuerID, conv.ToPGText(string(dcr.ModeDisabled)))

	plan, err := dcrrollout.Preview(t.Context(), f.conn, testCatalog(), oneIssuer(f, issuerID, dcr.ModeDisabled), f.now)
	require.NoError(t, err)
	require.False(t, plan.Issuers[0].Changed)

	before, err := audittest.AuditLogCountByAction(t.Context(), f.conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)
	applied, err := apply(t, f, oneIssuer(f, issuerID, dcr.ModeDisabled), plan.Fingerprint)
	require.NoError(t, err)
	require.False(t, applied.Issuers[0].Changed)
	after, err := audittest.AuditLogCountByAction(t.Context(), f.conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)
	require.Equal(t, before, after, "an unchanged issuer records no audit entry")
}

func TestPreviewRefusesAnotherOrganizationsIssuer(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.projectIssuer(t, f.projectID, "mcp")
	other := fixture{conn: f.conn, organizationID: createOrganization(t, f.conn), projectID: uuid.Nil, now: f.now}
	other.projectID = createProject(t, f.conn, other.organizationID)
	foreign := other.projectIssuer(t, other.projectID, "foreign")

	_, err := dcrrollout.Preview(t.Context(), f.conn, testCatalog(), oneIssuer(f, foreign, dcr.ModeDisabled), f.now)
	require.ErrorIs(t, err, dcrrollout.ErrIssuerNotFound)

	_, err = apply(t, f, oneIssuer(f, foreign, dcr.ModeDisabled), "any")
	require.ErrorIs(t, err, dcrrollout.ErrIssuerNotFound)
	require.Nil(t, storedDCRMode(t, other, foreign))
}

func TestPreviewRefusesAnOrganizationWithoutIssuers(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	_, err := dcrrollout.Preview(t.Context(), f.conn, testCatalog(), everyIssuer(f, dcr.ModeDisabled), f.now)
	require.ErrorIs(t, err, dcrrollout.ErrNoIssuers)
}

func TestPreviewRefusesAnInvalidMode(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.projectIssuer(t, f.projectID, "mcp")
	_, err := dcrrollout.Preview(t.Context(), f.conn, testCatalog(), everyIssuer(f, dcr.Mode("off")), f.now)
	require.ErrorIs(t, err, dcrrollout.ErrInvalidMode)
	_, err = apply(t, f, everyIssuer(f, dcr.Mode("off")), "any")
	require.ErrorIs(t, err, dcrrollout.ErrInvalidMode)
}

func TestApplyRefusesAPreviewAfterAChangeWasReverted(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.projectIssuer(t, f.projectID, "mcp")
	f.setDCRMode(t, issuerID, conv.ToPGText(string(dcr.ModeEnabled)))

	original := previewOne(t, f, issuerID, dcr.ModeDisabled)
	_, err := apply(t, f, oneIssuer(f, issuerID, dcr.ModeDisabled), original.Fingerprint)
	require.NoError(t, err)
	reversal := previewOne(t, f, issuerID, dcr.ModeEnabled)
	_, err = apply(t, f, oneIssuer(f, issuerID, dcr.ModeEnabled), reversal.Fingerprint)
	require.NoError(t, err)
	require.Equal(t, new(string(dcr.ModeEnabled)), storedDCRMode(t, f, issuerID), "the stored mode is back where the first preview read it")

	_, err = apply(t, f, oneIssuer(f, issuerID, dcr.ModeDisabled), original.Fingerprint)
	require.ErrorIs(t, err, dcrrollout.ErrStale, "a retry of the first preview does not undo the reversal")
}

func TestApplyRefusesWhenCIMDModeChangedSincePreview(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.projectIssuer(t, f.projectID, "mcp")
	plan := previewOne(t, f, issuerID, dcr.ModeDisabled)
	require.Empty(t, plan.Issuers[0].Warnings)

	_, err := repo.New(f.conn).UpdateUserSessionIssuer(t.Context(), repo.UpdateUserSessionIssuerParams{
		Slug:                                   pgtype.Text{},
		AuthnChallengeMode:                     pgtype.Text{},
		SessionDuration:                        pgtype.Interval{},
		SessionInactivityTimeoutSeconds:        pgtype.Int4{},
		ClientIDMetadataAdmissionMode:          conv.ToPGText(string(admission.ModeDisabled)),
		AllowedRedirectHosts:                   nil,
		DynamicClientRegistrationAdmissionMode: pgtype.Text{},
		ID:                                     issuerID,
		ProjectID:                              f.projectID,
	})
	require.NoError(t, err)

	_, err = apply(t, f, oneIssuer(f, issuerID, dcr.ModeDisabled), plan.Fingerprint)
	require.ErrorIs(t, err, dcrrollout.ErrStale, "the preview's warnings no longer describe the issuer")
	require.Nil(t, storedDCRMode(t, f, issuerID))
}

func previewOne(t *testing.T, f fixture, issuerID uuid.UUID, mode dcr.Mode) dcrrollout.Plan {
	t.Helper()
	plan, err := dcrrollout.Preview(t.Context(), f.conn, testCatalog(), oneIssuer(f, issuerID, mode), f.now)
	require.NoError(t, err)
	return plan
}

func TestApplyRefusesAOneIssuerPreviewReplayedForEveryIssuer(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.projectIssuer(t, f.projectID, "mcp")
	plan := previewOne(t, f, issuerID, dcr.ModeDisabled)

	_, err := apply(t, f, everyIssuer(f, dcr.ModeDisabled), plan.Fingerprint)
	require.ErrorIs(t, err, dcrrollout.ErrStale, "the same single issuer, but a different scope")
	require.Nil(t, storedDCRMode(t, f, issuerID))
}

func TestApplyRefusesADisableWhoseWarningsChangedSincePreview(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.projectIssuer(t, f.projectID, "mcp")
	f.setCIMDMode(t, issuerID, f.projectID, string(admission.ModePresets))
	clientID := f.client(t, issuerID, "Uncatalogued Agent")

	plan := previewOne(t, f, issuerID, dcr.ModeDisabled)
	require.Empty(t, plan.Issuers[0].Warnings, "an inactive client is not locked out")

	// The client becomes active without any change to the issuer itself.
	f.session(t, clientID, daysAgo(f.now, 1), nil)

	_, err := apply(t, f, oneIssuer(f, issuerID, dcr.ModeDisabled), plan.Fingerprint)
	require.ErrorIs(t, err, dcrrollout.ErrStale, "the warning that appeared was never shown")
	require.Nil(t, storedDCRMode(t, f, issuerID))
}

func TestEnablingAnUnsetIssuerChangesNothing(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.projectIssuer(t, f.projectID, "mcp")

	// Enabling reads no report, so it needs no catalog.
	plan, err := dcrrollout.Preview(t.Context(), f.conn, nil, oneIssuer(f, issuerID, dcr.ModeEnabled), f.now)
	require.NoError(t, err)
	require.False(t, plan.Issuers[0].Changed, "unset already resolves to enabled")

	before, err := audittest.AuditLogCountByAction(t.Context(), f.conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)
	tx, err := f.conn.Begin(t.Context()) //nolint:glint // notestingrawsql: Apply runs in the caller's transaction
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(t.Context()) }()
	applied, err := dcrrollout.Apply(t.Context(), tx, audit.NewLogger(), staffActor, nil, oneIssuer(f, issuerID, dcr.ModeEnabled), plan.Fingerprint, f.now)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(t.Context()))
	require.False(t, applied.Issuers[0].Changed)
	require.Nil(t, storedDCRMode(t, f, issuerID), "the mode stays unset")
	after, err := audittest.AuditLogCountByAction(t.Context(), f.conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)
	require.Equal(t, before, after, "no update means no audit entry")
}
