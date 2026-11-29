import { SettingsSection } from "@/components/detail/settings-section";
import { RequireScope } from "@/components/require-scope";
import { Button } from "@/components/ui/Button";
import { ConfirmDialog } from "@/components/ui/ConfirmDialog";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { LockIcon, LockOpenIcon, PencilIcon } from "lucide-react";
import { useRef, useState } from "react";
import {
  RedirectHostsEditor,
  RedirectImpact,
  RegisteredVia,
} from "./RedirectHostsEditor";
import {
  SAVE_SCOPE,
  editPathFor,
  settingsFooterHint,
  useSaveProviderSettings,
} from "./providerSettings";
import {
  hostCount,
  indexRedirectClients,
  sortedHosts,
  type RedirectClient,
} from "./redirectHosts";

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
  const [turningOff, setTurningOff] = useState(false);
  const saved = sortedHosts(issuer.allowedRedirectHosts ?? []);
  const restricted = saved.length > 0;
  const savedKey = saved.join("\n");
  const offIsStale = confirmOff !== undefined && confirmOff !== savedKey;
  const byHost = indexRedirectClients(registeredClients ?? []);
  const hosts = restricted ? saved : sortedHosts(byHost.keys());
  const update = useSaveProviderSettings(issuer, path, () => {
    setEditing(false);
    setConfirmOff(undefined);
  });
  const StatusIcon = restricted ? LockIcon : LockOpenIcon;

  return (
    <SettingsSection id="allowed-redirect-hosts">
      <SettingsSection.Header>
        <SettingsSection.Title>Allowed redirect hosts</SettingsSection.Title>
        <SettingsSection.Description>
          Choose which hosts clients can send people back to after they sign in.
          When restricted, sign-in codes only reach hosts on this list.
        </SettingsSection.Description>
      </SettingsSection.Header>
      <SettingsSection.Panel>
        <SettingsSection.Body>
          <div className="flex items-start gap-3">
            <span
              className={`flex size-9 shrink-0 items-center justify-center border ${restricted ? "border-emerald-600/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400" : "bg-muted text-muted-foreground"}`}
            >
              <StatusIcon aria-hidden="true" className="size-4" />
            </span>
            <div className="space-y-1">
              <div className="flex flex-wrap items-center gap-2 text-sm font-semibold">
                {restricted
                  ? `Restricted to ${hostCount(saved.length)}`
                  : "Any host"}
                <span
                  className={`border px-2 py-0.5 text-xs font-medium ${restricted ? "border-emerald-600/30 text-emerald-700 dark:text-emerald-400" : "bg-muted text-muted-foreground"}`}
                >
                  {restricted ? "On" : "Off"}
                </span>
              </div>
              <p className="text-muted-foreground text-sm">
                {restricted
                  ? "Clients can only redirect to the exact hosts below."
                  : "Clients can redirect to any host they register."}
              </p>
            </div>
          </div>
        </SettingsSection.Body>
        {hosts.length > 0 && (
          <div className="overflow-x-auto border-t">
            <table className="w-full text-left text-sm">
              <thead className="bg-muted/40 text-muted-foreground text-xs">
                <tr>
                  <th scope="col" className="px-4 py-2.5 font-medium">
                    Host
                  </th>
                  <th scope="col" className="px-4 py-2.5 font-medium">
                    Used by
                  </th>
                  <th
                    scope="col"
                    className="px-4 py-2.5 text-right font-medium"
                  >
                    Registered via
                  </th>
                </tr>
              </thead>
              <tbody>
                {hosts.map((host) => (
                  <tr key={host} className="border-t align-top">
                    <th scope="row" className="px-4 py-2.5 font-normal">
                      <code className="break-all">{host}</code>
                    </th>
                    <td className="px-4 py-2.5 break-words">
                      {registeredClients
                        ? (byHost
                            .get(host)
                            ?.map((client) => client.name)
                            .join(", ") ?? (
                            <span className="text-muted-foreground">
                              No client yet
                            </span>
                          ))
                        : "—"}
                    </td>
                    <td className="px-4 py-2.5 text-right">
                      <RegisteredVia clients={byHost.get(host)} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <div className="space-y-3 px-4 pb-4 empty:hidden">
          {!registeredClients && (
            <div
              className="text-muted-foreground flex flex-wrap items-center gap-2 text-sm"
              role="status"
            >
              {inventoryLoading
                ? "Loading registered redirect hosts…"
                : "Couldn’t load registered redirect hosts. Reload the inventory before making changes."}
              {!inventoryLoading && retryInventory && (
                <Button size="sm" variant="secondary" onClick={retryInventory}>
                  Retry
                </Button>
              )}
            </div>
          )}
          {registeredClients && !restricted && hosts.length === 0 && (
            <p className="text-muted-foreground text-sm">
              No registered redirect hosts yet. You can add a host before a
              client uses it.
            </p>
          )}
          {registeredClients &&
            (restricted ||
              registeredClients.some(
                (client) => client.hasUnsupportedRedirect,
              )) && (
              <RedirectImpact
                clients={registeredClients}
                allowed={new Set(restricted ? saved : hosts)}
                restrictionEnabled={restricted}
                showSuccess={false}
              />
            )}
        </div>
        <SettingsSection.Footer>
          <SettingsSection.FooterHint>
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
                      <Button
                        size="sm"
                        variant="destructive-secondary"
                        disabled={disabled || update.isPending}
                        onClick={() => {
                          setTurningOff(false);
                          setConfirmOff(savedKey);
                        }}
                      >
                        Turn off
                      </Button>
                    )}
                    <Button
                      size="sm"
                      ref={editorTrigger}
                      variant={restricted ? "secondary" : "primary"}
                      disabled={
                        disabled || update.isPending || !registeredClients
                      }
                      onClick={() => setEditing(true)}
                    >
                      <Button.LeftIcon>
                        {restricted ? <PencilIcon /> : <LockIcon />}
                      </Button.LeftIcon>
                      <Button.Text>
                        {restricted ? "Edit hosts" : "Restrict hosts"}
                      </Button.Text>
                    </Button>
                  </SettingsSection.FooterActions>
                  {editing && (
                    <RedirectHostsEditor
                      saved={saved}
                      registeredClients={registeredClients}
                      disabled={disabled}
                      isPending={update.isPending}
                      error={update.error}
                      onClose={() => setEditing(false)}
                      onRestoreFocus={() => editorTrigger.current?.focus()}
                      onSave={(hosts) =>
                        update.save({ allowedRedirectHosts: hosts })
                      }
                    />
                  )}
                  <ConfirmDialog
                    open={confirmOff !== undefined}
                    onOpenChange={(open) => {
                      if (!open) setConfirmOff(undefined);
                    }}
                    title="Turn off host restriction?"
                    description={`Clients will be able to redirect to any host they register. Your list of ${hostCount(saved.length)} will be removed.`}
                    cancelLabel="Keep it on"
                    confirmLabel="Turn off"
                    pendingLabel="Turning off…"
                    confirmDisabled={disabled || !restricted || offIsStale}
                    isPending={update.isPending}
                    error={
                      offIsStale && !update.isPending
                        ? "The saved restriction changed. Reopen this confirmation to continue."
                        : turningOff
                          ? update.error?.message
                          : undefined
                    }
                    onConfirm={() => {
                      if (
                        disabled ||
                        !restricted ||
                        offIsStale ||
                        update.isPending
                      )
                        return;
                      setTurningOff(true);
                      update.save({ allowedRedirectHosts: [] });
                    }}
                  />
                </>
              )}
            </RequireScope>
          )}
        </SettingsSection.Footer>
      </SettingsSection.Panel>
    </SettingsSection>
  );
}
