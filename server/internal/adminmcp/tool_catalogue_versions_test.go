package adminmcp

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
)

// fakeCatalogueVersions moves every named server from 1.0.0 to 2.0.0 unless
// told to fail.
type fakeCatalogueVersions struct {
	prepareErr error
	applyErr   error
	applied    []remotemcp.VersionMoveTarget
}

func (f *fakeCatalogueVersions) ListVersionInstalls(context.Context, remotemcp.VersionInstallQuery) ([]remotemcp.VersionInstall, bool, error) {
	return nil, false, nil
}

func (f *fakeCatalogueVersions) PrepareVersionMove(context.Context, string, string, string) (remotemcp.VersionMovePlan, error) {
	var plan remotemcp.VersionMovePlan
	return plan, f.prepareErr
}

func (f *fakeCatalogueVersions) ApplyVersionMoveTx(_ context.Context, _ pgx.Tx, _ remotemcp.VersionMovePlan, target remotemcp.VersionMoveTarget) (*remotemcp.VersionMove, error) {
	f.applied = append(f.applied, target)
	if f.applyErr != nil {
		return nil, f.applyErr
	}
	move := &remotemcp.VersionMove{Servers: nil}
	for _, id := range target.ServerIDs {
		move.Servers = append(move.Servers, remotemcp.MovedServer{
			ServerID: id, Moved: true, BeforeURL: "https://mcp.example.test/v1", AfterURL: "https://mcp.example.test/v2",
			BeforeVersion: "1.0.0", AfterVersion: "2.0.0",
		})
	}
	return move, nil
}

func newCatalogueVersionMoveWriter(f writeFixture, versions *fakeCatalogueVersions) *catalogueVersionMoveWriter {
	return &catalogueVersionMoveWriter{runner: f.runner, versions: versions, writes: WriteConfig{Enabled: true}}
}

func moveInput(organizationID string, projectID uuid.UUID, serverIDs ...string) MoveCatalogueVersionInstallsInput {
	return MoveCatalogueVersionInstallsInput{
		OrganizationID: organizationID, ProjectID: projectID.String(), RegistrySpecifier: "com.example/mcp",
		FromVersion: "1.0.0", ToVersion: "2.0.0", ServerIDs: serverIDs,
	}
}

func TestCatalogueVersionMoveApplies(t *testing.T) {
	t.Parallel()
	f := newWriteFixture(t, "admin_mcp_catalogue_version_move")
	versions := &fakeCatalogueVersions{}
	writer := newCatalogueVersionMoveWriter(f, versions)
	ctx := writeContext(t, f)
	projectID := seedRedeployProject(t, f, f.orgA, "catalogue-move")
	server := uuid.NewString()

	receipt, err := writer.apply(ctx, moveInput(f.orgA, projectID, server, server))
	require.NoError(t, err)
	require.Equal(t, catalogueVersionMoveSideEffects, receipt.SideEffects)
	require.Equal(t, []MovedCatalogueServer{{
		ServerID: server, Moved: true, BeforeURL: "https://mcp.example.test/v1", AfterURL: "https://mcp.example.test/v2",
		BeforeVersion: "1.0.0", AfterVersion: "2.0.0",
	}}, receipt.Servers, "a repeated server ID is moved once")

	require.Len(t, versions.applied, 1)
	staff, ok := contextvalues.GetAdminAuthContext(ctx)
	require.True(t, ok)
	require.Equal(t, staff.OIDCSubject, versions.applied[0].Actor.ID)
	require.Equal(t, f.orgA, versions.applied[0].OrganizationID)
	require.Equal(t, projectID, versions.applied[0].ProjectID)
	require.Equal(t, 1, countWriteEvents(t, f.db, OperationMoveCatalogueVersionInstalls, f.orgA, "executed"))
}

func TestCatalogueVersionMoveRejectsInexactInput(t *testing.T) {
	t.Parallel()
	f := newWriteFixture(t, "admin_mcp_catalogue_version_move_input")
	versions := &fakeCatalogueVersions{}
	writer := newCatalogueVersionMoveWriter(f, versions)
	ctx := writeContext(t, f)
	projectID := seedRedeployProject(t, f, f.orgA, "catalogue-input")
	server := uuid.NewString()
	tooMany := make([]string, maxCatalogueVersionMove+1)
	for i := range tooMany {
		tooMany[i] = uuid.NewString()
	}

	slugProject := moveInput(f.orgA, projectID, server)
	slugProject.ProjectID = "catalogue-input"
	spacedVersion := moveInput(f.orgA, projectID, server)
	spacedVersion.ToVersion = "2.0.0 "
	for name, input := range map[string]MoveCatalogueVersionInstallsInput{
		"padded organization": moveInput(" "+f.orgA, projectID, server),
		"project slug":        slugProject,
		"spaced version":      spacedVersion,
		"no servers":          moveInput(f.orgA, projectID),
		"too many servers":    moveInput(f.orgA, projectID, tooMany...),
		"server name":         moveInput(f.orgA, projectID, "linear"),
	} {
		_, err := writer.apply(ctx, input)
		require.Error(t, err, name)
	}
	require.Empty(t, versions.applied)
}

func TestCatalogueVersionMoveRefusals(t *testing.T) {
	t.Parallel()
	f := newWriteFixture(t, "admin_mcp_catalogue_version_move_refusals")
	ctx := writeContext(t, f)
	projectID := seedRedeployProject(t, f, f.orgA, "catalogue-refusals")
	input := moveInput(f.orgA, projectID, uuid.NewString())

	unsafe := &fakeCatalogueVersions{prepareErr: errors.New("sign-in settings differ between the versions (supportsDcr)")}
	_, err := newCatalogueVersionMoveWriter(f, unsafe).apply(ctx, input)
	require.ErrorContains(t, err, "supportsDcr")
	require.Empty(t, unsafe.applied, "an unsafe move never opens the write")
	require.Equal(t, 1, countWriteEvents(t, f.db, OperationMoveCatalogueVersionInstalls, f.orgA, "failed"))

	stale := &fakeCatalogueVersions{applyErr: fmt.Errorf("%w: %s", remotemcp.ErrNotOnVersion, "server")}
	_, err = newCatalogueVersionMoveWriter(f, stale).apply(ctx, input)
	require.ErrorIs(t, err, ErrStaleState)
	require.Equal(t, 2, countWriteEvents(t, f.db, OperationMoveCatalogueVersionInstalls, f.orgA, "failed"))
}
