package dailyoutcomes

import (
	"cmp"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/staff"
)

// minOrgsPerLabel is how many organizations must use a provider for it to be named,
// and share a row's provider, app and client family for those names to be kept, so
// no stored name points to one customer.
const minOrgsPerLabel = 3

// DayRow is one row of mcp_connection_outcomes_daily, without its day.
type DayRow struct {
	// Provider is a known vendor host used by enough organizations, other, or empty.
	Provider string

	// App is a catalog app used by enough organizations, a kind of app, other, or empty.
	App string

	// ClientFamily is a known client family, other, or empty.
	ClientFamily string

	// Step is where the attempts ended.
	Step string

	// Outcome is how the attempts ended.
	Outcome string

	// Reason is the reason code, empty for success.
	Reason string

	// FixedBy is what fixed the failures, empty when nothing did.
	FixedBy string

	// Attempts is how many attempts the row counts.
	Attempts uint64
}

// rowKey is everything in a DayRow but its count.
type rowKey struct {
	provider     string
	app          string
	clientFamily string
	step         string
	outcome      string
	reason       string
	fixedBy      string
}

// tally adds up attempts per row and organization. Every label passes its allowlist
// here, and rows folds rare names, so no value that could name a
// customer reaches the long-term table.
type tally struct {
	attempts map[rowKey]map[string]uint64

	// unknown counts values outside the known steps, outcomes, reasons and fixes, by column.
	unknown map[string]int

	// appHosts are the client metadata document hosts kept as app labels.
	appHosts mcpconnectionattempts.AppHosts

	// staffOrg is Speakeasy's own organization. Its attempts are kept but do not count
	// toward minOrgsPerLabel, so they cannot make one customer's vendor look shared.
	staffOrg staff.Organization
}

func newTally(catalog *aivendors.Snapshot, staffOrg staff.Organization) *tally {
	return &tally{attempts: map[rowKey]map[string]uint64{}, unknown: map[string]int{}, appHosts: mcpconnectionattempts.CatalogAppHosts(catalog), staffOrg: staffOrg}
}

// known returns label, counting it when it replaced a value outside the known set.
func (t *tally) known(column, value, label string) string {
	if label != value {
		t.unknown[column]++
	}
	return label
}

func (t *tally) add(a mcpconnectionattempts.AttemptSummary, e mcpconnectionattempts.Ending, fix mcpconnectionattempts.FixedBy) {
	key := rowKey{
		provider:     mcpconnectionattempts.ProviderLabel(a.ProviderHost),
		app:          mcpconnectionattempts.AppLabel(t.appHosts, a.AppKey),
		clientFamily: mcpconnectionattempts.ClientFamilyLabel(a.ClientFamily),
		step:         t.known("step", e.Step, mcpconnectionattempts.StepLabel(e.Step)),
		outcome:      t.known("outcome", string(e.Outcome), mcpconnectionattempts.OutcomeLabel(string(e.Outcome))),
		reason:       t.known("reason", e.Reason, mcpconnectionattempts.ReasonLabel(e.Reason)),
		fixedBy:      t.known("fixed_by", string(fix), mcpconnectionattempts.FixedByLabel(fix)),
	}
	if t.attempts[key] == nil {
		t.attempts[key] = map[string]uint64{}
	}
	t.attempts[key][a.OrganizationID] += max(a.Weight, 1)
}

// rows folds names until every row's named provider, app and client family together
// come from at least minOrgsPerLabel counted organizations, then sums. A provider is
// named when enough organizations use it at all, so its traffic stays under its name
// however it splits by app and client family. A rare row loses its app first, then
// its client family. A provider's unsplit rows that are still rare are stored with the
// provider's smallest split, taken in whole, under one app and client family, so no
// stored row of the provider comes from fewer organizations. App kinds
// and other name nothing, so they are never folded.
func (t *tally) rows() []DayRow {
	byKey := t.foldRareProviders()
	for {
		orgs := t.orgsByName(byKey)
		fold, remainders := rareSplits(orgs), map[rowKey]bool(nil)
		if len(fold) == 0 {
			fold, remainders = remainderSplits(orgs)
		}
		if len(fold) == 0 && len(remainders) == 0 {
			break
		}
		merged := mergedSplits(byKey, fold, remainders)
		next := map[rowKey]map[string]uint64{}
		for key, byOrg := range byKey {
			n := named(key)
			_, folded := fold[n]
			hasDonor, remainder := remainders[n]
			switch {
			case folded && remainders != nil, remainder && hasDonor:
				split := merged[n.provider]
				key.app, key.clientFamily = split.app, split.clientFamily
			case folded, remainder:
				key = foldOne(key)
			}
			addAttempts(next, key, byOrg)
		}
		byKey = next
	}
	rows := make([]DayRow, 0, len(byKey))
	for key, byOrg := range byKey {
		var attempts uint64
		for _, n := range byOrg {
			attempts += n
		}
		rows = append(rows, DayRow{
			Provider:     key.provider,
			App:          key.app,
			ClientFamily: key.clientFamily,
			Step:         key.step,
			Outcome:      key.outcome,
			Reason:       key.reason,
			FixedBy:      key.fixedBy,
			Attempts:     attempts,
		})
	}
	return rows
}

