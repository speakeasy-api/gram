import { useInsightsState } from "@/components/insights-context";
import { Button } from "@/components/ui/Button";
import { Icon } from "@/components/ui/Icon";
import { useProject } from "@/contexts/Auth";
import { useProjectAssistantAvailable } from "@/hooks/useAssistantsAvailability";
import { useRBAC } from "@/hooks/useRBAC";
import { useRoutes } from "@/routes";
import { useNavigate } from "react-router";
import { investigationPrompt, type Investigation } from "./investigation";

function useInvestigate(): (investigation: Investigation) => void {
  const routes = useRoutes();
  const navigate = useNavigate();
  const { available, setIsExpanded, sendPrompt } = useInsightsState();
  return (investigation) => {
    const prompt = investigationPrompt(investigation);
    if (!available) {
      sendPrompt(prompt);
      void navigate(routes.chat.conversation.href("new"));
      return;
    }
    setIsExpanded(true);
    sendPrompt(prompt);
  };
}

/** "Ask AI to investigate", shown only to people who can use the assistant. */
export function AskAiButton({
  investigation,
  onLaunched,
}: {
  investigation: Investigation;
  /** Called once the question is sent, e.g. to close the sheet over the dock. */
  onLaunched?: () => void;
}): JSX.Element | null {
  const project = useProject();
  const { hasScope } = useRBAC();
  const assistantsAvailable = useProjectAssistantAvailable();
  const investigate = useInvestigate();
  // Without a project assistant to answer, the chat would only ask for an admin.
  const { assistantNeedsAdmin } = useInsightsState();
  if (
    !assistantsAvailable ||
    assistantNeedsAdmin ||
    !hasScope("assistant:read", undefined, project.id)
  )
    return null;
  return (
    <Button
      variant="secondary"
      onClick={() => {
        // Close first: a later close would navigate back from the chat.
        onLaunched?.();
        investigate(investigation);
      }}
    >
      <Button.LeftIcon>
        <Icon name="sparkles" className="size-4" />
      </Button.LeftIcon>
      <Button.Text>Ask AI to investigate</Button.Text>
    </Button>
  );
}
