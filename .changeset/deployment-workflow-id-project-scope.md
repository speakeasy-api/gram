---
"server": patch
---

Scope deployment processing Temporal workflow IDs to the owning project and deployment ID (`v2:process-deployment:<project_id>:<deployment_id>`), scope `GetDeploymentByIdempotencyKey` status lookups to the caller's project, and validate the `Idempotency-Key` header on `deployments.create` (non-empty, at most 255 bytes, valid UTF-8, no control characters).
