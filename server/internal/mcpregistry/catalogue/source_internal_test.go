package catalogue

import (
	"context"
	"net/url"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ReadSnapshotForTest reads a snapshot, calling inTx inside its transaction
// so tests can check the transaction's mode.
func ReadSnapshotForTest(ctx context.Context, db *pgxpool.Pool, assetBase *url.URL, inTx func(pgx.Tx) error) (*Snapshot, error) {
	return readSnapshot(ctx, db, assetBase, inTx)
}
