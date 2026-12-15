import { createFileRoute, redirect } from "@tanstack/react-router";

export const Route = createFileRoute("/organizations/$idOrSlug/mcp-sign-in/")({
  beforeLoad: ({ params }) => {
    throw redirect({
      to: "/organizations/$idOrSlug/mcp-sign-in/client-registration",
      params,
      replace: true,
    });
  },
});
