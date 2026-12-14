import { Alert } from "@/components/ui/Alert";
import { Badge } from "@/components/ui/Badge";
import { RadioCard, RadioCardGroup } from "@/components/ui/RadioCard";
import { Text } from "@/components/ui/Text";
import { Info } from "lucide-react";
import { useState, type ReactNode } from "react";
import { AgentIdentityRow } from "@/lib/authorization-servers";
import { IdentityExplainerCallout } from "@/lib/authorization-servers";
import { identityModeCards } from "@/lib/authorization-servers";
import type { AgentCredentialFields } from "@/lib/authorization-servers";

export type CreationIdentityMode = "user" | "agent" | "none";

/**
 * The identity decision at creation time, shared by the catalog Add-server
 * dialog and Add-by-URL. AIM-230 asks both to present the same three cards
 * once the Remote MCP probe has answered, with User Identity preselected and
 * badged Default when the upstream advertises OAuth.
 */
export function CreationIdentityChoice({
  value,
  onChange,
  credential,
  upstreamName,
  advertisesOAuth,
  authenticationRequired,
  canCreateIdentity,
  rbacLoading,
  isSupportSession = false,
  serviceAccountPanel,
}: {
  value: CreationIdentityMode;
  onChange: (mode: CreationIdentityMode) => void;
  credential: AgentCredentialFields;
  upstreamName: string;
  /** The probe saw an OAuth challenge, so User Identity is the default. */
  advertisesOAuth: boolean;
  authenticationRequired: boolean;
  canCreateIdentity: boolean;
  rbacLoading: boolean;
  isSupportSession?: boolean;
  /**
   * The full Service Account choice — static credentials and OAuth clients —
   * from callers that can bind an OAuth client once the server exists.
   * Replaces the static-only credential form.
   */
  serviceAccountPanel?: ReactNode;
}): JSX.Element {
  const [explainerOpen, setExplainerOpen] = useState(false);

  return (
    <div className="space-y-2">
      <div className="flex items-center gap-2">
        <Text small className="font-medium">
          Identity
        </Text>
        <button
          type="button"
          onClick={() => setExplainerOpen((open) => !open)}
          aria-label="What do these identity modes mean?"
          aria-expanded={explainerOpen}
          className="text-muted-foreground hover:text-foreground"
        >
          <Info aria-hidden="true" className="size-3.5" />
        </button>
      </div>
      <Text muted small className="block">
        {advertisesOAuth && !isSupportSession
          ? `${upstreamName} advertises OAuth sign-in, so user identity is the default.`
          : `How callers are identified to ${upstreamName}.`}
      </Text>

      {explainerOpen ? (
        <IdentityExplainerCallout onDismiss={() => setExplainerOpen(false)} />
      ) : null}

      <RadioCardGroup
        size="sm"
        showIndicator={false}
        value={value}
        onValueChange={(next) => onChange(next as CreationIdentityMode)}
      >
        {identityModeCards(upstreamName).map((card) => (
          <RadioCard
            key={card.value}
            value={card.value}
            disabled={card.value === "user" && !canCreateIdentity}
            leading={card.icon}
            title={
              card.value === "user" && advertisesOAuth && !isSupportSession ? (
                <span className="flex items-center gap-2">
                  {card.title}
                  <Badge variant="information" size="sm">
                    <Badge.Text>Default</Badge.Text>
                  </Badge>
                </span>
              ) : (
                card.title
              )
            }
          >
            {card.description}
          </RadioCard>
        ))}
      </RadioCardGroup>

      {value === "agent" && serviceAccountPanel ? (
        <div className="pt-2">{serviceAccountPanel}</div>
      ) : value === "agent" ? (
        <AgentIdentityRow
          draft={credential}
          disabled={false}
          upstreamName={upstreamName}
        />
      ) : null}

      {value === "none" && authenticationRequired ? (
        <Alert variant="warning" dismissible={false}>
          This server requires authentication. Manual may leave it unable to
          serve requests.
        </Alert>
      ) : null}

      {isSupportSession ? (
        <Alert variant="warning" dismissible={false}>
          User identity cannot be configured during a support session.
        </Alert>
      ) : value === "user" && !rbacLoading && !canCreateIdentity ? (
        <Alert variant="warning" dismissible={false}>
          User identity creates an authorization server and requires
          project:write. Choose another identity mode or ask a project
          administrator.
        </Alert>
      ) : null}
    </div>
  );
}
