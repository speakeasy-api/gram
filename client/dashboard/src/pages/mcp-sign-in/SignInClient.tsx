import { CopyButton } from "@/components/ui/CopyButton";
import { Button } from "@/components/ui/Button";
import { IssuerLink } from "@/lib/authorization-servers/components/ProviderLink";
import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";
import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import {
  useOrganizationRemoteSessionClientDelegationStatus,
  invalidateAllOrganizationRemoteSessionClientDelegationStatus,
} from "@gram/client/react-query/organizationRemoteSessionClientDelegationStatus.js";
import { useOrganizationRemoteSessionIssuer } from "@gram/client/react-query/organizationRemoteSessionIssuer.js";
import { useUpdateOrganizationUserSessionIssuerMutation } from "@gram/client/react-query/updateOrganizationUserSessionIssuer.js";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { DelegationStatus } from "./DelegationStatus";
import { invalidateIssuers } from "./invalidateIssuers";
import { useAllRemoteSessionClients } from "./useAllRemoteSessionClients";

function scopes(client: RemoteSessionClient, provider: RemoteSessionIssuer) {
  return provider.scopeOverride?.length
    ? provider.scopeOverride
    : (client.scope ?? []);
}

// Mirror the visible parts of ValidateTrustedIdentityProviderClient. The
// organization update rechecks the live pair and private credentials under lock.
function eligible(client: RemoteSessionClient, provider: RemoteSessionIssuer) {
  const effective = scopes(client, provider);
  const supported = provider.scopesSupported;
  const method = client.tokenEndpointAuthMethod ?? "client_secret_basic";
  const methods = provider.tokenEndpointAuthMethodsSupported;
  return (
    client.credentialOwner === "subject" &&
    !client.identityProviderConnectionId &&
    (!client.clientSecretExpiresAt ||
      client.clientSecretExpiresAt.getTime() > Date.now()) &&
    client.scope?.includes("openid") === true &&
    client.scope.includes("email") &&
    ["openid", "email"].every(
      (scope) =>
        effective.includes(scope) &&
        (!supported?.length || supported.includes(scope)),
    ) &&
    (!effective.includes("offline_access") ||
      !supported?.length ||
      supported.includes("offline_access")) &&
    // A manual provider can have no stored discovery data. The Basic-only
    // default applies to a missing field in live discovery, not this cache.
    (!methods?.length || methods.includes(method)) &&
    (method === "client_secret_basic" ||
      method === "client_secret_post" ||
      (method === "private_key_jwt" && !!client.jsonWebKeySetId))
  );
}

