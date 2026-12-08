package catalogseed

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// frozenPath pins each seeded product row and document. The seed only
// inserts, so a change to a pinned entry never reaches a seeded database.
var frozenPath = filepath.Join("testdata", "frozen.json")

// frozenRule explains what to do instead of editing a seeded entry.
const frozenRule = "the seed only inserts, so this change would never reach a seeded database. " +
	"Change an existing product's clientInfo names, documents or signatures in the admin catalog, or with a data migration; " +
	"add new products and document URLs here; aliases and families stay in the aivendors registry"

// frozen is the checked-in digest of each product row and document.
type frozen struct {
	// Products maps a product id to the digest of its row, documents excluded.
	Products map[string]string `json:"products"`

	// Documents maps a document URL to the digest of its product id and fields.
	Documents map[string]string `json:"documents"`
}

func digest(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// TestSeededEntriesAreFrozen fails when a product or document an earlier seed
// inserted changes or disappears. New entries are pinned with -update, which
// never rewrites an existing pin.
func TestSeededEntriesAreFrozen(t *testing.T) {
	t.Parallel()
	data, err := load()
	require.NoError(t, err)
	current := frozen{Products: map[string]string{}, Documents: map[string]string{}}
	for _, p := range data.Products {
		documents := p.Documents
		p.Documents = nil
		current.Products[p.ID] = digest(t, p)
		for _, d := range documents {
			current.Documents[d.URL] = digest(t, struct {
				Product  string
				Document document
			}{Product: p.ID, Document: d})
		}
	}

	raw, err := os.ReadFile(frozenPath)
	require.NoError(t, err)
	var pinned frozen
	require.NoError(t, json.Unmarshal(raw, &pinned))
	for id, want := range pinned.Products {
		require.Equal(t, want, current.Products[id], "product %q changed or was removed: %s", id, frozenRule)
	}
	for url, want := range pinned.Documents {
		require.Equal(t, want, current.Documents[url], "document %q changed or was removed: %s", url, frozenRule)
	}

	update := flag.Lookup("update") != nil && flag.Lookup("update").Value.String() == "true"
	added := false
	for id, sum := range current.Products {
		if _, ok := pinned.Products[id]; !ok {
			require.True(t, update, "new product %q is not pinned; run this test with -update", id)
			pinned.Products[id], added = sum, true
		}
	}
	for url, sum := range current.Documents {
		if _, ok := pinned.Documents[url]; !ok {
			require.True(t, update, "new document %q is not pinned; run this test with -update", url)
			pinned.Documents[url], added = sum, true
		}
	}
	if added {
		out, err := json.MarshalIndent(pinned, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(frozenPath, append(out, '\n'), 0o600))
	}
}
