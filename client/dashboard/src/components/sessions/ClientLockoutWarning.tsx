import { Alert } from "@/components/ui/Alert";
import { locksOutNewClients } from "./client-lockout";
import { RegisterClientAction } from "./RegisterClientAction";
import { useIssuerClientManagement } from "./useCanManageIssuerClients";

/**
 * Warns that client documents and self-registration are both off. It warns
 * rather than blocks: a closed client list is a legitimate choice, and it can
 * be undone at any time. It names this one combination only, so it never
 * claims to be the only setting that can turn a client away.
 */
export function ClientLockoutWarning({
  issuerId,
  clientDocumentMode,
  selfRegistrationMode,
}: {
  issuerId: string;
  /** The client document (CIMD) mode, saved or as currently selected. */
  clientDocumentMode: string | null | undefined;
  /** The self-registration (DCR) mode, saved or as currently selected. */
  selfRegistrationMode: string | null | undefined;
}): JSX.Element | null {
  if (!locksOutNewClients(clientDocumentMode, selfRegistrationMode)) {
    return null;
  }
  return <LockoutAlert issuerId={issuerId} />;
}

/**
 * The alert itself, rendered only once there is a lockout to warn about, so
 * the permission lookup behind its call to action runs only then.
 */
function LockoutAlert({ issuerId }: { issuerId: string }): JSX.Element {
  const { canManage: canRegister, resolved } =
    useIssuerClientManagement(issuerId);
  return (
    <Alert
      variant="warning"
      title="New MCP clients can't connect by themselves"
    >
      <div className="flex flex-col gap-3">
        <span>
          With client documents and self-registration both off, only clients
          that already registered here can sign in. That includes
          Speakeasy&apos;s assistants: one that hasn&apos;t connected yet
          can&apos;t.
          {/* Waits for the permission check, so an admin never first reads
              the "ask an admin" it answers until then. */}
          {resolved && (
            <>
              {" "}
              To let a new client in,{" "}
              {canRegister
                ? "register it yourself"
                : "ask an admin to register it"}
              . That works only for clients that can keep a client secret.
            </>
          )}
        </span>
        {resolved && canRegister && (
          <div>
            <RegisterClientAction issuerId={issuerId} />
          </div>
        )}
      </div>
    </Alert>
  );
}
