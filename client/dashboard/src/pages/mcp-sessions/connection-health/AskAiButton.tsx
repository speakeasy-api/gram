import { useInsightsState } from "@/components/insights-context";
import { Button } from "@/components/ui/Button";
import { Icon } from "@/components/ui/Icon";
import { cn } from "@/lib/utils";
import { useRoutes } from "@/routes";
import { useNavigate } from "react-router";
import { ASK_AI_LABEL, useCanAskAi } from "./askAi";
import { useAskAiTarget } from "./askTarget";
import { investigationPrompt, type Investigation } from "./investigation";

function useInvestigate(): (investigation: Investigation) => void {
  const routes = useRoutes();
  const navigate = useNavigate();
  const { available, setIsExpanded, sendPrompt } = useInsightsState();
  const target = useAskAiTarget();
  return (investigation) => {
    const prompt = investigationPrompt(investigation);
    if (target) {
      target(prompt);
      return;
    }
    if (!available) {
      sendPrompt(prompt);
      void navigate(routes.chat.conversation.href("new"));
      return;
    }
    setIsExpanded(true);
    sendPrompt(prompt);
  };
}

/**
 * Sends the facts on screen to the assistant. Shown only to people who can use it.
 * `live` moves at rest (the one in a problem's panel); otherwise it is still until hovered.
 */
export function AskAiButton({
  investigation,
  onLaunched,
  live = false,
  label = ASK_AI_LABEL,
  "aria-label": ariaLabel,
  className,
}: {
  investigation: Investigation;
  /** Called once the question is sent, e.g. to close the sheet over the dock. */
  onLaunched?: () => void;
  live?: boolean;
  label?: string;
  "aria-label"?: string;
  className?: string;
}): JSX.Element | null {
  const canAsk = useCanAskAi();
  const investigate = useInvestigate();
  if (!canAsk) return null;
  return (
    <span className={cn("ask-ai shrink-0", live && "ask-ai-live", className)}>
      <Button
        variant="brand"
        brandFollowsCursor={false}
        className="ask-ai-button"
        aria-label={ariaLabel}
        onClick={() => {
          // Close first: a later close would navigate back from the chat.
          onLaunched?.();
          investigate(investigation);
        }}
      >
        <Button.LeftIcon>
          <Icon name="sparkles" className="ask-ai-sparkle size-4" />
        </Button.LeftIcon>
        <Button.Text>{label}</Button.Text>
      </Button>
      <span className="ask-ai-wash" aria-hidden />
    </span>
  );
}
