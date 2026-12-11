# Speakeasy Secure Tunnel

Reach an MCP server that has no inbound connectivity. The customer's agent runs
next to the MCP server, opens one outbound WebSocket to Speakeasy's tunnel gateway,
and the gateway forwards MCP traffic back over yamux substreams.

## Status

The backend control plane exists:

- `tunneled_mcp_servers` is the durable Postgres source record.
- `/rpc/tunneledMcp.*` creates, lists, updates, and deletes tunneled MCP
  sources, with RBAC and audit logging.
- `mcp_servers.tunneled_mcp_server_id` links a hosted MCP server to a
  tunneled MCP source.
- The MCP serve path resolves live tunnel routes from Redis, injects the tunnel
  ID server-side, and reuses the remote MCP proxy stack for auth, usage, tool
  logs, and stream metadata.

The gateway resolves presented tunnel keys against the key hashes stored in
Postgres. Redis is the live routing table and connection snapshot store.

With an RSA signing key and public-key bundle configured, Speakeasy can send a
signed `X-Speakeasy-Identity` caller assertion through private tunnels. Your server
verifies it against the public JWKS and applies its own access policy. The
[signed caller identity guide](../docs/tunnel-identity.md) covers the issuer,
claims, verification and rotation.

## Pieces

| Piece       | Code                                          | Responsibility                                                                                                                     |
| ----------- | --------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------- |
| Agent       | `tunnel/agent`, `tunnel/cmd/tunnel-agent`     | Customer-side process. Dials the gateway and proxies substream HTTP to one pinned local MCP URL.                                   |
| Gateway     | `tunnel/gateway`, `tunnel/cmd/tunnel-gateway` | Accepts agent WebSockets on the public listener, owns yamux sessions, and forwards requests by tunnel ID on the internal listener. |
| MCP serve   | `server/internal/mcp/serveendpoint.go`        | Resolves the tunnel route, injects `X-Gram-Tunnel-Id`, and runs the remote MCP proxy path.                                         |
| Management  | `server/internal/tunneledmcp`                 | Goa service backed by Postgres plus Redis connection metadata.                                                                     |
| Shared wire | `tunnel/wire`, `tunnel/route`                 | Key format, control frames, WS `net.Conn`, Redis route and connection stores.                                                      |

## Request Path

```
MCP client
  -> gram-server /mcp/<slug>
  -> mcp_servers row resolves tunneled_mcp_server_id
  -> Redis candidates: tunnel_routes:<tunnelID> -> live gateway forward addresses
  -> gram-server selects one gateway by client affinity or random fallback
  -> gram-server proxies to gateway with X-Gram-Tunnel-Id
  -> gateway opens yamux substream to a live agent
  -> agent proxies to TUNNEL_LOCAL_MCP_URL
  -> customer MCP server
```

The caller never supplies the tunnel ID. Speakeasy derives it from the project-scoped
MCP server row and overwrites any inbound tunnel header before forwarding.

## OAuth Back-Channel Requests

An issuer bound to a tunnel uses the same agent for persisted metadata refresh,
dynamic client registration, token exchange, refresh, and revocation. Speakeasy
preserves each OAuth request's path and query, but the agent delivers the request
to the origin pinned by `TUNNEL_LOCAL_MCP_URL`; the original URL's scheme and
host are not used inside the customer network.

If the MCP server and authorization server run on separate origins, point
`TUNNEL_LOCAL_MCP_URL` at a local reverse proxy that routes their paths to the
appropriate services. A tunnel agent cannot select separate upstream origins
for MCP and OAuth traffic on its own.

## State

Postgres is durable control-plane state:

- `tunneled_mcp_servers`: display name, key hash/prefix, lifecycle status,
  persisted agent version, last-seen timestamp, soft delete.
- `mcp_servers.tunneled_mcp_server_id`: hosted MCP server binding.

Redis is live data-plane state:

- `tunnel_routes:<tunnelID>`: sorted set of live gateway addresses, refreshed
  while an agent is connected.
- `tunnel_connections:<tunnelID>`: owner-scoped live connection snapshots for
  UI/API overview data, merged on read.

## Gateway Restarts

A gateway that is shutting down (`Gateway.Shutdown`) moves its tunnels before it
stops routing them. A tunnel whose only route is withdrawn while its agent is
still connected to that gateway is unreachable until the agent reconnects.

