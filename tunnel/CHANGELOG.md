# tunnel

## 0.4.0

### Minor Changes

- 181c8c6: A tunneled MCP server no longer stops answering for up to 10 seconds while Speakeasy restarts a tunnel gateway, which happens on every deploy. Before, a restarting gateway stopped routing traffic to its tunnels before their agents reconnected elsewhere, so every request in between failed with "This MCP server can't be reached right now".
  
  Agents from this release move to another gateway when asked, so their tunnel keeps answering throughout, and requests already in flight get up to 10 seconds to finish. Older agents are disconnected as soon as their gateway starts restarting, so they reconnect in about a second; requests still in flight on them at that moment fail. Upgrade the tunnel agent to avoid both.
  
  Anonymous MCP sessions that were started through the restarting gateway still need to initialize again, as before.
- 801e0ee: Anonymous sessions on a public tunneled MCP server now survive a tunnel gateway restart. Before, every such session that went through the restarting gateway ended, and the MCP client had to start a new one. Now, once that gateway stops serving the tunnel, the session moves to the gateway its tunnel agent reconnected to. While the agent is still reconnecting, requests get a retryable 503 for up to 30 seconds instead of ending the session. This needs the tunnel agent from this release; sessions through older agents still end as before. A session still ends if its agent reconnects to the same gateway, as it did before.

### Patch Changes

- 5a4fc58: Redis clients can use TLS. Setting `GRAM_REDIS_CACHE_CA` (`TUNNEL_REDIS_CA` for the tunnel gateway) to the PEM CA of the instance makes its clients connect with TLS 1.2 or newer and accept only a server certificate that chains to that CA; `GRAM_REDIS_NEXT_CA` does the same for the instance switch's next instance, so the switch can move between a plaintext and a TLS instance. The names in the server certificate are not checked, since clients connect by IP address and the CA is issued per instance. A CA that is set but empty or unreadable fails startup. Pooled TLS connections through the switch are reused instead of being redialled. With no CA set, clients connect exactly as before.

## 0.3.0

### Minor Changes

- 635e382: The Speakeasy server binary (every command, including mcp, worker, streams and admin), pystreams and the tunnel gateway require a `GRAM_PARTITION` setting (`us` or `eu`) naming the partition they run in. There is no default: each refuses to start when it is missing, empty or unknown, so a deployment cannot silently run as the wrong partition. Each tags its logs with `gram.partition`; the server and pystreams also put it on their traces and metrics. `gram version` and help output work without it. Local development sets `GRAM_PARTITION=us` in `mise.toml`.

## 0.2.1

### Patch Changes

- 49f5d2c: Add opt-in hooks that distinguish local request setup failures, private-connection capacity, and platform availability checks for MCP connection history. Nothing enables them yet, so connection history and request responses do not change. Tunnel gateways now label their own forward-token refusals with an internal status.

## 0.2.0

### Minor Changes

- b772e91: Show connected tunnel agents, target network checks, and MCP request history in the dashboard. Agents report aggregate HTTP progress when a gateway with diagnostics enabled polls them without collecting payloads or making MCP calls. Existing agents continue forwarding traffic.

## 0.1.1

### Patch Changes

- 3509e3e: The tunnel agent now forwards a tunneled OAuth call, such as a token exchange, to the request's own path on the host pinned by `TUNNEL_LOCAL_MCP_URL`, instead of appending that path to the pinned URL's path. With a `TUNNEL_LOCAL_MCP_URL` that carries a path, for example a Snowflake-managed MCP server URL, the old behavior sent the token request to a URL that does not exist, so logins through an identity provider bound to the tunnel failed with an empty 404. Any query pinned in `TUNNEL_LOCAL_MCP_URL` is kept on these forwards.

## 0.1.0

### Minor Changes

- 3e492c4: The Gram tunnel agent is now available as a public Docker image (linux/amd64 and linux/arm64):

  ```
  docker pull ghcr.io/speakeasy-api/gram-tunnel-agent:latest
  ```

  This is the image the Docker and Kubernetes setup instructions on the tunneled MCP server page use.
