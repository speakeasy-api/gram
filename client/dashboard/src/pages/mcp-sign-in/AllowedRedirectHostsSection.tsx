import { SettingsSection } from "@/components/detail/settings-section";
import { RequireScope } from "@/components/require-scope";
import { Button } from "@/components/ui/Button";
import * as Dialog from "@radix-ui/react-dialog";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import {
  queryKeyOrganizationUserSessionIssuer,
  useOrganizationUserSessionIssuer,
} from "@gram/client/react-query/organizationUserSessionIssuer.js";
import {
  onlineManager,
  skipToken,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  InfoIcon,
  LockIcon,
  LockOpenIcon,
  PencilIcon,
  TriangleAlertIcon,
} from "lucide-react";
import {
  type ReactNode,
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { RedirectHostsEditor, RegisteredVia } from "./RedirectHostsEditor";
import {
  SAVE_SCOPE,
  editPathFor,
  redirectPolicyVerificationKey,
  redirectPolicyVerified,
  type RedirectPolicyVerification,
  settingsFooterHint,
  useSaveProviderSettings,
} from "./providerSettings";
import {
  hostCount,
  indexRedirectClients,
  parseRedirectHost,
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

const subscribeToOnlineStatus = (listener: () => void) =>
  onlineManager.subscribe(listener);
const isOnline = () => onlineManager.isOnline();

export function ProviderRedirectHostsSection(props: {
  issuer: UserSessionIssuer;
  anchorId?: string;
  editableProjectId?: string;
  issuerRefreshing?: boolean;
  issuerReadFailed?: boolean;
}): JSX.Element {
  const queryClient = useQueryClient();
  const online = useSyncExternalStore(
    subscribeToOnlineStatus,
    isOnline,
    () => true,
  );
  const inventory = useOrganizationUserSessionIssuer(
    { id: props.issuer.id, includeRegisteredRedirectClients: true },
    undefined,
    { throwOnError: false, retry: false },
  );
  const enriched = inventory.data;
  const plain = props.issuer;
  // The issuer's wire timestamp can tie across different policy versions.
  // Refetch both views rather than deciding which policy to overwrite.
  const policyConflict =
    enriched?.updatedAt.valueOf() === plain.updatedAt.valueOf() &&
    sortedHosts(enriched.allowedRedirectHosts).join("\n") !==
      sortedHosts(plain.allowedRedirectHosts).join("\n");
  const issuer =
    enriched && enriched.updatedAt > plain.updatedAt ? enriched : plain;
  const policyReadFailed = props.issuerReadFailed && inventory.isError;
  const retryInventory =
    inventory.isError || policyConflict
      ? () => {
          if (policyConflict || policyReadFailed) {
            void queryClient.refetchQueries({
              queryKey: queryKeyOrganizationUserSessionIssuer({ id: plain.id }),
              exact: true,
            });
          }
          void inventory.refetch();
        }
      : undefined;
  return (
    <AllowedRedirectHostsSection
      issuer={issuer}
      anchorId={props.anchorId}
      editableProjectId={props.editableProjectId}
      registeredClients={
        inventory.isError || policyConflict
          ? undefined
          : enriched?.registeredRedirectClients
      }
      inventoryLoading={
        !online ||
        inventory.fetchStatus === "paused" ||
        inventory.isFetching ||
        props.issuerRefreshing
      }
      policyConflict={policyConflict}
      policyReadFailed={policyReadFailed}
      retryInventory={retryInventory}
    />
  );
}

export function AllowedRedirectHostsSection({
  issuer,
  anchorId,
  editableProjectId,
  registeredClients,
  inventoryLoading,
  policyConflict,
  policyReadFailed,
  retryInventory,
}: {
  issuer: UserSessionIssuer;
  anchorId?: string;
  editableProjectId?: string;
  registeredClients?: RedirectClient[];
  inventoryLoading?: boolean;
  policyConflict?: boolean;
  policyReadFailed?: boolean;
  retryInventory?: () => void;
}): JSX.Element {
  const policyBlocked = policyConflict || policyReadFailed;
  const path = editPathFor(issuer, editableProjectId);
  const [editing, setEditing] = useState(false);
  const [confirmOff, setConfirmOff] = useState<string>();
  const editorTrigger = useRef<HTMLButtonElement>(null);
  const turnOffTrigger = useRef<HTMLButtonElement>(null);
  const queryClient = useQueryClient();
  const verificationKey = redirectPolicyVerificationKey(issuer.id);
  const { data: verification } = useQuery<RedirectPolicyVerification | null>({
    queryKey: verificationKey,
    queryFn: skipToken,
    gcTime: Infinity,
  });
  const [saveAction, setSaveAction] = useState<"edit" | "turn-off">();
  const saved = sortedHosts(issuer.allowedRedirectHosts ?? []);
  const restrictionUnverified =
    verification != null &&
    (policyConflict ||
      !redirectPolicyVerified(queryClient, verification, issuer));
  useEffect(() => {
    if (verification && !restrictionUnverified) {
      queryClient.setQueryData(redirectPolicyVerificationKey(issuer.id), null);
    }
  }, [issuer.id, queryClient, restrictionUnverified, verification]);
  const retryPolicy = () => {
    void queryClient.refetchQueries({
      queryKey: queryKeyOrganizationUserSessionIssuer({ id: issuer.id }),
    });
  };
  const restricted = saved.length > 0;
  const savedKey = saved.join("\n");
  const offIsStale = confirmOff !== undefined && confirmOff !== savedKey;
  const byHost = indexRedirectClients(registeredClients ?? []);
  const hosts = sortedHosts([...saved, ...byHost.keys()]);
  const allowed = new Set(saved);
  const { fullyBlocked, partiallyBlocked, unsupportedClients, blockedByHost } =
    redirectImpact(registeredClients ?? [], allowed);
  const impactTitle = redirectImpactTitle(fullyBlocked, partiallyBlocked);
  // Inspect's callback follows this dashboard's address, not its stored
  // registration, so only adding that host unblocks it.
  const dashboardHost = parseRedirectHost(window.location.hostname);
  const blockedInspectHost =
    restricted && "host" in dashboardHost && !allowed.has(dashboardHost.host)
      ? dashboardHost.host
      : undefined;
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
    <SettingsSection id={anchorId}>
      <SettingsSection.Header>
        <SettingsSection.Title className="redirect-hosts-heading">
          Allowed redirect hosts
        </SettingsSection.Title>
        <SettingsSection.Description className="redirect-hosts-description">
          Choose which hosts clients can send people back to after they sign in.
          {!restrictionUnverified &&
            !policyReadFailed &&
            (restricted
              ? " Sign-in codes only reach hosts on this list."
              : " While the restriction is off, this sign-in does not limit callback hosts to a list. Speakeasy's other callback checks still apply.")}
        </SettingsSection.Description>
      </SettingsSection.Header>
      <SettingsSection.Panel className="redirect-hosts-card">
        <SettingsSection.Body className="redirect-hosts-body">
          {restrictionUnverified && (
            <HostsCallout
              tone="warning"
              title="Displayed policy could not be verified"
            >
              <p>
                Your change was saved. Reload the policy to verify the current
                restriction and its impact before making another change.
              </p>
              <Button
                size="sm"
                variant="secondary"
                disabled={inventoryLoading}
                onClick={retryPolicy}
              >
                Reload policy
              </Button>
            </HostsCallout>
          )}
          {!restrictionUnverified && (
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
                    : "Not restricted"}
                  <span
                    className="rh-tag redirect-hosts-tag"
                    data-tone={restricted ? "ok" : undefined}
                  >
                    {restricted && <span className="redirect-hosts-dot" />}
                    {restricted ? "On" : "Off"}
                  </span>
                </div>
                <p className="redirect-hosts-description">
                  {policyReadFailed
                    ? "Last confirmed restriction. Reload to check the current policy."
                    : restricted
                      ? "Clients can only send people back to the hosts below. Registration requests must use only these hosts."
                      : "Callback hosts are not limited to a list. Speakeasy's other callback checks still apply."}
                  {!policyReadFailed &&
                    !restricted &&
                    hosts.length > 0 &&
                    ` ${hosts.length === 1 ? "This host is" : `These ${hostCount(hosts.length)} are`} in use today.`}
                </p>
              </div>
            </div>
          )}
        </SettingsSection.Body>
        {!restrictionUnverified && hosts.length > 0 && (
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
                            className="rh-tag redirect-hosts-tag"
                            data-tone={
                              blocked ? "warn" : clients ? "ok" : undefined
                            }
                          >
                            {blocked ? "Blocked" : "Allowed"}
                          </span>
                        ) : (
                          <RegisteredVia clients={clients} />
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
        {!restrictionUnverified && (
          <div className="redirect-hosts-notices">
            {!registeredClients ? (
              <div className="redirect-hosts-inventory" role="status">
                {inventoryLoading
                  ? "Loading registered redirect hosts…"
                  : policyConflict
                    ? "The saved redirect policy changed. Reload the inventory before making changes."
                    : policyReadFailed
                      ? "Couldn’t load the saved redirect policy. Reload it before making changes."
                      : retryInventory
                        ? "Couldn’t load registered redirect hosts. Reload the inventory before making changes."
                        : "You don’t have access to the complete redirect inventory. Ask an administrator with access to the registration projects to make changes."}
                {!inventoryLoading && retryInventory && (
                  <Button
                    size="sm"
                    variant="secondary"
                    onClick={retryInventory}
                  >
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
                    Some redirects use hosts outside the list. Add those hosts,
                    or change the clients. This list only checks callback hosts:
                    a client that already has a callback on an allowed host can
                    use it, and any other client needs one. A new registration
                    must list only allowed callbacks.
                  </p>
                )}
              </HostsCallout>
            ) : null}
            {blockedInspectHost && (
              <HostsCallout
                tone="warning"
                title="Dashboard Inspect sign-in is blocked"
              >
                <p>
                  Dashboard Inspect uses this dashboard’s host. Add{" "}
                  <code className="rh-host">{blockedInspectHost}</code> to allow
                  Inspect sign-in.
                </p>
              </HostsCallout>
            )}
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
                {restricted && (
                  <p>
                    Adding a host can’t make these redirects match. To keep the
                    restriction on, each of these clients needs an HTTP or HTTPS
                    callback on an allowed host.
                  </p>
                )}
              </HostsCallout>
            )}
          </div>
        )}
        <SettingsSection.Footer className="redirect-hosts-footer">
          <SettingsSection.FooterHint className="redirect-hosts-hint">
            {path.kind === "elsewhere"
              ? settingsFooterHint(path)
              : restrictionUnverified
                ? null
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
                        disabled={
                          disabled ||
                          update.isPending ||
                          inventoryLoading ||
                          policyBlocked ||
                          restrictionUnverified
                        }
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
                        disabled ||
                        update.isPending ||
                        inventoryLoading ||
                        policyBlocked ||
                        restrictionUnverified ||
                        !registeredClients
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
                      inventoryLoading={inventoryLoading}
                      retryInventory={retryInventory}
                      disabled={disabled || restrictionUnverified}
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
                            Callback hosts will no longer be limited to a list.
                            Speakeasy's other callback checks still apply. Your
                            list of {hostCount(saved.length)} is removed.
                          </Dialog.Description>
                          {inventoryLoading && (
                            <p role="status">Refreshing the saved policy…</p>
                          )}
                          {policyBlocked && !inventoryLoading && (
                            <div>
                              <p role="alert">
                                {policyReadFailed
                                  ? "Couldn’t load the saved redirect policy. Reload it before making changes."
                                  : "The saved redirect policy changed. Reload it before making changes."}
                              </p>
                              <Button
                                size="sm"
                                variant="secondary"
                                onClick={retryInventory}
                              >
                                Reload policy
                              </Button>
                            </div>
                          )}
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
                              inventoryLoading ||
                              policyBlocked ||
                              restrictionUnverified ||
                              update.isPending
                            }
                            onClick={() => {
                              if (
                                disabled ||
                                !restricted ||
                                offIsStale ||
                                inventoryLoading ||
                                policyBlocked ||
                                restrictionUnverified ||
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
