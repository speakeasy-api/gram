import { useFeatureFlag } from "@/hooks/useFeatureFlag";
import { FEATURE_FLAGS } from "@/lib/featureFlags";

/**
 * What an organization's members read wherever an API key is issued while the
 * daily job revokes its unused keys, so nobody learns it from a failing
 * integration.
 */
const IDLE_KEY_REVOCATION_NOTICE =
  "Unused keys are revoked after 30 days. On the free plan, a key is also revoked once it goes 30 days without use.";

/**
 * The notice unless the organization's dry-run kill switch is on, and
 * undefined while it is. The server revokes idle keys by default, so an off,
 * loading, missing or failed flag all show it.
 */
export function useIdleKeyRevocationNotice(): string | undefined {
  const dryRun = useFeatureFlag(FEATURE_FLAGS.idleApiKeyRevocationDryRun);
  return dryRun.status === "enabled" ? undefined : IDLE_KEY_REVOCATION_NOTICE;
}
