import { Alert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { Combobox } from "@/components/ui/Combobox";
import { FieldError } from "@/components/ui/Field";
import { Label } from "@/components/ui/Label";
import { Text } from "@/components/ui/Text";
import { IssuerLogo, RadioRows } from "@/lib/authorization-servers";
import { useAllAuthClients } from "@/lib/useAllAuthClients";
import { useRoutes } from "@/routes";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/Collapsible";
import { Check, ChevronRight, Info, Loader2 } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router";
import { AuthorizationServerSelect } from "./AuthorizationServerSelect";
import { ClientIdHint } from "./ClientIdHint";
import { ScopeCountHint } from "./ScopeCountHint";
import {
  AudienceField,
  ClientTypeFields,
  ScopesField,
} from "./IssuerFormFields";
import { TUNNELED_DCR_PERMISSION_MESSAGE } from "./issuerFormUtils";
import { StartingClientFields } from "./StartingClientFields";
import {
  clientSettingsSummary,
  matchesEveryWord,
  startingSignInRows,
} from "./startingSignInRow";
import type {
  DetectedSignIn,
  PersonalSignInDraft,
  PersonalSignInSource,
} from "./usePersonalSignInDraft";

const NO_EXCLUDED_ISSUERS: ReadonlySet<string> = new Set();

function scrollBehavior(): ScrollBehavior {
  return window.matchMedia?.("(prefers-reduced-motion: reduce)").matches
    ? "auto"
    : "smooth";
}

/**
 * The sign-in a personal credential gets: from scratch, or started from a
 * stored one whose settings fill the form for review.
 */
export function PersonalSignInFields({
  draft,
  projectId,
}: {
  draft: PersonalSignInDraft;
  /** The server's project: its servers are named in "Used on". */
  projectId: string;
}): JSX.Element {
  const routes = useRoutes();
  const f = draft.fields;
  const { detected } = f;
  const detectedInUse =
    (detected.state === "existing" || detected.state === "new") &&
    detected.inUse;
  const { signIns } = f;
  const credentials = useAllAuthClients();
  const loadedCredentials = credentials.isSuccess
    ? credentials.data
    : undefined;
  const templates = f.templates;
  // The list is rebuilt each render; the rows only when what they show does.
  const templatesKey = templates
    .map(
      ({ registration, label }) =>
        `${registration.id}|${registration.clientId}|${registration.clientIdMetadataUri ?? ""}|${registration.displayName ?? ""}|${label}|${(registration.scope ?? []).join(" ")}`,
    )
    .join("\n");
  const rows = useMemo(
    () => startingSignInRows(templates, loadedCredentials, projectId),
    // templatesKey stands for templates, which is a new array every render.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [templatesKey, loadedCredentials, projectId],
  );
  const picked = f.templates.find(
    (choice) => choice.registration.id === f.templateId,
  );
  const pickedRow = picked ? rows.get(picked.registration.id) : undefined;

  let existingBody: JSX.Element;
  if (signIns.isLoading) {
    existingBody = (
      <Text muted small>
        Loading sign-ins…
      </Text>
    );
  } else if (signIns.isError) {
    existingBody = (
      <FieldError>
        Sign-ins could not be loaded. Refresh the page to try again.
      </FieldError>
    );
  } else if (f.templates.length === 0) {
    existingBody = (
      <Alert variant="info" inline>
        No sign-in for people&apos;s own accounts
        {signIns.upstreamIssuers ? ` with ${signIns.upstreamIssuers}` : ""} can
        be used as a starting point yet. Choose New from scratch instead.
      </Alert>
    );
  } else {
    existingBody = (
      <Combobox
        id="credential-starting-sign-in"
        items={f.templates.flatMap((choice) => {
          const row = rows.get(choice.registration.id);
          if (!row) return [];
          return {
            value: choice.registration.id,
            label: row.title,
            description: (
              <>
                {row.usedOn ? (
                  <span className="block truncate" title={row.usedOn.full}>
                    {row.usedOn.label}
                  </span>
                ) : null}
                <span className="flex min-w-0 items-center gap-2">
                  <ClientIdHint
                    shown={row.shortClientId}
                    full={row.clientId}
                    className="min-w-0"
                  />
                  <span aria-hidden="true">·</span>
                  <ScopeCountHint scopes={row.scopes} className="shrink-0" />
                </span>
              </>
            ),
            keywords: [...row.keywords, choice.description],
            icon: (
              <IssuerLogo
                logoAssetId={choice.issuer?.logoAssetId}
                name={choice.label}
                size="sm"
              />
            ),
          };
        })}
        selected={f.templateId}
        onSelectionChange={(item) => f.selectTemplate(item.value)}
        filter={matchesEveryWord}
        searchPlaceholder="Search sign-ins…"
        emptyMessage="No sign-ins match."
        className="w-full justify-between px-4 font-sans font-light tracking-normal"
        // A row whose hint is showing its list stays marked, to follow it back.
        contentClassName="w-[var(--radix-popover-trigger-width)] max-w-[calc(100vw-2rem)] [&_[data-slot=command-item]:has([data-slot=tooltip-trigger][data-state$=-open])]:bg-muted"
      >
        {picked && pickedRow ? (
          // The client ID gives way first, then the name; "Used on" is on hover.
          <span
            className="flex min-w-0 items-center gap-2"
            title={
              pickedRow.usedOn
                ? `${pickedRow.title} · ${pickedRow.usedOn.label}`
                : pickedRow.title
            }
          >
            <IssuerLogo
              logoAssetId={picked.issuer?.logoAssetId}
              name={picked.label}
              size="sm"
            />
            <span className="min-w-0 truncate">{pickedRow.title}</span>
            <ClientIdHint
              shown={pickedRow.shortClientId}
              full={pickedRow.clientId}
              className="text-muted-foreground min-w-[7ch] shrink-[999] text-xs"
            />
            <span
              aria-hidden="true"
              className="text-muted-foreground shrink-0 text-xs"
            >
              ·
            </span>
            <ScopeCountHint
              scopes={pickedRow.scopes}
              className="text-muted-foreground mr-2 shrink-0 text-xs"
            />
          </span>
        ) : (
          "Choose a sign-in to copy"
        )}
      </Combobox>
    );
  }

  const copiedScopes = f.starting?.scope ?? [];
  const pickedId = f.starting?.id;
  // Picking a sign-in brings its copied scopes into view, to be checked, down
  // to the "Client settings" header under them.
  const clientSettingsRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!pickedId) return;
    clientSettingsRef.current?.scrollIntoView?.({
      block: "nearest",
      behavior: scrollBehavior(),
    });
  }, [pickedId]);
  // Closed for each newly picked sign-in; a problem inside keeps it open.
  const [openFor, setOpenFor] = useState<string | null>(null);
  const clientSettingsOpen =
    (!!pickedId && openFor === pickedId) || f.problemInClientSettings;
  const summary =
    f.starting && pickedRow
      ? clientSettingsSummary({
          from: pickedRow.title,
          hosted: !!f.starting.clientIdMetadataUri,
          clientId: f.clientId,
          secretEntered: !!f.clientSecret.trim(),
          sameRegistration: f.sameRegistration,
          authMethod: f.authMethod,
          audience: f.audience,
        })
      : null;
  const copiedNoteShown =
    !!pickedRow &&
    copiedScopes.length > 0 &&
    copiedScopes.join("\n") === f.scope.join("\n");
  const scopesField = (
    <ScopesField
      // Every scope stays shown while this sign-in's scopes are edited.
      showEverySelected={!!f.starting && copiedScopes.length > 0}
      value={f.scope}
      onValueChange={f.setScope}
      options={[...f.scopeOptions, ...copiedScopes]}
      note={
        copiedNoteShown && pickedRow ? (
          <p role="alert" className="flex items-start gap-1.5 text-sm">
            <Info
              aria-hidden="true"
              className="text-default-information mt-[3px] size-3.5 shrink-0"
            />
            {/* Diatype ships 300 and 400: the lead and name at 400 stand out. */}
            <span className="text-muted-foreground min-w-0 font-light break-words">
              <span className="text-foreground font-normal">
                Check the scopes.
              </span>{" "}
              Copied from {pickedRow.title}. Remove any this server does not
              need and add any it does.
            </span>
          </p>
        ) : undefined
      }
    />
  );
  const audienceField = (
    <AudienceField value={f.audience} onValueChange={f.setAudience} />
  );
  return (
    <div className="space-y-6">
      <RadioRows
        label="Sign-in (required)"
        wrapDescriptions
        value={f.source}
        onValueChange={(value) => f.setSource(value as PersonalSignInSource)}
        rows={[
          {
            value: "scratch",
            title: "New from scratch",
            description:
              "Use a new OAuth app. You choose the Authorization Server, then enter a client ID and secret or let Speakeasy register one.",
          },
          {
            value: "existing",
            title: "New from existing",
            description:
              "Reuse an OAuth app another MCP already uses. Copies its Authorization Server, client ID and secret. You can change the scopes.",
          },
        ]}
      />

      {f.source === "existing" ? (
        <div className="space-y-6">
          <div className="space-y-2">
            <Label htmlFor="credential-starting-sign-in">
              Copy from (required)
            </Label>
            {existingBody}
            {!signIns.isLoading &&
            !signIns.isError &&
            signIns.upstreamIssuers &&
            (signIns.hiddenCount > 0 || signIns.showAll) ? (
              <Text muted small className="block">
                {signIns.showAll
                  ? "Showing every sign-in, including ones for other services. "
                  : f.templates.length > 0
                    ? `Showing sign-ins for ${signIns.upstreamIssuers}, as named by the resource behind this server. `
                    : ""}
                <button
                  type="button"
                  className="font-medium underline underline-offset-2"
                  onClick={f.toggleShowAll}
                >
                  {signIns.showAll
                    ? `Show only ${signIns.upstreamIssuers}`
                    : "Show all"}
                </button>
              </Text>
            ) : null}
            <Text muted small className="block">
              This creates an independent copy of its settings, not a shared
              sign-in. The sign-in you start from, the servers that use it, and
              the people signed in through it stay as they are. People sign in
              again for this credential.
            </Text>
          </div>
          {f.starting ? (
            <>
              {scopesField}
              <Collapsible
                open={clientSettingsOpen}
                onOpenChange={(open) => {
                  setOpenFor(open && pickedId ? pickedId : null);
                  // Opened near the footer, the fields would stay out of view.
                  if (open)
                    requestAnimationFrame(() =>
                      clientSettingsRef.current?.scrollIntoView?.({
                        block: "start",
                        behavior: scrollBehavior(),
                      }),
                    );
                }}
              >
                <div ref={clientSettingsRef} className="scroll-mb-6">
                  <CollapsibleTrigger className="focus-visible:ring-ring flex w-full items-start justify-between gap-3 pr-4 text-left focus-visible:ring-2 focus-visible:ring-offset-2 focus-visible:outline-none [&[data-state=open]>svg]:rotate-90">
                    <span className="min-w-0">
                      <span className="block text-sm leading-none font-medium">
                        Client settings
                      </span>
                      {summary && !clientSettingsOpen ? (
                        <span className="text-muted-foreground mt-1 block text-xs leading-4 text-pretty break-words">
                          {summary.lead}
                          {summary.clientId !== null ? (
                            <ClientIdHint
                              shown={summary.clientId}
                              full={f.clientId.trim()}
                              className="align-bottom"
                            />
                          ) : null}
                          {summary.details.map((detail, i) => (
                            <span key={detail}>
                              {summary.clientId !== null || i > 0 ? ", " : ""}
                              <span className="whitespace-nowrap">
                                {detail}
                              </span>
                            </span>
                          ))}
                          {summary.audience
                            ? `, audience ${summary.audience}`
                            : null}
                        </span>
                      ) : null}
                    </span>
                    <ChevronRight
                      aria-hidden="true"
                      className="text-muted-foreground mt-0.5 size-4 shrink-0 transition-transform motion-reduce:transition-none"
                    />
                  </CollapsibleTrigger>
                </div>
                <CollapsibleContent className="space-y-4 pt-6">
                  <StartingClientFields
                    starting={f.starting}
                    clientId={f.clientId}
                    clientSecret={f.clientSecret}
                    tokenEndpointAuthMethod={f.authMethod}
                    onClientIdChange={f.setClientId}
                    onClientSecretChange={f.setClientSecret}
                    onTokenEndpointAuthMethodChange={f.setAuthMethod}
                  />
                  {audienceField}
                </CollapsibleContent>
              </Collapsible>
            </>
          ) : null}
        </div>
      ) : (
        <div className="space-y-6">
          <AuthorizationServerSelect
            excludedIssuerIds={NO_EXCLUDED_ISSUERS}
            selectedIssuerId={f.issuerId}
            selectedIssuer={f.issuer}
            pickFailed={f.issuerFailed}
            onChange={f.selectIssuer}
            hint={
              detected.state === "none" ? undefined : (
                <DetectedNote detected={detected} onUse={f.useDetected} />
              )
            }
            pendingLabel={
              detected.state === "new" && detected.inUse
                ? `${detected.serviceName} — ${detected.issuer}`
                : undefined
            }
          />
          {detectedInUse || f.discoveryRetry ? null : (
            <Text muted small className="block">
              Not listed? Add it in{" "}
              <Link
                className="font-medium underline underline-offset-2"
                to={routes.remoteIdentityProviders.href()}
              >
                Authorization Servers
              </Link>
              , then come back.
            </Text>
          )}
          {f.discoveryRetry && (
            <Text small className="break-all">
              To discover {f.discoveryRetry.issuer}, enter the headers this
              Authorization Server requires.
            </Text>
          )}
          {f.staticHeaderFields}
          {f.discoveryRetry && (
            <>
              {f.discoveryRetry.failed && (
                <p role="alert">
                  Discovery failed. Check the headers and try again.
                </p>
              )}
              <Button
                type="button"
                variant="secondary"
                disabled={f.discoveryRetry.disabled}
                onClick={f.discoveryRetry.run}
              >
                <Button.Text>
                  {f.discoveryRetry.pending
                    ? "Discovering…"
                    : "Discover with headers"}
                </Button.Text>
              </Button>
            </>
          )}
          {f.issuer || (detected.state === "new" && detected.inUse) ? (
            <>
              <ClientTypeFields
                availableTypes={f.clientTypes}
                clientType={f.clientType}
                onClientTypeChange={f.setClientType}
                clientId={f.clientId}
                clientSecret={f.clientSecret}
                tokenEndpointAuthMethod={f.authMethod}
                onClientIdChange={f.setClientId}
                onClientSecretChange={f.setClientSecret}
                onTokenEndpointAuthMethodChange={f.setAuthMethod}
              />
              {f.tunneledDcrRestricted ? (
                <Text muted small className="block">
                  {TUNNELED_DCR_PERMISSION_MESSAGE}
                </Text>
              ) : null}
              <div className="space-y-6 border-t pt-6">
                {scopesField}
                {audienceField}
              </div>
            </>
          ) : null}
        </div>
      )}
    </div>
  );
}

/**
 * What the MCP server advertises about its sign-in, beside the authorization
 * server picker: confirmation when the picker holds it, and a way back to it
 * when someone picked another.
 */
function DetectedNote({
  detected,
  onUse,
}: {
  detected: DetectedSignIn;
  onUse: () => void;
}): JSX.Element | null {
  if (detected.state === "none") return null;
  if (detected.state === "checking") {
    return (
      <Text muted small className="flex items-center gap-1.5">
        <Loader2 aria-hidden="true" className="size-3.5 animate-spin" />
        Checking which Authorization Server this server uses…
      </Text>
    );
  }
  if (!detected.inUse) {
    return (
      <Text muted small className="block">
        This server advertises{" "}
        {detected.state === "new" ? detected.serviceName : detected.name}.{" "}
        <button
          type="button"
          className="font-medium underline underline-offset-2"
          onClick={onUse}
        >
          Use it instead
        </button>
      </Text>
    );
  }
  return (
    <Text muted small className="flex items-start gap-1.5">
      <Check aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
      {detected.state === "new"
        ? `Detected from this server. ${detected.serviceName} isn't set up yet, so it's added to Authorization Servers when you save.`
        : "Detected from this server."}
    </Text>
  );
}
