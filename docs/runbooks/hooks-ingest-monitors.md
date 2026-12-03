# Hooks ingest monitors

These Datadog monitors tell oncall when device hooks stop reaching Speakeasy, before customers do. They are defined in Terraform in `speakeasy-api/gram-infra` (`infra/terraform/k8s/datadog-monitors-hooks.tf`), run in prod only, and notify `#oncall-gram`.

```mermaid
flowchart LR
  D[Device hooks binary] -->|live| R[POST /rpc/hooks.*]
  D -->|can't reach us| S[Local spool]
  S -->|reconnect| R
  R --> APM[APM trace metrics] --> M1[Ingest error rate]
  R --> H[hooks.event.duration] --> M2[Gating p95 latency]
  H --> M3[Org event volume drop]
  R --> L[hooks_ingest logs, replayed=true] --> M4[Replay spike]
```

Two older monitors are still managed in the Datadog UI: the 5xx count per route and the Synthetics gating check (see DNO-501).

Useful places for every monitor:

- [Hooks & OTEL ingestion dashboard](https://app.datadoghq.com/dashboard/7bz-6ab-j52)
- APM traces: `env:prod service:gram-server resource_name:post_/rpc/hooks*`
- Logs: `service:gram-server env:prod @gram.component:hooks`

## Ingest error rate

**Fires when** more than 5% (warn 2%) of requests to one hooks ingest route fail over 15 minutes. Routes: `hooks.ingest`, the legacy `hooks.claude`, `hooks.cursor` and `hooks.codex`, and `hooks.otel/v1/{logs,metrics}`. The denominator is floored at 100 requests, so a quiet legacy route needs several failures to fire.

**Why it matters:** a failed gating event blocks the prompt or tool call for orgs that fail closed, and drops the event for everyone else.

**What to do:**

1. Open the error spans for the route in APM and group by `error.message`.
2. Check whether a deploy just went out. If errors started with it, roll back.
3. If the errors come from a dependency (Postgres, Redis, ClickHouse, the risk judge), follow that dependency's runbook.
4. Legacy routes are unauthenticated, so they have no org tag. For them you can only see the total.

## Gating latency

**Fires when** p95 of `hooks.event.duration` for a gating event is over 1s (warn 0.75s) for 10 minutes. Gating events are `prompt.submitted` and `tool.requested` from `hooks.ingest`, plus the legacy `userpromptsubmit`, `pretooluse`, `beforesubmitprompt` and `beforemcpexecution`. Normal p95 is about 0.2s.

**Why it matters:** the agent waits on every gating event. Past the 1s budget the server answers from the org's fail-open setting, so policy may not be enforced.

**What to do:**

1. Split the metric by `gram.hook.risk_scanned`. If only scanned events are slow, the risk judge is the cause; see [judge-timeout-monitors.md](judge-timeout-monitors.md).
2. Otherwise sort the APM spans for the route by duration and look at the slowest child span (Postgres, Redis session cache).
3. Split by `gram.org.slug` to see whether one org's policies are the cause.

## Org event volume drop

**Fires when** an org sends less than a fifth of its hook events from the same 4 hours last week. The comparison adds 500 to both sides, so only orgs with more than about 2,000 events in that window can fire. Events without an org (unauthenticated legacy traffic) are excluded.

**Why it matters:** when hooks break on a device, nothing errors on our side. The events just stop.

**What to do:**

1. Check whether the drop is real: holidays, offboarding, or a known rollout to that org.
2. Look for `hooks.delivery_failure` and `hooks.install_failure` for the org, grouped by `gram.hook.delivery.cause` or `gram.hook.install.cause`.
3. Check the org's Hooks tab in the admin dashboard for outdated or legacy installs, and the rollout state in [hooks-version-rollout.md](hooks-version-rollout.md).
4. Check for 401s on `hooks.ingest` for the org: an API key may have been revoked.
5. If the org's hooks are broken, contact the customer through their usual channel.

## Replay spike

**Fires when** more than 5 orgs (warn 3) send replayed hook events within 30 minutes. Clients spool events they could not deliver and replay them with `replayed: true` once they reconnect. One laptop catching up after sleep can replay hundreds of events, so the monitor counts orgs, not events.

**Why it matters:** many orgs replaying at once means clients could not reach us shortly before. Look for the outage that caused it, even if it is over.

**What to do:**

1. Look at the 30 to 60 minutes before the spike: ingress errors, 5xx on the hooks routes, deploys, and Cloudflare or GKE incidents.
2. Group the device-side `hooks.delivery_failure` metric by `gram.hook.delivery.cause` to see what clients saw (timeouts, DNS, TLS, 5xx).
3. If the outage is over and replays are draining, no action is needed beyond writing up the cause.
