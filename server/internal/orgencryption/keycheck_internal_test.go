package orgencryption

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/thirdparty/gcp/gcpkms"
)

func TestKeyCheckError_SeparatesKeyProblemsFromOutages(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		reason    gcpkms.VerifyReason
		want      error
		permanent bool
	}{
		{reason: gcpkms.ReasonPermissionDenied, want: ErrInvalidKey, permanent: true},
		{reason: gcpkms.ReasonKeyNotFound, want: ErrInvalidKey, permanent: true},
		{reason: gcpkms.ReasonKeyUnusable, want: ErrInvalidKey, permanent: true},
		{reason: gcpkms.ReasonInvalidResourceName, want: ErrInvalidKey, permanent: true},
		{reason: gcpkms.ReasonUnavailable, want: ErrKMSUnavailable, permanent: false},
		{reason: gcpkms.ReasonRoundTripFailed, want: ErrKeyCheckFailed, permanent: false},
		{reason: gcpkms.ReasonUnexpected, want: ErrKeyCheckFailed, permanent: false},
	} {
		t.Run(string(tc.reason), func(t *testing.T) {
			t.Parallel()

			err := keyCheckError(gcpkms.VerifyResult{Verified: false, Reason: tc.reason, Detail: "detail"})
			require.ErrorIs(t, err, tc.want)
			require.Equal(t, tc.permanent, permanentKeyFailure(err), "only a key or access problem suspends or rolls back")
		})
	}
}

func TestKeyCheckError_NilWhenVerified(t *testing.T) {
	t.Parallel()

	require.NoError(t, keyCheckError(gcpkms.VerifyResult{Verified: true, Reason: gcpkms.ReasonVerified}))
}
