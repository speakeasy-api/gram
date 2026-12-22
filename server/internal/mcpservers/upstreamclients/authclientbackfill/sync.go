package authclientbackfill

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The credential source kinds an MCP server can be backed by.
const (
	SourceKindRemote   = "remote"
	SourceKindTunneled = "tunneled"
)

// ErrSourceNotFound reports a source outside the organization.
var ErrSourceNotFound = errors.New("credential source not found in organization")

// LockRemoteSource takes a source's row lock, so a caller that locks one of the
// source's MCP servers can take it first and keep every path's lock order
// source-then-server. ErrSourceNotFound means the source is not the
// organization's.
func LockRemoteSource(ctx context.Context, tx pgx.Tx, organizationID string, sourceID uuid.UUID) error {
	return lockSource(ctx, tx, organizationID, SourceKindRemote, sourceID)
}

// LockTunneledSource is LockRemoteSource for a tunneled source.
func LockTunneledSource(ctx context.Context, tx pgx.Tx, organizationID string, sourceID uuid.UUID) error {
	return lockSource(ctx, tx, organizationID, SourceKindTunneled, sourceID)
}

func lockSource(ctx context.Context, tx pgx.Tx, organizationID, kind string, sourceID uuid.UUID) error {
	if organizationID == "" || sourceID == uuid.Nil {
		return errors.New("lock credential source: no tenant scope")
	}
	q := New(tx)
	var err error
	switch kind {
	case SourceKindRemote:
		_, err = q.LockRemoteCredentialSource(ctx, LockRemoteCredentialSourceParams{OrganizationID: organizationID, SourceID: sourceID})
	case SourceKindTunneled:
		_, err = q.LockTunneledCredentialSource(ctx, LockTunneledCredentialSourceParams{OrganizationID: organizationID, SourceID: sourceID})
	default:
		return fmt.Errorf("lock credential source: unknown source kind %q", kind)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSourceNotFound
	}
	if err != nil {
		return fmt.Errorf("lock %s source %s: %w", kind, sourceID, err)
	}
	return nil
}
