package proxy

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcprequests"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// RateLimitedLogMessage is logged once for every 429 a server answers, where the rate-limit metric counts it.
const RateLimitedLogMessage = "remote mcp server rate limited a request"

// slackEscaper escapes what Slack reads as markup: alerts print these values raw.
var slackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// logRateLimited logs a 429 with the server, its owner, the person and the host that answered.
// Every 429 is the server's own answer, so it is marked external like the response the app gets.
func (p *Proxy) logRateLimited(ctx context.Context, resp *http.Response, jsonrpcMethod string) {
	attrs := []slog.Attr{
		attr.SlogComponent("remotemcp.proxy"),
		attr.SlogHTTPResponseStatusCode(resp.StatusCode),
		attr.SlogHTTPResponseExternal(true),
		attr.SlogMcpMethod(mcprequests.ClampMethod(jsonrpcMethod)),
		attr.SlogRemoteMCPProxyViaGateway(p.Identity.MetaMCPServerID != ""),
		attr.SlogMcpServerSlug(printable(cmp.Or(p.Owner.McpServerSlug, p.Identity.McpServerID))),
		attr.SlogOrganizationID(p.Owner.OrganizationID),
		attr.SlogOrganizationSlug(printable(cmp.Or(p.Owner.OrganizationSlug, p.Owner.OrganizationID))),
		attr.SlogProjectID(p.Owner.ProjectID),
		attr.SlogProjectSlug(printable(cmp.Or(p.Owner.ProjectSlug, p.Owner.ProjectID))),
	}
	// A tunnel's address is Speakeasy's own gateway, not the server's host.
	tunneled := p.Identity.TunneledMCPServerID != "" && p.Identity.RemoteMCPServerID == ""
	if !tunneled && resp.Request != nil && resp.Request.URL != nil {
		attrs = append(attrs, attr.SlogRemoteMCPProxyUpstreamHost(printable(resp.Request.URL.Hostname())))
	}
	if person := personID(ctx); person != "" {
		attrs = append(attrs, attr.SlogUserID(person))
	}
	p.logWithIdentity(ctx, slog.LevelWarn, RateLimitedLogMessage, attrs...)
}

// personID is the signed-in person who sent the request, or empty. An API key's user is
// whoever created it, and an agent or workload is not a person, so neither is named.
func personID(ctx context.Context) string {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	// Legacy key auth makes the key's creator the user actor, so a key is ruled out first.
	if !ok || authCtx == nil || authCtx.APIKeyID != "" {
		return ""
	}
	if actor, ok := contextvalues.AuthenticatedActor(ctx); ok {
		if actor.Type == urn.PrincipalTypeUser {
			return actor.ID
		}
		return ""
	}
	return authCtx.UserID
}

// printable keeps a value to one line and escapes it for Slack.
func printable(s string) string {
	return slackEscaper.Replace(strings.Join(strings.Fields(s), " "))
}
