import { useSession } from "@/contexts/Auth";

/** Matches the two dashboard session types refused by RefuseImpersonatedSession. */
export function useIsSupportSession(): boolean {
  const session = useSession();
  return Boolean(session.organizationOverride || session.impersonatorEmail);
}
