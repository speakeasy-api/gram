import { useOrganization } from "@/contexts/Auth";
import { orgAdminReadScope } from "@/lib/demo";
import { InlineEmptyState } from "@/components/inline-empty-state";
import { RequireScope } from "@/components/require-scope";
import { Button } from "@/components/ui/Button";
import { useRoutes } from "@/routes";
import { Link } from "react-router";

/** Keep Guardrails bookmarks useful without duplicating the target editor. */
export function ShadowAITargetsTab(): JSX.Element {
  const routes = useRoutes();
  const organization = useOrganization();
  return (
    <RequireScope scope={orgAdminReadScope(organization.slug)} level="page">
      <InlineEmptyState
        icon="radar"
        heading="Shadow AI configuration has moved"
        description="Review scan results and manage the AI tools device agents scan for on the Shadow AI page."
        action={
          <Button asChild>
            <Link to={`${routes.shadowMCP.href()}?tab=targets`}>
              <Button.Text>Open Shadow AI configuration</Button.Text>
            </Link>
          </Button>
        }
      />
    </RequireScope>
  );
}
