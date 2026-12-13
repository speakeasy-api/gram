package mcpregistry

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckWritableEntry(t *testing.T) {
	t.Parallel()
	svc := new(Service).WithCodeOwned(func(name string) bool { return name == "example.test/code" })
	entry := Entry{Source: SourceDatabase, Data: json.RawMessage(`{"server":{"name":"example.test/code"}}`)}
	var owned *CodeOwnedError
	require.ErrorAs(t, svc.CheckWritableEntry(entry), &owned)
	require.ErrorAs(t, svc.CheckWritableIcons(entry), &owned)
	entry.Source = SourceOverlay
	require.ErrorAs(t, svc.CheckWritableIcons(entry), &owned, "a reserved but unpublished overlay is not live")
	entry.Published = true
	require.NoError(t, svc.CheckWritableIcons(entry))
	require.ErrorAs(t, svc.CheckWritableEntry(entry), &owned)
	entry.Data = json.RawMessage(`{"server":{"name":"example.test/other"}}`)
	for _, source := range []string{SourceDatabase, SourceOverlay} {
		entry.Source = source
		require.NoError(t, svc.CheckWritableEntry(entry))
	}
	entry.Source = SourceCode
	require.ErrorAs(t, svc.CheckWritableEntry(entry), &owned)
}
