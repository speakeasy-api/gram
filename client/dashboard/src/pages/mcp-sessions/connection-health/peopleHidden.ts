import { useRiskContentRestricted } from "@/pages/security/use-risk-content-restricted";

/**
 * Whether people are hidden, as the first answer present says. Before any
 * answer, whether this is a support or impersonated session, which the server
 * hides people for.
 */
export function usePeopleHidden(
  ...answers: ({ peopleHidden?: boolean } | undefined)[]
): boolean {
  const supportSession = useRiskContentRestricted();
  const answer = answers.find((a) => a !== undefined);
  return answer ? answer.peopleHidden === true : supportSession;
}
