package orgencryptionapi

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestDomainError_KeepsKeyCheckOutcomesApart(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err  error
		code oops.Code
	}{
		{err: orgencryption.ErrInvalidKey, code: oops.CodeBadRequest},
		{err: orgencryption.ErrKMSUnavailable, code: oops.CodeUnavailable},
		{err: orgencryption.ErrKeyCheckFailed, code: oops.CodeUnexpected},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			t.Parallel()

			err := domainError(t.Context(), testenv.NewLogger(t), fmt.Errorf("%w: key failed verification", tc.err))
			var shareable *oops.ShareableError
			require.ErrorAs(t, err, &shareable)
			require.Equal(t, tc.code, shareable.Code)
		})
	}
}
