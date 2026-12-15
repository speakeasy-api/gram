/** The access rule the setup saved: which of Claude's tokens are this agent. */
export type SignInRule = { subject: string; matchKind: "exact" | "wildcard" };

/** One sign-in as the agent, as much of it as the check reads. */
type SignIn = {
  subjectKind?: string;
  workloadSubject?: string;
  createdAt: Date;
};

/**
 * Whether a sign-in is a new one Claude made through this setup, after the
 * step was opened.
 *
 * An agent's sign-ins include ones it made itself and ones from every other
 * platform that federates as it, from any time. Only a platform's sign-in,
 * under the rule this setup saved, made since the reader was asked to test,
 * says that this setup works.
 *
 * When a sign-in was last used is not evidence: the gateway records it at most
 * once every few minutes, so a sign-in from before the step can be used after
 * it without its time moving. A sign-in made before the step is therefore
 * never counted, however recently it was used.
 */
export function isSignInFromThisSetup(
  signIn: SignIn,
  rule: SignInRule,
  since: Date,
): boolean {
  if (signIn.subjectKind !== "workload") return false;
  if (signIn.createdAt < since) return false;
  const subject = signIn.workloadSubject ?? "";
  // A wildcard rule is a prefix followed by one trailing star.
  return rule.matchKind === "wildcard"
    ? subject.startsWith(rule.subject.replace(/\*$/, ""))
    : subject === rule.subject;
}

/**
 * The saved rule that lets a platform in as the agent, for the check to match
 * sign-ins against. The saved rule and not the form: the form can be edited or
 * cleared without saving. A rule for another platform says nothing about this
 * one, so it is no rule at all here.
 */
export function savedSignInRule(
  issuer: string,
  held: { issuer: string; subject: string; matchKind: string } | null,
): SignInRule | null {
  if (held === null || held.issuer !== issuer || held.subject === "") {
    return null;
  }
  return {
    subject: held.subject,
    matchKind: held.matchKind === "wildcard" ? "wildcard" : "exact",
  };
}
