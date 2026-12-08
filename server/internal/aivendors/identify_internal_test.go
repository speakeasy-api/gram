package aivendors

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// twoKeyIndex is the reported-name index as it was before one key: each name
// under its hyphenated and its unspaced spelling, first claim wins per
// spelling, and lookup tries the hyphenated spelling first.
func twoKeyIndex(s *Snapshot) map[string]Identity {
	index := map[string]Identity{}
	add := func(name string, identity Identity) {
		normalized := normalize(withoutMCPRemote(name))
		for _, key := range []string{normalized, strings.ReplaceAll(normalized, "-", "")} {
			if _, taken := index[key]; !taken {
				index[key] = identity
			}
		}
	}
	for _, p := range registry {
		for _, alias := range p.Aliases {
			add(alias.Name, Identity{ProductID: p.ID, Client: alias.Client})
		}
	}
	for _, p := range s.products {
		for _, name := range p.ClientInfoNames {
			add(name, Identity{ProductID: p.ID, Client: ClientUnknown})
		}
	}
	return index
}

// The two-key lookup answered every input from its normalized spelling n:
// index[n] when present, else index[strip(n)]. The one-key lookup answers
// index'[strip(n)], and its keys are a subset of the two-key ones. So the two
// agree on every input exactly when they agree on every two-key key.
func TestOneKeyIdentityMatchesTheTwoKeyLookupForTheBuiltInCatalog(t *testing.T) {
	t.Parallel()
	compiled := CompiledSnapshot()
	old := twoKeyIndex(compiled)
	current := compiled.identities()
	for key, want := range old {
		got, ok := current[strings.ReplaceAll(key, "-", "")]
		require.True(t, ok, key)
		require.Equal(t, want, got, key)
	}
	for key := range current {
		require.Contains(t, old, key)
	}
}

func TestASameProductClientInfoNameKeepsItsAliasClient(t *testing.T) {
	t.Parallel()
	products := CompiledSnapshot().Products()
	for i := range products {
		if products[i].ID == "opencode" {
			products[i].ClientInfoNames = append(products[i].ClientInfoNames, "Open Code")
		}
	}
	snapshot := NewSnapshot(products)
	for _, name := range []string{"Open Code", "open-code", "opencode"} {
		identity, ok := snapshot.Identify(name)
		require.True(t, ok, name)
		require.Equal(t, Identity{ProductID: "opencode", Client: ClientCLI}, identity, name)
	}
}

func TestEquivalentSpellingsShareOneWinner(t *testing.T) {
	t.Parallel()
	snapshot := NewSnapshot([]Product{
		{ID: "a-agent", VendorKey: "a", ClientInfoNames: []string{"SharedAgent"}},
		{ID: "b-agent", VendorKey: "b", ClientInfoNames: []string{"Shared Agent"}},
	})
	for _, name := range []string{"SharedAgent", "Shared Agent", "shared-agent"} {
		identity, ok := snapshot.Identify(name)
		require.True(t, ok, name)
		require.Equal(t, "a-agent", identity.ProductID, name)
	}
	shared := sharedReportedNames(snapshot)
	require.Len(t, shared, 1)
	require.ErrorContains(t, shared[0], `"Shared Agent" of b-agent matches a-agent`)
}
