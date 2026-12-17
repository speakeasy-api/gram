package orgencryption

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCoverageKind_ClassifiesEveryRegisteredUseCase(t *testing.T) {
	t.Parallel()

	for _, useCase := range registeredUseCases {
		require.NotEmpty(t, useCase.coverageKind(), "use case %q needs a coverage kind", useCase)
	}
}

func TestCoverageKind_AlwaysOrgKMSUseCasesAreNeverFullyCovered(t *testing.T) {
	t.Parallel()

	for _, useCase := range registeredUseCases {
		if useCase.AlwaysOrgKMS() {
			require.Equal(t, CoverageKindOrgKeyNewValues, useCase.coverageKind(), "use case %q may keep platform-key copies nothing counts", useCase)

		}
	}
}

func TestCoverageKind_TransitionUseCasesAllowTransitions(t *testing.T) {
	t.Parallel()

	for _, useCase := range registeredUseCases {
		if useCase.coverageKind() != CoverageKindTransition {
			continue
		}
		require.NoError(t, useCase.validateTransition(), "use case %q reports transition coverage, so Transitions.List must report it", useCase)
	}
}
