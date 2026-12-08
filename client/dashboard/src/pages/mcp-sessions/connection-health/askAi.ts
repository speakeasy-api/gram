import { useInsightsState } from "@/components/insights-context";
import { useOrganization, useProject, useSession } from "@/contexts/Auth";
import { useProjectAssistantAvailable } from "@/hooks/useAssistantsAvailability";
import { useRBAC } from "@/hooks/useRBAC";

export const ASK_AI_LABEL = "Ask AI to help fix this";

/** Whether the person can use the assistant to help fix a connection, which is when the button shows. */
export function useCanAskAi(): boolean {
  const project = useProject();
  const organization = useOrganization();
  const session = useSession();
  const { hasScope, grantsCurrent } = useRBAC();
  const assistantsAvailable = useProjectAssistantAvailable();
  // The click opens the Project Assistant, so the button shows only while a question would reach
  // it. Its lookup starts when the app loads, so the wait is short.
  const { canUseProjectAssistant } = useInsightsState();
  // The assistant's platform tools work only for a live admin of this organization; anyone else
  // would get back only what the panel already says. A support or impersonation session is not a
  // live membership, so its tools refuse it too.
  const supportSession =
    Boolean(session.impersonatorEmail) || session.organizationOverride;
  return (
    assistantsAvailable &&
    canUseProjectAssistant &&
    !supportSession &&
    // Grants from before a role preview change do not count until the new ones arrive.
    grantsCurrent &&
    hasScope("org:admin", organization.id) &&
    hasScope("assistant:read", undefined, project.id)
  );
}
