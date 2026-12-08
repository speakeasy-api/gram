package aivendors

import (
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

// identities indexes every reported name by its normalized and its unspaced
// spelling. Aliases win over clientInfo names, which imply no client.
var identities = sync.OnceValue(func() map[string]Identity {
	index := map[string]Identity{}
	add := func(name string, identity Identity) {
		for _, key := range ReportedNameKeys(name) {
			if _, taken := index[key]; !taken {
				index[key] = identity
			}
		}
	}
	for _, product := range registry {
		for _, alias := range product.Aliases {
			add(alias.Name, Identity{ProductID: product.ID, Client: alias.Client})
		}
	}
	for _, product := range registry {
		for _, name := range product.ClientInfoNames {
			add(name, Identity{ProductID: product.ID, Client: ClientUnknown})
		}
	}
	return index
})

// ReportedNameKeys returns the spellings a reported name is matched under: its
// normalized and its unspaced form, after any mcp-remote relay suffix. Two
// names that share one fold together.
func ReportedNameKeys(name string) []string {
	normalized := normalize(withoutMCPRemote(name))
	return []string{normalized, strings.ReplaceAll(normalized, "-", "")}
}

// Identify resolves a name a producer reported (an alias or an MCP clientInfo
// name) to its product and client. Every product the pipeline records comes
// from here, and every client except the Claude Code CLI's, which
// ClientFromTerminal reads from its terminal type.
func Identify(name string) (Identity, bool) {
	keys := ReportedNameKeys(name)
	if keys[0] == "" {
		return Identity{ProductID: "", Client: ClientUnknown}, false
	}
	index := identities()
	for _, key := range keys {
		if identity, ok := index[key]; ok {
			return identity, true
		}
	}
	return Identity{ProductID: "", Client: ClientUnknown}, false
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