1. It rejects new agent connects and fails `/healthz`, so agents reconnect to
   sibling gateways.
2. It sends `POST /_tunnel/handoff` to agents that announce `handoff.v1`,
   carrying the per-session token the agent sent on connect
   (`X-Gram-Tunnel-Handoff-Token`). Each agent opens a replacement session
   elsewhere and keeps serving the old one. The gateway waits, for up to
   5 seconds, until a session that did not exist before the request appears
   on another gateway that routes the tunnel. Each tunnel is checked on its
   own, so an agent that stalls does not hold up the others.
3. It withdraws its routes, then closes sessions that cannot move on their
   own: agents without `handoff.v1`, which only reconnect once closed, and
   tunnels whose replacement did not appear in time.
4. It lets in-flight forwards finish, then closes the remaining sessions.

Anonymous MCP sessions stay pinned to the agent that served their initialize.
Each agent process sends a random instance ID on connect, and the gateway
publishes only its SHA-256 hash in its connection snapshot. gram-server records
the hash from that snapshot, never from the response, and fills it in on a later
request if the snapshot was not published yet at initialize. When the pinned gateway
stops routing the tunnel, gram-server moves the session to the same agent's
newest session on a gateway that still routes it. While the agent is still
reconnecting, requests get a retryable 503 for up to 30 seconds; after that the
session ends. Sessions of agents that predate this end at once, as before.

## Diagnostics and activity

The MCP server Overview separates connected agents, target network reachability,
and MCP outcomes. Capable agents report DNS/TCP/TLS checks and aggregate HTTP
progress when the gateway polls, about every 30 seconds. Polling backs off after
failures. Checks never send HTTP requests or invoke MCP tools.
HTTP/MCP stays **Not observed** until normal traffic arrives. HTTP 200 alone does
not prove MCP success, and an open SSE response is not itself a failure.

Telemetry includes bounded counters and the configured target's scheme, hostname
and port. It excludes the target's path, payloads, tool names, raw client names and
user agents, URL userinfo, query strings and raw errors. Requests are grouped by a
fixed client family classified from the `clientInfo.name` the MCP session reported
at initialize, falling back to the HTTP User-Agent. Requests are collected in minute buckets and
gateway connections are sampled every 15 seconds. The Overview groups history
into 1-minute buckets for 1 hour, 15-minute buckets for 24 hours, and hourly
buckets for 7 days.
Missing samples remain gaps. An interval is marked partial when the server or
gateway that collected that tunnel's aggregates discarded some of them. Metrics
are best-effort.

Speakeasy servers record request metrics, `gram streams` ingests them, and the
gateway polls capable agents for diagnostics and publishes connection history.
None of this has a switch. Deploy the metrics schema and Pub/Sub topology/IAM
before the server.

Gateway publication requires `GRAM_GCP_PROJECT_ID` and permission to publish the
metrics topic; local development can use `PUBSUB_EMULATOR_HOST`. Without a project
ID the gateway logs a warning and forwards traffic without publishing metrics.

Diagnostics enrich the optional protocol. Old agents and gateways continue to
forward traffic; old agents show diagnostics as unsupported. Set
`TUNNEL_DISABLE_DIAGNOSTICS=1` on an agent to turn off its target address,
probes and passive diagnostic counters. The agent then announces
`diagnostics-disabled.v1`, so the dashboard shows that checks are turned off
rather than asking for an upgrade. Agents and gateways can be
rolled back independently.

## Local Validation

Start the local dev stack with `./zero --agent`. The `tunnel-gateway`
pitchfork daemon runs the local gateway with agent `/connect` on `:8090` and
internal forwarding on `:8091`, using Redis for routes.

To exercise the full path, create a tunneled MCP source in the dashboard and
run the agent against any local MCP server with the one-time key it issues:

```bash
TUNNEL_GATEWAY_URL=ws://localhost:8090/connect \
TUNNEL_KEY=<one-time tunnel key> \
TUNNEL_LOCAL_MCP_URL=<local MCP server url> \
TUNNEL_SERVICE_VERSION=dev \
go run ./tunnel/cmd/tunnel-agent
```

## Tests

```bash
mise exec -- go test ./tunnel/...
mise run test:server ./internal/tunneledmcp/...
```

`server/internal/mcp` covers the production MCP serve path that routes tunneled
MCP servers through the remote MCP proxy stack.
