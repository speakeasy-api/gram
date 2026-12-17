import { createFileRoute } from "@tanstack/react-router";
import { ChatTranscriptBackfillsPage } from "@/pages/chat-transcript-backfills/ChatTranscriptBackfills";

export const Route = createFileRoute("/chat-transcript-backfills")({
  component: ChatTranscriptBackfillsPage,
  staticData: { crumb: "Chat transcript backfills" },
});
