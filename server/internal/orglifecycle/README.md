# Organization lifecycle consumer contract

`orglifecycle.State` is the persisted policy state. The mutation and work-authorization entrypoints live in `admin`; existing account source writers use `orglifecycle` to invalidate stale decisions without an import cycle.

## Synchronization and episodes

Acquire the canonical `organization_metadata` row lock before lifecycle or dependent resource rows. Mutations take `FOR UPDATE`; execution admission may take the conflicting `FOR SHARE` lock. Keep the lock through the protected database operation and commit state and audit together.

`State.EndEpisode` centralizes returning to active state, recording cancellation linkage and clearing the warning schedule. It deliberately does not change generation, eligibility, recovery deadlines, access or recorded outcomes. Each caller applies its own transition policy to those fields.

An operation replay is a receipt, not renewed authorization. Call `admin.CheckOrganizationLifecycleWorkTx` with the expected generation before protected work and revalidate when recording completion. Database checks do not make external provider requests transactional.

## Restoration admission

Restoration requires a `succeeded` receipt for `revoke_credentials` in the current episode, in addition to fresh recovery authority and the unexpired restoration deadline. Missing, failed, or skipped revocation receipts deny both restore work admission and the access transition. `FreshAuthority` attests to the recovery authority only; it does not invalidate old credentials. Record successful revocation only after previously issued credentials have actually been fenced. The provider executor remains responsible for performing that revocation.

## Purge lock anchor (GRW-547)

**Retain the canonical `organization_metadata` row throughout purge and after completion.** Anonymize retained account fields according to the approved retention policy; do not delete the row or recreate the identity. It remains the synchronization anchor for authorization, outcome recording, retries and the final transition to `purged`. Keep access disabled.

The lifecycle tables intentionally have no cascading foreign key: they retain the policy and operation history. Their survival does not provide an alternative lock if metadata is deleted. Both mutation and work authorization fail closed when the metadata row is absent.

A purge consumer must:

1. Begin purge at or after the original retrieval deadline using the current generation.
2. Preserve the metadata anchor while removing account resources and anonymizing retained history.
3. Revalidate the generation and record each cleanup outcome: `purge_database`, `purge_objects`, `purge_analytics`, `purge_cache`, `purge_external`, and `anonymize_history`. Every step requires a terminal receipt: `succeeded` for completed cleanup or `skipped` when not applicable. Missing or failed receipts block successful verification and completion. Retries never change the original disablement or recovery deadlines.
4. Record successful `verify_purge` only after actual cleanup verification, then invoke `finish_purge`. Verification cannot be skipped; failed verification can be retried. Successful verification requires all cleanup receipts above, which are immutable once succeeded or skipped, binding verification to those outcomes. The executor remains responsible for verifying physical cleanup; receipts alone do not prove erasure.
5. Retain the disabled metadata anchor and lifecycle tombstone for subsequent inspection and stale-work rejection.

`TestOrganizationLifecyclePurgeCompletionRetainsMetadataAnchor` verifies the persistence contract across committed begin/step/finish transactions. It does not implement or certify physical cleanup. GRW-547's executor tests must additionally verify actual resource erasure, approved anonymization, retries and late completions while preserving the anchor.
