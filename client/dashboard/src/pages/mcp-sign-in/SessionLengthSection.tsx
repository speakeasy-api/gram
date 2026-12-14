import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import {
  FooterSaveButton,
  SettingsSection,
} from "@/components/detail/settings-section";
import { RequireScope } from "@/components/require-scope";
import { DurationLimitField } from "@/components/sessions/DurationLimitField";
import {
  durationLimitUpdate,
  parseDurationLimit,
  SESSION_LENGTH_BOUND,
  type DurationLimitDraft,
} from "@/components/sessions/durationLimit";
import { useDurationLimitDraft } from "@/components/sessions/useDurationLimitDraft";
import {
  SESSION_LENGTH_ADMIN_ONLY,
  useSessionLengthAccess,
} from "@/components/sessions/useSessionLengthAccess";
import { Button } from "@/components/ui/Button";
import { FieldError } from "@/components/ui/Field";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { useOrganizationUserSessionIssuerMcpServersInfinite } from "@gram/client/react-query/organizationUserSessionIssuerMcpServers.js";
import {
  editPathFor,
  settingsFooterHint,
  type ProviderSettingsChanges,
  useSaveProviderSettings,
} from "./providerSettings";

const DAY = 24 * 3600;

/** Quick picks for the inactivity timeout. */
const INACTIVITY_TIMEOUT_PRESETS = [
  { label: "1 day", seconds: DAY },
  { label: "1 week", seconds: 7 * DAY },
  { label: "2 weeks", seconds: 14 * DAY },
  { label: "30 days", seconds: 30 * DAY },
] as const;

const WHOLE_HOURS_ERROR = "Enter a whole number of hours.";

/**
 * The maximum is stored in whole hours, up to the API's own bound rather than
 * the 32-bit seconds an inactivity timeout is held to, and can't be removed.
 */
function parseMaximumHours(
  draft: DurationLimitDraft,
): { ok: true; hours: number } | { ok: false; error: string } {
  const parsed = parseDurationLimit(draft, {
    required: true,
    ...SESSION_LENGTH_BOUND,
  });
  if (!parsed.ok) return parsed;
  const seconds = parsed.seconds ?? 0;
  if (seconds % 3600 !== 0) return { ok: false, error: WHOLE_HOURS_ERROR };
  return { ok: true, hours: seconds / 3600 };
}

/**
 * How long a sign-in through this MCP sign-in lasts: an inactivity timeout and
 * a maximum, saved together and apart from the page's other sections.
 */
