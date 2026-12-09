export function matchesAllGitHubRepositories(
  issuer: string,
  subject: string,
  matchKind: string,
): boolean {
  if (matchKind !== "wildcard" || !subject.endsWith("*")) return false;
  const prefix = subject.slice(0, -1);
  // The standard GitHub subject starts with "repo:" before the owner and
  // repository. A wildcard that ends before either name matches them all.
  // Verification compares the token issuer with the stored spelling exactly.
  return (
    prefix.length > 0 &&
    "repo:".startsWith(prefix) &&
    issuer === "https://token.actions.githubusercontent.com"
  );
}
