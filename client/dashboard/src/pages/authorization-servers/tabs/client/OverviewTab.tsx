import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";
import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import { ClientCard } from "./ClientCard";
import { ClientLifecycleSections } from "./ClientLifecycleSections";
import { ClientSessionLimits } from "./ClientSessionLimits";
import { AuthorizationServerCard } from "./AuthorizationServerCard";

export function OverviewTab({
  client,
  issuer,
  isIssuerLoading,
  issuerId,
}: {
  client: RemoteSessionClient;
  issuer: RemoteSessionIssuer | undefined;
  isIssuerLoading: boolean;
  issuerId: string;
}): JSX.Element {
  return (
    <div className="flex max-w-3xl flex-col gap-6">
      {(issuer || isIssuerLoading) && (
        <AuthorizationServerCard issuerId={issuerId} issuer={issuer} />
      )}
      <ClientCard client={client} issuer={issuer} issuerId={issuerId} />
      {/* A service account's credential is used without a person's
          connection, so connection limits would have no effect. */}
      {client.credentialOwner !== "self" && (
        <ClientSessionLimits client={client} issuer={issuer} />
      )}
      <ClientLifecycleSections
        client={client}
        issuer={issuer}
        issuerId={issuerId}
      />
    </div>
  );
}
