package orgencryption

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
)

// CoverageKind says how a use case's values come to be protected by the
// organization's key.
type CoverageKind string

const (
	// CoverageKindOrgKeyOnly means every value is sealed with the
	// organization's key; none was ever sealed with the platform key.
	CoverageKindOrgKeyOnly CoverageKind = "org_key_only"

	// CoverageKindTransition means values move from the platform key to the
	// organization's key through transition states, and are fully protected
	// only once the use case is in org_kms with its platform-key copies
	// cleared.
	CoverageKindTransition CoverageKind = "transition"

	// CoverageKindOrgKeyNewValues means values are written and read only
	// under the organization's key, but values stored earlier, under the
	// platform key or in plaintext, may remain until they are next stored.
	// Nothing moves or counts them, so the use case is never fully covered.
	CoverageKindOrgKeyNewValues CoverageKind = "org_key_new_values"

	// CoverageKindUnavailable means the use case's stored values are not
	// reported as protected by the organization's key.
	CoverageKindUnavailable CoverageKind = "unavailable"
)

// coverageKind classifies a registered use case. Every registered use case
// must have a kind; a test enforces it.
func (u UseCase) coverageKind() CoverageKind {
	// Channels message bodies are sealed under the organization's key, but
	// bodies written before sealing began keep their plaintext.
	if u.AlwaysOrgKMS() || u == UseCaseChannelsMessages {
		return CoverageKindOrgKeyNewValues
	}

	switch u {
	case UseCaseTailscaleGatewayState:
		return CoverageKindOrgKeyOnly
	case UseCaseAIProviderKeys,
		UseCaseMarketplaceTokens,
		UseCaseFunctionRunnerKeys,
		UseCaseSlackWorkspaceTokens,
		UseCaseDeviceIntegrationCredentials:
		return CoverageKindTransition
	case UseCaseChatTranscripts:
		// Each project keeps its transcripts in plaintext, shadow or encrypted
		// mode, chosen by a rollout flag per project. Until that mode is
		// reported per organization, transcripts are not reported as
		// protected, though some projects may encrypt them.
		return CoverageKindUnavailable
	default:
		return ""
	}
}

// CoverageStatus says, in product terms, whether a use case's stored values
// are protected by the organization's key alone, and if not, why.
type CoverageStatus string

const (
	// CoverageStatusProtected means every stored value is protected by the
	// organization's key alone.
	CoverageStatusProtected CoverageStatus = "protected"

	// CoverageStatusMoving means Speakeasy is moving the values from its
	// platform key to the organization's key and has not yet confirmed that
	// every platform-key copy is gone.
	CoverageStatusMoving CoverageStatus = "moving"

	// CoverageStatusNotMoved means the values are still under Speakeasy's
	// platform key. Speakeasy can move them, but has not started.
	CoverageStatusNotMoved CoverageStatus = "not_moved"

	// CoverageStatusNewValuesOnly means values are written under the
	// organization's key, but values stored earlier may remain unprotected:
	// nothing here tracks whether they were sealed since.
	CoverageStatusNewValuesOnly CoverageStatus = "new_values_only"

	// CoverageStatusNotAvailable means Speakeasy does not yet report the
	// values as protected by the organization's key, for example because it
	// cannot move them yet or does not track how they are stored.
	CoverageStatusNotAvailable CoverageStatus = "not_available"
)

// UseCaseCoverage is whether one use case's stored values are protected by
// the organization's key.
type UseCaseCoverage struct {
	// UseCase is the use case reported.
	UseCase UseCase

	// Status is whether the values are protected, and if not, why.
	Status CoverageStatus
}

// OrganizationCoverage is which of an organization's stored values its key
// protects.
type OrganizationCoverage struct {
	// KeyMode is who controls the organization's current key, or "" when the
	// organization has no configuration and therefore no key.
	KeyMode Mode

	// UseCases reports every registered use case in registration order.
	UseCases []UseCaseCoverage
}

// CoverageStores are the copy stores of one transition use case, for counting
// its remaining platform-key copies.
type CoverageStores struct {
	// UseCase is the transition use case the stores belong to.
	UseCase UseCase

	// Stores reach every value the use case holds.
	Stores []CopyStore

	// Movable reports that Speakeasy has a way to move the use case's values
	// to organization keys. A use case that cannot be moved and has not been
	// reports CoverageStatusNotAvailable rather than CoverageStatusNotMoved.
	Movable bool
}

