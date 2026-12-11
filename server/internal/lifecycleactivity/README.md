# Organization activity evidence

GRW-489 provides a read-only, internal evidence boundary for GRW-496 adapters and
the GRW-504 report-only classifier. It does not implement the classifier, warning
sender, sweep, disablement, or restoration. No signals are newly collected.

## Contract

`Read(ctx, Window, ...Source)` reads an exact organization over `[From, To)`, at
most 90 days. There is deliberately no selected-user or selected-project filter.
Configure the application sources required by the recurring assessment. Keep
failures of those configured sources explicit; historical HTTP logs are not a
required recurring source. Sources have unique stable names; at most
16 are accepted, each with a five-second context deadline. Adapters must honor
cancellation and impose their own page/row limits.

Each source returns its latest qualifying timestamp, separately classified
staff-support timestamp, unclassified activity timestamp, state, and completeness.
`UnclassifiedLatest` retains trusted-organization observations whose customer
versus staff attribution is unavailable. It never sets customer-positive state;
on its own it leaves the source unavailable, and always makes it incomplete.
`positive` wins even when the same source's later page fails. `successful_empty` means only that a successful,
exhaustive bounded read found no qualifying evidence; it is **not proof of
inactivity**, historical coverage, or sufficient retention. `unavailable` covers
failed/incomplete reads with no positive timestamp. Positive evidence from other
sources survives either condition. Raw provider errors, audit snapshots, request
bodies, actor identities, tool arguments and credentials do not enter reports.

`Complete` describes query exhaustion, not recording coverage. Out-of-window
source timestamps are discarded and mark that source incomplete. Staff-support
activity is explicit and never silently presented as customer activity.

This read holds no lifecycle lock and does not create an atomic cross-source
snapshot. Consumers must revalidate activity before a lifecycle action and must
not interpret a missing adapter or unavailable evidence as permission to disable.
MCP/workload adapters implement `Source` without a new writer or recorder.

## Product surfaces

No public API, dashboard or staff-admin workflow changes. Platform MCP and Admin
MCP parity require no tool changes: this is an internal evidence adapter boundary,
not a newly exposed operation. No dashboard/demo-seed data shape changes.

## Composition

```go
sources := lifecycleactivity.NewPostgresSources(db)
// Append the GRW-496 MCP/workload sources when available.
report, err := lifecycleactivity.Read(ctx, window, sources...)
```

This recurring composition does not include HTTP logs. Missing historical-log
access does not add a required unavailable source to the recurring report.
Existing key last-use timestamps are conservative deferral evidence, not proof
of exact request admission or staff attribution.

## Mandatory final broad scan before demotion

A recurring assessment identifies candidates; it does not authorize demotion.
Before demotion, GRW-513 must complete a final broad scan and recheck activity
and eligibility. The broader scan can include historical HTTP logs alongside
application evidence. A failed, unavailable, or incomplete final scan leaves
demotion pending. Qualifying renewed activity cancels/resets the inactivity
action. Only a completed final scan that still supports inactivity permits
demotion, subject to the other lifecycle safeguards.

This package does not implement that orchestration or a durable scan-completion
gate. A successful `Read` call or a source's `Complete` flag is not evidence that
the final broad scan has run. The final-check owner must implement and test the
gate; a recurring report cannot stand in for it. See the
[historical-log adapter boundary](requests.md) for that future integration.

See [PostgreSQL source semantics](postgres.md) for audit pagination and attribution,
API-key snapshot limits, and sign-in provider-time/retention behavior.
