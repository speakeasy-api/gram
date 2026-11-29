import { SettingsSection } from "@/components/detail/settings-section";
import { RequireScope } from "@/components/require-scope";
import { Button } from "@/components/ui/Button";
import * as Dialog from "@radix-ui/react-dialog";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import {
  InfoIcon,
  LockIcon,
  LockOpenIcon,
  PencilIcon,
  TriangleAlertIcon,
} from "lucide-react";
import { type ReactNode, useRef, useState } from "react";
import { RedirectHostsEditor, RegisteredVia } from "./RedirectHostsEditor";
import {
  SAVE_SCOPE,
  editPathFor,
  settingsFooterHint,
  useSaveProviderSettings,
} from "./providerSettings";
import {
  hostCount,
  indexRedirectClients,
  redirectImpact,
  redirectImpactTitle,
  sortedHosts,
  type RedirectClient,
} from "./redirectHosts";

import "./AllowedRedirectHostsSection.css";

function HostsCallout({
  tone = "info",
  title,
  children,
}: {
  tone?: "info" | "warning";
  title: string;
  children: ReactNode;
}): JSX.Element {
  const Icon = tone === "warning" ? TriangleAlertIcon : InfoIcon;
  return (
    <div className="redirect-hosts-callout" data-tone={tone} role="status">
      <Icon aria-hidden="true" />
      <div>
        <strong>{title}</strong>
        {children}
      </div>
    </div>
  );
}

