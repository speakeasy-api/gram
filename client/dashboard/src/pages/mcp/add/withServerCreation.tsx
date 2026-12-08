import { RequireScope } from "@/components/require-scope";
import { useProject } from "@/contexts/Auth";
import * as authz from "@/lib/authz.gen";
import type { ComponentType } from "react";

/**
 * Creating a server or gateway needs write on the project's servers as a
 * whole; write on some servers is not enough. OpenAPI upload and functions
 * onboarding stay outside it: they deploy a source, which project write covers.
 */
export function withServerCreation(Page: ComponentType): () => JSX.Element {
  return function ServerCreationPage() {
    const project = useProject();
    return (
      <RequireScope check={authz.mcpServers(project.id).write()} level="page">
        <Page />
      </RequireScope>
    );
  };
}