export function SignInClient({
  issuer,
  providerId,
}: {
  issuer: UserSessionIssuer;
  providerId: string;
}): JSX.Element {
  const queryClient = useQueryClient();
  const providerQuery = useOrganizationRemoteSessionIssuer(
    { id: providerId },
    undefined,
    { throwOnError: false },
  );
  const list = useAllRemoteSessionClients(providerId);
  const [choice, setChoice] = useState("");
  const [unlinking, setUnlinking] = useState<"client" | "both" | null>(null);
  const update = useUpdateOrganizationUserSessionIssuerMutation({
    networkMode: "always",
    retry: false,
    onSuccess: async () => {
      await Promise.all([
        invalidateIssuers(queryClient),
        invalidateAllOrganizationRemoteSessionClientDelegationStatus(
          queryClient,
        ),
      ]);
    },
  });
  const linked = issuer.trustedRemoteSessionClientId;
  const provider = providerQuery.data;
  const clients = list.clients.filter(
    (client) =>
      client.projectId === "" &&
      client.organizationId === issuer.organizationId &&
      client.remoteSessionIssuerId === providerId,
  );
  const current = clients.find((client) => client.id === linked);
  const available =
    provider &&
    !providerQuery.isError &&
    provider.id === providerId &&
    (provider.organizationId === "" ||
      provider.organizationId === issuer.organizationId) &&
    provider.projectId === "";
  const options =
    available && list.isSuccess
      ? clients.filter(
          (client) => client.id !== linked && eligible(client, provider),
        )
      : [];
  const selected = options.find((client) => client.id === choice);
  // This read verifies stored credentials and signing key availability without
  // a provider exchange. Check only the proposed client, not every registration.
  const candidate = useOrganizationRemoteSessionClientDelegationStatus(
    { id: selected?.id ?? "" },
    undefined,
    { enabled: !!selected, staleTime: 0, retry: false, throwOnError: false },
  );
  const usable =
    candidate.isSuccess &&
    !candidate.isFetching &&
    (candidate.data.status === "unknown" ||
      candidate.data.status === "observed");
  const canKeepTrust = !!provider?.jwksUri?.trim();
  function save(id: string, clearTrust = false) {
    update.mutate({
      request: {
        updateOrganizationUserSessionIssuerForm: {
          id: issuer.id,
          trustedRemoteSessionClientId: id,
          ...(clearTrust ? { trustedRemoteSessionIssuerId: "" } : {}),
          expectedTrustedRemoteSessionIssuerId: providerId,
          expectedTrustedRemoteSessionClientId: linked ?? "",
        },
      },
    });
  }
  return (
    <section
      className="flex flex-col gap-3 border p-6 text-sm"
      aria-label="Federated sign-in client"
    >
      <strong>Speakeasy’s client at your identity provider</strong>
      <p>
        This registration signs people in. Resource administrators separately
        configure downstream clients, client ID mappings, assignments and
        allowed scopes. Saving a link does not verify external trust.
      </p>
      {providerQuery.isError ? (
        <p role="alert">
          Could not load client settings. Reload the page to try again.
        </p>
      ) : providerQuery.isPending ? (
        <p role="status">Loading clients…</p>
      ) : available ? (
        <>
          <p>
            Manage registrations, replace secrets or configure signing keys at{" "}
            <IssuerLink issuer={provider} className="underline" />.
          </p>
          {linked ? (
            current ? (
              <p className="break-all">Linked client ID: {current.clientId}</p>
            ) : (
              <p>Linked registration: {linked}</p>
            )
          ) : (
            <p>No client linked.</p>
          )}

          <fieldset
            disabled={update.isPending}
            className="flex flex-wrap items-end gap-2"
          >
            {list.error ? (
              <p role="alert">
                Could not load registrations. Reload to try again.
              </p>
            ) : list.isPending ? (
              <p role="status">Loading registrations…</p>
            ) : options.length ? (
              <>
                <label className="flex min-w-0 flex-col gap-1">
                  Sign-in client
                  <select
                    className="max-w-full border bg-background p-2"
                    value={selected?.id ?? ""}
                    onChange={(event) => {
                      setChoice(event.target.value);
                      setUnlinking(null);
                      update.reset();
                    }}
                  >
                    <option value="">Choose a registration</option>
                    {options.map((client) => (
                      <option key={client.id} value={client.id}>
                        {client.displayName ? `${client.displayName} · ` : ""}
                        {client.clientId}
                      </option>
                    ))}
                  </select>
                </label>
                <Button
                  disabled={!selected || !usable || update.isPending}
                  onClick={() => {
                    if (selected && usable) save(selected.id);
                  }}
                >
                  <Button.Text>Link client</Button.Text>
                </Button>
              </>
            ) : (
              <p>
                No other eligible clients. Use an organization registration with
                user credentials, client authentication and openid and email
                scopes.
              </p>
            )}
            {selected &&
              !usable &&
              (candidate.isFetching ? (
                <p role="status">Checking registration…</p>
              ) : (
                <p role="alert">
                  Cannot confirm this registration. Check credentials and active
                  signing keys, then reload.
                </p>
              ))}
            {linked && !canKeepTrust && (
              <p>
                Configure a JWKS URI on the identity provider before unlinking
                to keep trusting its assertions.
              </p>
            )}
            {linked && !unlinking && (
              <Button
                variant="secondary"
                onClick={() => {
                  setChoice("");
                  setUnlinking(canKeepTrust ? "client" : "both");
                  update.reset();
                }}
              >
                <Button.Text>
                  {canKeepTrust ? "Unlink client" : "Unlink and turn off EMA"}
                </Button.Text>
              </Button>
            )}
            {unlinking && (
              <>
                <p>
                  Unlinking disables federated browser sign-in for this MCP
                  sign-in. The client registration remains.{" "}
                  {unlinking === "both"
                    ? "Turning off EMA also stops trusting this provider’s assertions for this MCP sign-in."
                    : "The trusted provider remains."}
                </p>
                <Button
                  disabled={unlinking === "client" && !canKeepTrust}
                  onClick={() => save("", unlinking === "both")}
                >
                  <Button.Text>
                    {unlinking === "both"
                      ? "Confirm unlink and turn off EMA"
                      : "Confirm unlink"}
                  </Button.Text>
                </Button>
                <Button variant="secondary" onClick={() => setUnlinking(null)}>
                  <Button.Text>Cancel</Button.Text>
                </Button>
              </>
            )}
          </fieldset>

          {selected && !provider.tokenEndpointAuthMethodsSupported?.length && (
            <p>
              Provider authentication methods are unknown. Check that the
              provider supports the selected method. Browser sign-in assumes
              client_secret_basic if discovery omits the supported methods.
            </p>
          )}
          {selected && linked && (
            <p>
              Changing the client ID can invalidate retained credentials. To
              rotate a secret, edit the existing registration instead.
            </p>
          )}
          {[current, selected].map(
            (client) =>
              client && (
                <div key={client.id} className="break-words">
                  {client === current ? "Current" : "Proposed"} authentication:{" "}
                  {client.tokenEndpointAuthMethod ??
                    (client === selected && usable
                      ? "client_secret_basic"
                      : "Automatic (Basic with a secret, otherwise none)")}
                  {client.tokenEndpointAuthMethod === "private_key_jwt" &&
                    ` · assertion audience: ${client.tokenEndpointAuthAudienceFormat ?? "issuer"}`}{" "}
                  · Browser scope allowlist: {client.scope?.join(" ") || "None"}
                  {provider.scopeOverride?.length
                    ? ` · Provider override: ${provider.scopeOverride.join(" ")}`
                    : null}
                  {client.federatedCallbackUrl && (
                    <p className="break-all">
                      Register this redirect URI at the identity provider:{" "}
                      <code>{client.federatedCallbackUrl}</code>{" "}
                      <CopyButton
                        text={client.federatedCallbackUrl}
                        size="xs"
                        tooltip="Copy redirect URI"
                      />
                    </p>
                  )}
                </div>
              ),
          )}
          {update.isError && (
            <p role="alert">
              Could not update the link. Reload to check the current link,
              client eligibility and your permissions.
            </p>
          )}
        </>
      ) : (
        <p>Organization client settings unavailable.</p>
      )}
      {linked && <DelegationStatus clientId={linked} />}
    </section>
  );
}