// Coverage reports, for every registered use case, whether its stored values
// are protected by the organization's key, and who controls that key. It
// reads the configuration and transition state uncached. A transition use
// case is protected only once its clear finished and its stores hold no
// platform-key copy, so a copy written after the clear reports it as moving
// until the sweep removes it. A transition use case without stores is never
// protected. Without a configuration there is no organization key, so nothing
// is protected.
func (t *Transitions) Coverage(ctx context.Context, organizationID string, stores []CoverageStores) (OrganizationCoverage, error) {
	storesByUseCase := make(map[UseCase]CoverageStores, len(stores))
	for _, entry := range stores {
		storesByUseCase[entry.UseCase] = entry
	}

	var keyMode Mode
	config, err := repo.New(t.db).GetOrganizationEncryptionConfig(ctx, organizationID)
	switch {
	case err == nil:
		keyMode = Mode(config.Mode)
	case !errors.Is(err, pgx.ErrNoRows):
		return OrganizationCoverage{}, fmt.Errorf("load organization encryption config: %w", err)
	}

	transitions, err := t.List(ctx, organizationID)
	if err != nil {
		return OrganizationCoverage{}, err
	}

	byUseCase := make(map[UseCase]Transition, len(transitions))
	for _, transition := range transitions {
		byUseCase[transition.UseCase] = transition
	}

	coverage := make([]UseCaseCoverage, 0, len(registeredUseCases))
	for _, useCase := range registeredUseCases {
		var status CoverageStatus
		switch kind := useCase.coverageKind(); kind {
		case CoverageKindOrgKeyOnly:
			// Values are only ever sealed with the organization's key, and
			// none exist before it does.
			status = CoverageStatusNewValuesOnly
			if keyMode != "" {
				status = CoverageStatusProtected
			}
		case CoverageKindTransition:
			transition, ok := byUseCase[useCase]
			if !ok {
				return OrganizationCoverage{}, fmt.Errorf("no transition state listed for use case %q", useCase)
			}
			status, err = transitionStatus(ctx, organizationID, keyMode, transition, storesByUseCase[useCase])
			if err != nil {
				return OrganizationCoverage{}, err
			}
		case CoverageKindOrgKeyNewValues:
			status = CoverageStatusNewValuesOnly
		case CoverageKindUnavailable:
			status = CoverageStatusNotAvailable
		default:
			return OrganizationCoverage{}, fmt.Errorf("use case %q has no coverage kind", useCase)
		}

		coverage = append(coverage, UseCaseCoverage{UseCase: useCase, Status: status})
	}

	return OrganizationCoverage{KeyMode: keyMode, UseCases: coverage}, nil
}

// transitionStatus is the status of a use case that moves through transition
// states.
func transitionStatus(ctx context.Context, organizationID string, keyMode Mode, transition Transition, stores CoverageStores) (CoverageStatus, error) {
	switch transition.State {
	case TransitionStatePlatformKey:
		if stores.Movable {
			return CoverageStatusNotMoved, nil
		}
		return CoverageStatusNotAvailable, nil
	case TransitionStateDualWrite:
		return unprotected(stores), nil
	case TransitionStateOrgKMS:
	default:
		return "", fmt.Errorf("%w: unknown transition state %q", ErrInvalidState, transition.State)
	}

	if transition.PlatformCopiesClearedAt == nil || keyMode == "" || len(stores.Stores) == 0 {
		return unprotected(stores), nil
	}

	counts, err := CountStores(ctx, organizationID, stores.Stores)
	if err != nil {
		return "", fmt.Errorf("count %s platform-key copies: %w", transition.UseCase, err)
	}
	if counts.PlatformCopies > 0 || counts.Unattributed > 0 {
		return unprotected(stores), nil
	}

	return CoverageStatusProtected, nil
}

// unprotected is the status of a transition use case that has left
// platform_key but is not protected: moving while Speakeasy can finish the
// move, and not available while it cannot.
func unprotected(stores CoverageStores) CoverageStatus {
	if stores.Movable {
		return CoverageStatusMoving
	}

	return CoverageStatusNotAvailable
}
