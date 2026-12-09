package risk

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// failingDB answers every query with err, standing in for a database or
// transcript read that fails.
type failingDB struct{ err error }

func (d failingDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, d.err
}

func (d failingDB) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, d.err }

func (d failingDB) QueryRow(context.Context, string, ...any) pgx.Row { return failingRow(d) }

func (d failingDB) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	return 0, d.err
}

type failingRow struct{ err error }

func (r failingRow) Scan(...any) error { return r.err }

func TestLoadAnchorStrictSeparatesGoneFromUnreadable(t *testing.T) {
	t.Parallel()

	unreadable := errors.New("transcript did not open")
	cases := []struct {
		name    string
		row     chrepo.RiskFindingUnmaskRow
		dbErr   error
		wantErr error
	}{
		{name: "deleted message", row: chrepo.RiskFindingUnmaskRow{ChatMessageID: uuid.NewString()}, dbErr: pgx.ErrNoRows, wantErr: nil},
		{name: "unreadable message", row: chrepo.RiskFindingUnmaskRow{ChatMessageID: uuid.NewString()}, dbErr: unreadable, wantErr: unreadable},
		{name: "deleted content part", row: chrepo.RiskFindingUnmaskRow{ContentPartID: uuid.NewString()}, dbErr: pgx.ErrNoRows, wantErr: nil},
		{name: "unreadable content part", row: chrepo.RiskFindingUnmaskRow{ContentPartID: uuid.NewString()}, dbErr: unreadable, wantErr: unreadable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewRevealMatcher(testenv.NewLogger(t), failingDB{err: tc.dbErr}, nil, nil)

			anchor, err := m.LoadAnchorStrict(t.Context(), uuid.New(), &tc.row)
			require.Equal(t, RevealAnchor{}, anchor)
			if tc.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.wantErr)
			}

			// The best-effort load the unmask endpoint uses still answers
			// with an empty anchor either way.
			require.Equal(t, RevealAnchor{}, m.LoadAnchor(t.Context(), uuid.New(), &tc.row))
		})
	}
}
