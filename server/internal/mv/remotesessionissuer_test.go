package mv_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

func TestBuildRemoteSessionIssuerViewMetadataStatus(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	never := pgtype.Timestamptz{}
	earlier := conv.ToPGTimestamptz(now.Add(-time.Hour))
	later := conv.ToPGTimestamptz(now)
	retry := conv.ToPGText("https://idp.example.com/.well-known/oauth-authorization-server")

	cases := []struct {
		name         string
		fetchedAt    pgtype.Timestamptz
		errorAt      pgtype.Timestamptz
		retryURL     pgtype.Text
		fromMetadata bool
		reported     bool
	}{
		{name: "never read", fetchedAt: never, errorAt: never, fromMetadata: false, reported: false},
		{name: "read", fetchedAt: later, errorAt: never, fromMetadata: true, reported: false},
		{name: "never readable", fetchedAt: never, errorAt: later, fromMetadata: false, reported: true},
		{name: "no longer usable", fetchedAt: earlier, errorAt: later, fromMetadata: false, reported: true},
		{name: "briefly unreachable", fetchedAt: earlier, errorAt: later, retryURL: retry, fromMetadata: true, reported: true},
		{name: "read since the error", fetchedAt: later, errorAt: earlier, fromMetadata: true, reported: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			row := repo.RemoteSessionIssuer{MetadataFetchedAt: tc.fetchedAt, MetadataLastErrorAt: tc.errorAt, MetadataLastErrorUrl: tc.retryURL}
			if tc.errorAt.Valid {
				row.MetadataLastError = conv.ToPGText("could not be read")
			}
			view := mv.BuildRemoteSessionIssuerView(row)

			require.NotNil(t, view.EndpointsFromMetadata)
			require.Equal(t, tc.fromMetadata, *view.EndpointsFromMetadata)
			require.Equal(t, tc.reported, view.MetadataLastError != nil)
		})
	}
}
