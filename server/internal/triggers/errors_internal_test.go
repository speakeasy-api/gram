package triggers

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestToTriggerErrorMapsRateLimitToTooManyRequests(t *testing.T) {
	t.Parallel()

	err := toTriggerError(t.Context(), testenv.NewLogger(t), fmt.Errorf("%w: msteams dispatch rate limit exceeded", bgtriggers.ErrRateLimited), "process trigger webhook")

	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeRateLimitExceeded, shareable.Code)
}
