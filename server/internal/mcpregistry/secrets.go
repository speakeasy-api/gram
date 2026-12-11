package mcpregistry

import (
	"context"
	"fmt"
	"slices"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
)

// Secret slot kinds.
const (
	// SecretKindOAuthClient is an OAuth app Speakeasy registers with the
	// vendor. Its credentials are the global OAuth client of the global
	// issuer the slot names, created by platform admins in each environment.
	SecretKindOAuthClient = "oauth_client" //nolint:gosec // a slot kind name, not a credential
	// SecretKindValue is a plain per-environment value. Reserved: nothing
	// stores these yet, so the catalogue rejects it.
	SecretKindValue = "value"
)

// SecretSlot declares one per-environment secret a code catalogue entry
// needs. The value never lives in the repository.
type SecretSlot struct {
	// Key identifies the slot within the entry, e.g. "oauth_client".
	Key string `json:"key"`
	// Description tells the person setting the value what it is and where
	// to get it.
	Description string `json:"description"`
	// Required entries are hidden in an environment until the slot is set.
	Required bool `json:"required"`
	// Kind is SecretKindOAuthClient or SecretKindValue.
	Kind string `json:"kind"`
	// Issuer is the slug of the global OAuth issuer whose global client
	// holds an oauth_client slot's credentials.
	Issuer string `json:"issuer,omitempty"`
}

// SecretSlotStatus is a slot and whether it is set in this environment.
type SecretSlotStatus struct {
	SecretSlot
	Set bool
}

// WithSecretSlots tells the service which secret slots each code catalogue
// entry declares, so discovery hides entries missing a required one. Call at
// startup only.
func (s *Service) WithSecretSlots(slots func(name string) []SecretSlot) *Service {
	s.secretSlots = slots
	return s
}

// SecretSlotStatuses reports each of slots and whether it is set in this
// environment. An oauth_client slot is set when its global issuer has a live
// global client.
func SecretSlotStatuses(ctx context.Context, db repo.DBTX, slots []SecretSlot) ([]SecretSlotStatus, error) {
	if len(slots) == 0 {
		return nil, nil
	}
	var issuers []string
	for _, slot := range slots {
		if slot.Kind == SecretKindOAuthClient && !slices.Contains(issuers, slot.Issuer) {
			issuers = append(issuers, slot.Issuer)
		}
	}
	var ready []string
	if len(issuers) > 0 {
		var err error
		ready, err = repo.New(db).ListGlobalIssuerSlugsWithClient(ctx, issuers)
		if err != nil {
			return nil, fmt.Errorf("list global issuers with a client: %w", err)
		}
	}
	statuses := make([]SecretSlotStatus, 0, len(slots))
	for _, slot := range slots {
		set := slot.Kind == SecretKindOAuthClient && slices.Contains(ready, slot.Issuer)
		statuses = append(statuses, SecretSlotStatus{SecretSlot: slot, Set: set})
	}
	return statuses, nil
}

// MissingRequiredSecrets returns the required slots of slots that are not set
// in this environment. An entry with any is not available here.
func MissingRequiredSecrets(ctx context.Context, db repo.DBTX, slots []SecretSlot) ([]SecretSlot, error) {
	var required []SecretSlot
	for _, slot := range slots {
		if slot.Required {
			required = append(required, slot)
		}
	}
	statuses, err := SecretSlotStatuses(ctx, db, required)
	if err != nil {
		return nil, err
	}
	var missing []SecretSlot
	for _, status := range statuses {
		if !status.Set {
			missing = append(missing, status.SecretSlot)
		}
	}
	return missing, nil
}

// SecretSlotStatuses reports the secret slots the code catalogue declares
// for the named entry and whether each is set in this environment.
func (s *Service) SecretSlotStatuses(ctx context.Context, name string) ([]SecretSlotStatus, error) {
	if s.secretSlots == nil {
		return nil, nil
	}
	return SecretSlotStatuses(ctx, s.db, s.secretSlots(name))
}

// unavailable returns the names among names whose code catalogue entry is
// missing a required secret in this environment, so discovery hides them.
func (s *Service) unavailable(ctx context.Context, names []string) (map[string]bool, error) {
	return UnavailableEntries(ctx, s.db, s.secretSlots, names)
}

// UnavailableEntries returns the names among names whose code catalogue entry
// is missing a required secret in this environment, reading each entry's
// slots from secretSlots. Every surface that offers catalogue entries hides
// these.
func UnavailableEntries(ctx context.Context, db repo.DBTX, secretSlots func(name string) []SecretSlot, names []string) (map[string]bool, error) {
	if secretSlots == nil {
		return nil, nil
	}
	slotsByName := map[string][]SecretSlot{}
	var all []SecretSlot
	for _, name := range names {
		var required []SecretSlot
		for _, slot := range secretSlots(name) {
			if slot.Required {
				required = append(required, slot)
			}
		}
		if len(required) > 0 {
			slotsByName[name] = required
			all = append(all, required...)
		}
	}
	if len(all) == 0 {
		return nil, nil
	}
	// One query for the whole page.
	statuses, err := SecretSlotStatuses(ctx, db, all)
	if err != nil {
		return nil, err
	}
	setIssuers := map[string]bool{}
	for _, status := range statuses {
		if status.Set {
			setIssuers[status.Issuer] = true
		}
	}
	hidden := map[string]bool{}
	for name, slots := range slotsByName {
		for _, slot := range slots {
			if slot.Kind != SecretKindOAuthClient || !setIssuers[slot.Issuer] {
				hidden[name] = true
				break
			}
		}
	}
	return hidden, nil
}