export function SessionLengthSection({
  issuer,
  editableProjectId,
}: {
  issuer: UserSessionIssuer;
  /** The project whose own providers this page may change, if any. */
  editableProjectId?: string;
}): JSX.Element {
  const isSupportSession = useIsSupportSession();
  const path = editPathFor(issuer, editableProjectId);
  // Session limits need org:admin on either path, even for a project's own
  // MCP sign-in that project:write otherwise edits.
  const lengthAccess = useSessionLengthAccess(
    path.kind === "project" ? issuer.projectId : undefined,
  );
  const readOnly =
    isSupportSession || path.kind === "elsewhere" || !lengthAccess.canChange;
  const savedTimeout = issuer.sessionInactivityTimeoutSeconds;
  const savedHours = issuer.sessionDurationHours;
  // When the saved values change underneath the form, each field follows
  // unless it holds an edit not yet saved.
  const inactivityDraft = useDurationLimitDraft(savedTimeout, {
    resetKey: issuer.id,
  });
  const maximumDraft = useDurationLimitDraft(savedHours * 3600, {
    resetKey: issuer.id,
    emptyUnit: "hour",
  });
  const inactivity = inactivityDraft.draft;
  const maximum = maximumDraft.draft;

  const parsedInactivity = parseDurationLimit(inactivity);
  const parsedMaximum = parseMaximumHours(maximum);
  const valid = parsedInactivity.ok && parsedMaximum.ok;

  // Only what changed is sent; the server keeps any field left out.
  const changes: ProviderSettingsChanges = {};
  if (parsedInactivity.ok) {
    const timeout = durationLimitUpdate(savedTimeout, parsedInactivity.seconds);
    if (timeout !== undefined)
      changes.sessionInactivityTimeoutSeconds = timeout;
  }
  if (parsedMaximum.ok && parsedMaximum.hours !== savedHours) {
    changes.sessionDurationHours = parsedMaximum.hours;
  }
  const dirty = !readOnly && Object.keys(changes).length > 0;
  const edited = !readOnly && (inactivityDraft.edited || maximumDraft.edited);
  const update = useSaveProviderSettings(issuer, path);

  return (
    <SettingsSection id="session-length">
      <SettingsSection.Header>
        <SettingsSection.Title>Session length</SettingsSection.Title>
        <SettingsSection.Description>
          An MCP session ends once its client goes longer than the inactivity
          timeout without refreshing it, or when it reaches the maximum session
          length, whichever comes first.
        </SettingsSection.Description>
      </SettingsSection.Header>
      <SettingsSection.Panel>
        <SettingsSection.Body>
          <div className="flex flex-col gap-6">
            <DurationLimitField
              label="Inactivity timeout"
              description="How long an MCP session can go without its client refreshing it. At least 1 hour."
              noLimitLabel="No timeout"
              presets={INACTIVITY_TIMEOUT_PRESETS}
              value={inactivity}
              onChange={inactivityDraft.setDraft}
              error={
                !readOnly && !parsedInactivity.ok
                  ? parsedInactivity.error
                  : undefined
              }
              disabled={readOnly}
            />
            <DurationLimitField
              label="Maximum session length"
              description="How long an MCP session can last after sign-in, even if its client keeps refreshing it."
              value={maximum}
              onChange={maximumDraft.setDraft}
              error={
                !readOnly && !parsedMaximum.ok ? parsedMaximum.error : undefined
              }
              disabled={readOnly}
            />
          </div>
          <p className="text-muted-foreground text-sm">
            A shorter inactivity timeout applies at the next refresh to MCP
            sessions that already have a timeout. Setting a timeout for the
            first time, lengthening or removing it, or changing the maximum
            session length affects only new sign-ins.
          </p>
          <McpServerUsage issuerId={issuer.id} />
          {path.kind !== "elsewhere" &&
            lengthAccess.resolved &&
            !lengthAccess.canChange && (
              <p className="text-muted-foreground text-sm">
                {SESSION_LENGTH_ADMIN_ONLY}
              </p>
            )}
          {update.error && <FieldError>{update.error.message}</FieldError>}
        </SettingsSection.Body>
        <SettingsSection.Footer>
          <SettingsSection.FooterHint>
            {settingsFooterHint(path)}
          </SettingsSection.FooterHint>
          {path.kind !== "elsewhere" && (
            <SettingsSection.FooterActions>
              {edited && (
                <Button
                  variant="tertiary"
                  size="md"
                  onClick={() => {
                    inactivityDraft.discard();
                    maximumDraft.discard();
                  }}
                  disabled={update.isPending}
                >
                  <Button.Text>Discard</Button.Text>
                </Button>
              )}
              <RequireScope scope="org:admin" level="component" disallowSupport>
                {({ disabled }) => (
                  <FooterSaveButton
                    pending={update.isPending}
                    disabled={disabled || !dirty || !valid || update.isPending}
                    onClick={() => {
                      inactivityDraft.markSubmitted();
                      maximumDraft.markSubmitted();
                      update.save(changes);
                    }}
                  />
                )}
              </RequireScope>
            </SettingsSection.FooterActions>
          )}
        </SettingsSection.Footer>
      </SettingsSection.Panel>
    </SettingsSection>
  );
}

/**
 * How many MCP servers a change reaches. Reads the same list as the MCP
 * servers section, so the two share one request; says nothing until it loads.
 */
function McpServerUsage({
  issuerId,
}: {
  issuerId: string;
}): JSX.Element | null {
  const query = useOrganizationUserSessionIssuerMcpServersInfinite(
    { userSessionIssuerId: issuerId },
    undefined,
    { throwOnError: false },
  );
  if (!query.data) return null;
  const count = query.data.pages.reduce(
    (total, page) => total + page.result.items.length,
    0,
  );
  return (
    <p className="text-muted-foreground text-sm">
      {mcpServerUsageText(count, query.hasNextPage)}
    </p>
  );
}

function mcpServerUsageText(count: number, more: boolean): string {
  if (more) return `At least ${count} MCP servers use this MCP sign-in.`;
  if (count === 0) return "No MCP servers use this MCP sign-in yet.";
  if (count === 1) return "1 MCP server uses this MCP sign-in.";
  return `${count} MCP servers use this MCP sign-in.`;
}