// foldRareProviders names a provider other wherever fewer than minOrgsPerLabel
// counted organizations used it that day.
func (t *tally) foldRareProviders() map[rowKey]map[string]uint64 {
	orgs := map[string]map[string]struct{}{}
	for key, byOrg := range t.attempts {
		provider := nameOf(key.provider)
		if provider == "" {
			continue
		}
		if orgs[provider] == nil {
			orgs[provider] = map[string]struct{}{}
		}
		for org := range byOrg {
			if !t.staffOrg.Is(org) {
				orgs[provider][org] = struct{}{}
			}
		}
	}
	byKey := map[rowKey]map[string]uint64{}
	for key, byOrg := range t.attempts {
		if provider := nameOf(key.provider); provider != "" && len(orgs[provider]) < minOrgsPerLabel {
			key.provider = mcpconnectionattempts.LabelOther
		}
		addAttempts(byKey, key, byOrg)
	}
	return byKey
}

// orgsByName lists the counted organizations behind each named provider, app and
// client family. A name used only by Speakeasy's own organization is listed with none.
func (t *tally) orgsByName(byKey map[rowKey]map[string]uint64) map[rowKey]map[string]struct{} {
	orgs := map[rowKey]map[string]struct{}{}
	for key, byOrg := range byKey {
		n := named(key)
		if orgs[n] == nil {
			orgs[n] = map[string]struct{}{}
		}
		for org := range byOrg {
			if !t.staffOrg.Is(org) {
				orgs[n][org] = struct{}{}
			}
		}
	}
	return orgs
}

// rareSplits are the names with an app or client family that too few organizations share.
func rareSplits(orgs map[rowKey]map[string]struct{}) map[rowKey]struct{} {
	fold := map[rowKey]struct{}{}
	for n, byOrg := range orgs {
		if n.hasSplit() && len(byOrg) < minOrgsPerLabel {
			fold[n] = struct{}{}
		}
	}
	return fold
}

// remainderSplits picks, for each provider whose unsplit rows are rare, the split
// with the fewest organizations to merge them with, so they cannot be told apart
// from the provider's other rows. It reports each rare remainder and whether it has
// such a split; one without loses its provider name.
func remainderSplits(orgs map[rowKey]map[string]struct{}) (map[rowKey]struct{}, map[rowKey]bool) {
	fold, remainders := map[rowKey]struct{}{}, map[rowKey]bool{}
	for n, byOrg := range orgs {
		if n.provider == "" || n.hasSplit() || len(byOrg) >= minOrgsPerLabel {
			continue
		}
		smallest, found := n, false
		for m, byOrgM := range orgs {
			if m.provider != n.provider || !m.hasSplit() {
				continue
			}
			if !found || len(byOrgM) < len(orgs[smallest]) ||
				(len(byOrgM) == len(orgs[smallest]) && cmp.Or(cmp.Compare(m.app, smallest.app), cmp.Compare(m.clientFamily, smallest.clientFamily)) < 0) {
				smallest, found = m, true
			}
		}
		remainders[n] = found
		if found {
			fold[smallest] = struct{}{}
		}
	}
	return fold, remainders
}

func addAttempts(byKey map[rowKey]map[string]uint64, key rowKey, byOrg map[string]uint64) {
	if byKey[key] == nil {
		byKey[key] = map[string]uint64{}
	}
	for org, attempts := range byOrg {
		byKey[key][org] += attempts
	}
}

// named keeps only the provider, app and client family names that could point to a customer.
func named(key rowKey) rowKey {
	app := key.app
	if mcpconnectionattempts.IsAppKind(app) {
		app = ""
	}
	return rowKey{provider: nameOf(key.provider), app: nameOf(app), clientFamily: nameOf(key.clientFamily), step: "", outcome: "", reason: "", fixedBy: ""}
}

// hasSplit reports an app or client family name.
func (k rowKey) hasSplit() bool {
	return k.app != "" || k.clientFamily != ""
}

// foldOne replaces the most specific name in a rare row with other: app, client family, then provider.
func foldOne(key rowKey) rowKey {
	n := named(key)
	switch {
	case n.app != "":
		key.app = mcpconnectionattempts.LabelOther
	case n.clientFamily != "":
		key.clientFamily = mcpconnectionattempts.LabelOther
	default:
		key.provider = mcpconnectionattempts.LabelOther
	}
	return key
}

// mergedSplits picks, per provider, the app and client family its remainder and
// donor rows are stored under together: the value they all share, else other.
func mergedSplits(byKey map[rowKey]map[string]uint64, fold map[rowKey]struct{}, remainders map[rowKey]bool) map[string]rowKey {
	merged := map[string]rowKey{}
	for key := range byKey {
		n := named(key)
		_, folded := fold[n]
		if (!folded || remainders == nil) && !remainders[n] {
			continue
		}
		split, ok := merged[n.provider]
		if !ok {
			merged[n.provider] = rowKey{provider: n.provider, app: key.app, clientFamily: key.clientFamily, step: "", outcome: "", reason: "", fixedBy: ""}
			continue
		}
		if split.app != key.app {
			split.app = mcpconnectionattempts.LabelOther
		}
		if split.clientFamily != key.clientFamily {
			split.clientFamily = mcpconnectionattempts.LabelOther
		}
		merged[n.provider] = split
	}
	return merged
}

// nameOf drops other, which names nothing.
func nameOf(label string) string {
	if label == mcpconnectionattempts.LabelOther {
		return ""
	}
	return label
}
