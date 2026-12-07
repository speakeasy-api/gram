package dcr_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

func TestIssuerAttachmentScopeOf(t *testing.T) {
	t.Parallel()

	project := uuid.NullUUID{UUID: uuid.New(), Valid: true}
	organization := pgtype.Text{String: "org_123", Valid: true}
	cases := []struct {
		name         string
		projectID    uuid.NullUUID
		organization pgtype.Text
		want         dcr.IssuerAttachmentScope
	}{
		{name: "project issuer", projectID: project, organization: pgtype.Text{}, want: dcr.IssuerAttachmentScopeProject},
		{name: "project takes precedence over organization", projectID: project, organization: organization, want: dcr.IssuerAttachmentScopeProject},
		{name: "organization issuer", projectID: uuid.NullUUID{}, organization: organization, want: dcr.IssuerAttachmentScopeOrganization},
		{name: "global issuer", projectID: uuid.NullUUID{}, organization: pgtype.Text{}, want: dcr.IssuerAttachmentScopeGlobal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := dcr.IssuerAttachmentScopeOf(tc.projectID, tc.organization)
			require.Equal(t, tc.want, got)
			// The scope is a metric dimension, so it must never carry an id.
			require.Contains(t, []string{"project", "organization", "global"}, string(got))
		})
	}
}
