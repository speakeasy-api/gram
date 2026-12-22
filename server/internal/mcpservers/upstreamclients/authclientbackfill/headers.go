package authclientbackfill

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// idNamespace derives the stable ids of clients that have no natural key, so
// a rerun finds the client an earlier run recorded.
var idNamespace = uuid.MustParse("5d3a8f2e-6b1c-4e7a-9f04-2c8b7d1e6a39")

// OAuthClientID is the stable id of the auth client recorded for an outbound
// OAuth client in an organization as clientType, so a retired client returns
// under the same id.
func OAuthClientID(organizationID string, remoteSessionClientID uuid.UUID, clientType string) uuid.UUID {
	return uuid.NewSHA1(idNamespace, []byte("oauth:"+organizationID+":"+remoteSessionClientID.String()+":"+clientType))
}

// EMAClientID is the stable id of the EMA auth client recorded for one
// upstream in an organization, so a retired client returns under the same id.
func EMAClientID(organizationID string, remoteSessionIssuerID, remoteSessionClientID uuid.UUID, resource string) uuid.UUID {
	return uuid.NewSHA1(idNamespace, []byte("ema:"+organizationID+":"+remoteSessionIssuerID.String()+":"+remoteSessionClientID.String()+":"+resource))
}

// emaName names an EMA client whose configuration names none.
const emaName = "Enterprise Managed Authorization"

// linkServer decides one server's link to an auth client and, with Apply,
// records it with write, which repeats the deciding predicate. recorded
// reports that the client exists, so a dry run over a client not yet recorded
// counts the link as pending without reading it.
func linkServer(ctx context.Context, q *Queries, opts Options, link *Result, recorded bool, report *Report, want *expected, write func() (int64, error)) error {
	clientID := link.AuthClientID.UUID
	want.links[linkKey{serverID: link.MCPServerID, clientID: clientID}] = true
	linked := false
	if recorded {
		var err error
		linked, err = q.IsServerLinked(ctx, IsServerLinkedParams{McpServerID: link.MCPServerID, AuthClientID: clientID, OrganizationID: opts.OrganizationID})
		if err != nil {
			return fmt.Errorf("read link of server %s: %w", link.MCPServerID, err)
		}
	}
	if linked {
		report.add(*link)
		return nil
	}
	link.Outcome = OutcomeAssociated
	report.pendingLink(link.Kind)
	if !opts.Apply {
		report.add(*link)
		return nil
	}
	n, err := write()
	if err != nil {
		return fmt.Errorf("link server %s to auth client %s: %w", link.MCPServerID, clientID, err)
	}
	if n == 0 {
		link.Outcome = OutcomeSkippedRace
	} else {
		report.wroteLink(link.Kind)
	}
	report.add(*link)
	return nil
}