export function AllowedRedirectHostsSection({
  issuer,
  editableProjectId,
  registeredClients,
  inventoryLoading,
  retryInventory,
}: {
  issuer: UserSessionIssuer;
  editableProjectId?: string;
  registeredClients?: RedirectClient[];
  inventoryLoading?: boolean;
  retryInventory?: () => void;
}): JSX.Element {
  const path = editPathFor(issuer, editableProjectId);
  const [editing, setEditing] = useState(false);
  const [confirmOff, setConfirmOff] = useState<string>();
  const editorTrigger = useRef<HTMLButtonElement>(null);
  const turnOffTrigger = useRef<HTMLButtonElement>(null);
  const [saveAction, setSaveAction] = useState<"edit" | "turn-off">();
  const saved = sortedHosts(issuer.allowedRedirectHosts ?? []);
  const restricted = saved.length > 0;
  const savedKey = saved.join("\n");
  const offIsStale = confirmOff !== undefined && confirmOff !== savedKey;
  const byHost = indexRedirectClients(registeredClients ?? []);
  const hosts = sortedHosts([...saved, ...byHost.keys()]);
  const allowed = new Set(saved);
  const { fullyBlocked, partiallyBlocked, unsupportedClients, blockedByHost } =
    redirectImpact(registeredClients ?? [], allowed);
  const impactTitle = redirectImpactTitle(fullyBlocked, partiallyBlocked);
  const update = useSaveProviderSettings(issuer, path, () => {
    setEditing(false);
    setConfirmOff(undefined);
  });
  const StatusIcon = restricted ? LockIcon : LockOpenIcon;
  const turnOffError =
    offIsStale && !update.isPending
      ? "The saved restriction changed. Reopen this confirmation to continue."
      : saveAction === "turn-off"
        ? update.error?.message
        : undefined;

  return (
    <SettingsSection id="allowed-redirect-hosts">
      <SettingsSection.Header>
        <SettingsSection.Title className="redirect-hosts-heading">
          Allowed redirect hosts
        </SettingsSection.Title>
        <SettingsSection.Description className="redirect-hosts-description">
          Choose which hosts clients can send people back to after they sign in.
          {restricted
            ? " Sign-in codes only reach hosts on this list."
            : " While the restriction is off, clients can use any redirect host they registered."}
        </SettingsSection.Description>
      </SettingsSection.Header>
      <SettingsSection.Panel className="redirect-hosts-card">
        <SettingsSection.Body className="redirect-hosts-body">
          <div className="redirect-hosts-status">
            <span
              className="redirect-hosts-status-icon"
              data-tone={restricted ? "ok" : undefined}
            >
              <StatusIcon aria-hidden="true" />
            </span>
            <div>
              <div className="redirect-hosts-status-title">
                {restricted
                  ? `Restricted to ${hostCount(saved.length)}`
                  : "Any host"}
                <span
                  className="redirect-hosts-tag"
                  data-tone={restricted ? "ok" : undefined}
                >
                  {restricted && <span className="redirect-hosts-dot" />}
                  {restricted ? "On" : "Off"}
                </span>
              </div>
              <p className="redirect-hosts-description">
                {restricted
                  ? "Clients can only send people back to the hosts below. Registrations that point anywhere else are rejected."
                  : "Clients can send people back to any host they register."}
                {!restricted &&
                  hosts.length > 0 &&
                  ` ${hosts.length === 1 ? "This host is" : `These ${hostCount(hosts.length)} are`} in use today.`}
              </p>
            </div>
          </div>
        </SettingsSection.Body>
        {hosts.length > 0 && (
          <div className="redirect-hosts-table-wrap">
            <table className="redirect-hosts-table">
              <thead>
                <tr>
                  <th scope="col">Host</th>
                  <th scope="col">Used by</th>
                  <th scope="col">
                    {restricted ? "Status" : "Registered via"}
                  </th>
                </tr>
              </thead>
              <tbody>
                {hosts.map((host) => {
                  const clients = byHost.get(host);
                  const blocked = !allowed.has(host);
                  return (
                    <tr key={host}>
                      <th scope="row">
                        <code>{host}</code>
                      </th>
                      <td>
                        {clients ? (
                          clients.map((client) => client.name).join(", ")
                        ) : (
                          <span className="redirect-hosts-muted">
                            {registeredClients ? "No client yet" : "—"}
                          </span>
                        )}
                      </td>
                      <td>
                        {restricted ? (
                          <span
                            className="redirect-hosts-tag"
                            data-tone={
                              blocked ? "warning" : clients ? "ok" : undefined
                            }
                          >
                            {blocked ? "Blocked" : "Allowed"}
                          </span>
                        ) : (
                          <span className="redirect-hosts-via">
                            <RegisteredVia clients={clients} />
                          </span>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
        <div className="redirect-hosts-notices">
          {!registeredClients ? (
            <div className="redirect-hosts-inventory" role="status">
              {inventoryLoading
                ? "Loading registered redirect hosts…"
                : retryInventory
                  ? "Couldn’t load registered redirect hosts. Reload the inventory before making changes."
                  : "You don’t have access to the complete redirect inventory. Ask an administrator with access to the registration projects to make changes."}
              {!inventoryLoading && retryInventory && (
                <Button size="sm" variant="secondary" onClick={retryInventory}>
                  Retry
                </Button>
              )}
            </div>
          ) : !restricted && hosts.length === 0 ? (
            <HostsCallout title="No registered redirect hosts yet">
              <p>You can add a host before a client uses it.</p>
            </HostsCallout>
          ) : restricted && impactTitle ? (
            <HostsCallout tone="warning" title={impactTitle}>
              {blockedByHost.size > 0 && (
                <p>
                  Some redirects use hosts outside the list. Add those hosts, or
                  ask the clients to register again.
                </p>
              )}
            </HostsCallout>
          ) : null}
          {unsupportedClients.size > 0 && (
            <HostsCallout
              tone="warning"
              title="Some redirects do not support exact host matching"
            >
              <p>
                {restricted
                  ? "These redirects are blocked: "
                  : "Turning on host restriction blocks these redirects: "}
                {[...unsupportedClients.values()]
                  .map((client) => client.name)
                  .join(", ")}
                .
              </p>
            </HostsCallout>
          )}
        </div>
        <SettingsSection.Footer className="redirect-hosts-footer">
          <SettingsSection.FooterHint className="redirect-hosts-hint">
            {path.kind === "elsewhere"
              ? settingsFooterHint(path)
              : restricted
                ? "Exact host matches. Port and path are ignored."
                : "Recommended once your list of clients is stable."}
          </SettingsSection.FooterHint>
          {path.kind !== "elsewhere" && (
            <RequireScope scope={SAVE_SCOPE[path.kind]} level="component">
              {({ disabled }) => (
                <>
                  <SettingsSection.FooterActions>
                    {restricted && (
                      <button
                        type="button"
                        className="redirect-hosts-button"
                        data-kind="danger-ghost"
                        ref={turnOffTrigger}
                        disabled={disabled || update.isPending}
                        onClick={() => {
                          setSaveAction(undefined);
                          setConfirmOff(savedKey);
                        }}
                      >
                        Turn off
                      </button>
                    )}
                    <button
                      type="button"
                      className="redirect-hosts-button"
                      ref={editorTrigger}
                      data-kind={restricted ? "secondary" : "primary"}
                      disabled={
                        disabled || update.isPending || !registeredClients
                      }
                      onClick={() => {
                        setSaveAction(undefined);
                        setEditing(true);
                      }}
                    >
                      {restricted ? (
                        <PencilIcon aria-hidden="true" />
                      ) : (
                        <LockIcon aria-hidden="true" />
                      )}
                      {restricted ? "Edit hosts" : "Restrict hosts"}
                    </button>
                  </SettingsSection.FooterActions>
                  {editing && (
                    <RedirectHostsEditor
                      issuerSlug={issuer.slug}
                      saved={saved}
                      registeredClients={registeredClients}
                      disabled={disabled}
                      isPending={update.isPending}
                      error={saveAction === "edit" ? update.error : null}
                      onClose={() => setEditing(false)}
                      onRestoreFocus={() => editorTrigger.current?.focus()}
                      onSave={(hosts) => {
                        setSaveAction("edit");
                        update.save({ allowedRedirectHosts: hosts });
                      }}
                    />
                  )}
                  <Dialog.Root
                    open={confirmOff !== undefined}
                    onOpenChange={(open) => {
                      if (!open && !update.isPending) setConfirmOff(undefined);
                    }}
                  >
                    <Dialog.Portal>
                      <Dialog.Overlay className="redirect-hosts-dialog-overlay" />
                      <Dialog.Content
                        className="redirect-hosts-dialog"
                        onCloseAutoFocus={(event) => {
                          event.preventDefault();
                          (
                            turnOffTrigger.current ?? editorTrigger.current
                          )?.focus();
                        }}
                      >
                        <div className="redirect-hosts-dialog-body">
                          <Dialog.Title>
                            Turn off host restriction?
                          </Dialog.Title>
                          <Dialog.Description>
                            Clients will be able to send people back to any host
                            they register. Your list of{" "}
                            {hostCount(saved.length)} is removed.
                          </Dialog.Description>
                          {turnOffError && <p role="alert">{turnOffError}</p>}
                        </div>
                        <div className="redirect-hosts-footer redirect-hosts-dialog-footer">
                          <Dialog.Close asChild>
                            <button
                              type="button"
                              className="redirect-hosts-button"
                              disabled={update.isPending}
                            >
                              Keep it on
                            </button>
                          </Dialog.Close>
                          <button
                            type="button"
                            className="redirect-hosts-button"
                            data-kind="danger"
                            disabled={
                              disabled ||
                              !restricted ||
                              offIsStale ||
                              update.isPending
                            }
                            onClick={() => {
                              if (
                                disabled ||
                                !restricted ||
                                offIsStale ||
                                update.isPending
                              )
                                return;
                              setSaveAction("turn-off");
                              update.save({ allowedRedirectHosts: [] });
                            }}
                          >
                            {update.isPending ? "Turning off…" : "Turn off"}
                          </button>
                        </div>
                      </Dialog.Content>
                    </Dialog.Portal>
                  </Dialog.Root>
                </>
              )}
            </RequireScope>
          )}
        </SettingsSection.Footer>
      </SettingsSection.Panel>
    </SettingsSection>
  );
}
