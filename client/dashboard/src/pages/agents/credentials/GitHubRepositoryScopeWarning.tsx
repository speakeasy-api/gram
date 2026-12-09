import { Alert } from "@/components/ui/Alert";

export function GitHubRepositoryScopeWarning(): JSX.Element {
  return (
    <Alert variant="warning" title="This rule can trust any GitHub repository">
      This rule can allow unintended repositories to authenticate as this agent.
      Restrict it to the intended owner and repository.
    </Alert>
  );
}
