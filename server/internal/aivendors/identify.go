package aivendors

import (
	"maps"
	"strings"
	"sync"
)

// Alias is another name a product is reported under, such as a hook source or
// a telemetry surface.
type Alias struct {
	// Name is the reported name, matched after normalization.
	Name string `json:"name"`

	// Client is the client the name implies, ClientUnknown when it names none.
	Client Client `json:"client"`
}

// Identity is the product a reported name identifies and the client it implies.
type Identity struct {
	// ProductID is the aivendors product id.
	ProductID string

	// Client is ClientUnknown when the name says nothing about the client.
	Client Client
}

// aliasIdentities indexes every compiled alias by its reported-name key.
var aliasIdentities = sync.OnceValue(func() map[string]Identity {
	index := map[string]Identity{}
	for _, product := range registry {
		for _, alias := range product.Aliases {
			addIdentity(index, alias.Name, Identity{ProductID: product.ID, Client: alias.Client})
		}
	}
	return index
})

// addIdentity indexes name under its key unless an earlier name took it.
func addIdentity(index map[string]Identity, name string, identity Identity) {
	key := ReportedNameKey(name)
	if _, taken := index[key]; key != "" && !taken {
		index[key] = identity
	}
}

// identitiesKey caches a snapshot's reported-name index.
type identitiesKey struct{}

// identities indexes the compiled aliases, then the snapshot's clientInfo
// names in product order, which imply no client. The first name to claim a
// key wins every spelling of it, so aliases win.
func (s *Snapshot) identities() map[string]Identity {
	return Derived(s, identitiesKey{}, func(s *Snapshot) map[string]Identity {
		index := maps.Clone(aliasIdentities())
		for _, product := range s.products {
			for _, name := range product.ClientInfoNames {
				addIdentity(index, name, Identity{ProductID: product.ID, Client: ClientUnknown})
			}
		}
		return index
	})
}

// ReportedNameKey is what a reported name is matched under: case-folded, with
// spaces, tabs, underscores and hyphens removed, after any mcp-remote relay
// suffix. Two names with the same key are the same name. Empty means the name
// has no letters or digits to match.
func ReportedNameKey(name string) string {
	return strings.ReplaceAll(normalize(withoutMCPRemote(name)), "-", "")
}

// Identify resolves a name a producer reported (an alias or an MCP clientInfo
// name) to its product and client. Aliases are compiled and keyed by product
// id; clientInfo names come from this snapshot. Every product the pipeline
// records comes from here, and every client except the Claude Code CLI's,
// which ClientFromTerminal reads from its terminal type.
func (s *Snapshot) Identify(name string) (Identity, bool) {
	identity, ok := s.identities()[ReportedNameKey(name)]
	return identity, ok
}

// mcpRemoteSuffix is how mcp-remote, the stdio bridge to a remote server,
// decorates the name of the client it relays for.
const mcpRemoteSuffix = " (via mcp-remote "

// withoutMCPRemote drops a trailing "(via mcp-remote x.y.z)" so the relayed
// client is identified by its own name.
func withoutMCPRemote(name string) string {
	trimmed := strings.TrimSpace(name)
	if index := strings.Index(trimmed, mcpRemoteSuffix); index > 0 && strings.HasSuffix(trimmed, ")") {
		return trimmed[:index]
	}
	return name
}

// normalize case-folds a name and unifies its separators to hyphens.
func normalize(raw string) string {
	lowered := strings.ToLower(strings.TrimSpace(raw))
	return strings.Join(strings.FieldsFunc(lowered, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '_' || r == '-'
	}), "-")
}
