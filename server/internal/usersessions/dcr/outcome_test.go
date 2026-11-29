package dcr_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

func TestInvalidReason(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		code string
		want dcr.Reason
	}{
		{name: "client metadata", code: "invalid_client_metadata", want: dcr.ReasonInvalidClientMetadata},
		{name: "redirect uri", code: "invalid_redirect_uri", want: dcr.ReasonInvalidRedirectURI},
		{name: "software statement folds into other", code: "invalid_software_statement", want: dcr.ReasonInvalidOther},
		{name: "unknown code folds into other", code: "made_up_code", want: dcr.ReasonInvalidOther},
		{name: "empty code folds into other", code: "", want: dcr.ReasonInvalidOther},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tc.want, dcr.InvalidReason(tc.code))
		})
	}
}
