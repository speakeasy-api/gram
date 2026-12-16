import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import {
  FooterSaveButton,
  SettingsSection,
} from "@/components/detail/settings-section";
import { SessionLifetimeSentence } from "@/components/sessions/SessionLifetimeSentence";
import {
  inactivityDraft,
  maximumDraft,
  parseInactivity,
  parseMaximum,
  type LifetimeDraft,
} from "@/components/sessions/sessionLifetime";
import { useSessionLengthAccess } from "@/components/sessions/useSessionLengthAccess";
import { FieldError } from "@/components/ui/Field";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { useRef, useState } from "react";
import {
  editPathFor,
  type ProviderSettingsChanges,
  useSaveProviderSettings,
} from "./providerSettings";

/**
 * When people have to sign in again through this MCP sign-in, as one
 * sentence: "After [2 weeks] inactive and a maximum of [45 days]."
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
  const access = useSessionLengthAccess(
    path.kind === "project" ? issuer.projectId : undefined,
  );
  const readOnly =
    isSupportSession || path.kind === "elsewhere" || !access.canChange;

  const savedTimeout = issuer.sessionInactivityTimeoutSeconds;
  const savedHours = issuer.sessionDurationHours;
  const inactivityField = useFieldDraft(
    issuer.id,
    savedTimeout,
    inactivityDraft,
  );
  const maximumField = useFieldDraft(issuer.id, savedHours, maximumDraft);
  // A successful save resets only the drafts it sent, so an edit made while
  // it was pending is kept.
  const submitted = useRef<ProviderSettingsChanges>({});
  const update = useSaveProviderSettings(issuer, path, () => {
    if (submitted.current.sessionInactivityTimeoutSeconds !== undefined) {
      inactivityField.reset();
    }
    if (submitted.current.sessionDurationHours !== undefined) {
      maximumField.reset();
    }
  });

  // A sign-in saved without an inactivity timeout keeps it unset until
  // someone types one.
  const inactivityUntouched =
    savedTimeout === undefined && inactivityField.draft.amount === "";
  const inactivity = inactivityUntouched
    ? undefined
    : parseInactivity(inactivityField.draft);
  const maximum = parseMaximum(maximumField.draft);
  // Only an edited limit that differs is sent; the server keeps a field left
  // out.
  const changes: ProviderSettingsChanges = {};
  if (
    inactivityField.edited &&
    inactivity?.ok &&
    inactivity.value !== savedTimeout
  ) {
    changes.sessionInactivityTimeoutSeconds = inactivity.value;
  }
  if (maximumField.edited && maximum.ok && maximum.value !== savedHours) {
    changes.sessionDurationHours = maximum.value;
  }
  const dirty = !readOnly && Object.keys(changes).length > 0;
  const invalid =
    !readOnly &&
    ((inactivityField.edited && inactivity !== undefined && !inactivity.ok) ||
      (maximumField.edited && !maximum.ok));
  const inactivityError =
    !readOnly && inactivity !== undefined && !inactivity.ok
      ? inactivity.error
      : undefined;

  return (
    <SettingsSection id="session-length">
      <SettingsSection.Header>
        <SettingsSection.Title>Session lifetime</SettingsSection.Title>
        <SettingsSection.Description>
          When people have to sign in again.
        </SettingsSection.Description>
      </SettingsSection.Header>
      <SettingsSection.Panel>
        <SettingsSection.Body>
          <SessionLifetimeSentence
            inactivity={inactivityField.draft}
            maximum={maximumField.draft}
            onInactivityChange={inactivityField.setDraft}
            onMaximumChange={maximumField.setDraft}
            inactivityError={inactivityError}
            maximumError={!readOnly && !maximum.ok ? maximum.error : undefined}
            readOnly={readOnly}
          />
          {update.error && <FieldError>{update.error.message}</FieldError>}
        </SettingsSection.Body>
        {!readOnly && (
          <SettingsSection.Footer>
            <SettingsSection.FooterActions>
              <FooterSaveButton
                pending={update.isPending}
                disabled={!dirty || invalid || update.isPending}
                onClick={() => {
                  submitted.current = changes;
                  update.save(changes);
                }}
              />
            </SettingsSection.FooterActions>
          </SettingsSection.Footer>
        )}
      </SettingsSection.Panel>
    </SettingsSection>
  );
}

/** One limit's draft and the saved value it was taken from. */
type FieldDraft<T> = {
  saved: T;
  draft: LifetimeDraft;
  /** Whether the person changed it since it last took the saved value. */
  edited: boolean;
};

/**
 * One limit's draft, kept in step with its saved value: when that changes
 * (another admin's change, a refetch) a draft nobody edited follows it, and an
 * edit in progress is kept. Each limit tracks its own edit, so saving one
 * never sends a stale copy of the other. `reset` takes the saved value again.
 */
function useFieldDraft<T>(
  issuerId: string,
  saved: T,
  toDraft: (saved: T) => LifetimeDraft,
): {
  draft: LifetimeDraft;
  setDraft: (next: LifetimeDraft) => void;
  edited: boolean;
  reset: () => void;
} {
  const fresh = (): FieldDraft<T> & { issuerId: string } => ({
    issuerId,
    saved,
    draft: toDraft(saved),
    edited: false,
  });
  const [state, setState] = useState(fresh);
  let current = state;
  if (state.issuerId !== issuerId || state.saved !== saved) {
    current =
      state.issuerId === issuerId && state.edited
        ? { ...state, saved }
        : fresh();
    setState(current);
  }
  return {
    draft: current.draft,
    setDraft: (draft) => setState((s) => ({ ...s, draft, edited: true })),
    edited: current.edited,
    reset: () =>
      setState((s) => ({ ...s, draft: toDraft(s.saved), edited: false })),
  };
}
