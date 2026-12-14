import { useIsSupportSession } from "@/hooks/useIsSupportSession";
import { useReportUnsavedChanges } from "@/components/detail/settings-layout";
import {
  FooterSaveButton,
  SettingsSection,
} from "@/components/detail/settings-section";
import { RequireScope } from "@/components/require-scope";
import { ClientLockoutWarning } from "@/components/sessions/ClientLockoutWarning";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import {
  UpdateUserSessionIssuerFormClientIdMetadataAdmissionMode as WritableMode,
  type UpdateUserSessionIssuerFormDynamicClientRegistrationAdmissionMode as SelfRegistrationMode,
} from "@gram/client/models/components/updateusersessionissuerform.js";
import { invalidateAllGetMcpServer } from "@gram/client/react-query/getMcpServer.js";
import { invalidateAllMcpServers } from "@gram/client/react-query/mcpServers.js";
import { invalidateAllRemoteSessionClients } from "@gram/client/react-query/remoteSessionClients.js";
import { useUpdateUserSessionIssuerMutation } from "@gram/client/react-query/updateUserSessionIssuer.js";
import { invalidateAllUserSessionIssuer } from "@gram/client/react-query/userSessionIssuer.js";
import { invalidateAllUserSessionIssuers } from "@gram/client/react-query/userSessionIssuers.js";
import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { toast } from "sonner";
import { CimdAdmissionModeField } from "./CimdAdmissionModeField";
import { CimdCustomClientsField } from "./CimdCustomClientsField";
import { SelfRegistrationField } from "./SelfRegistrationField";

/**
 * Client access and self-registration, with one footer Save for both, like
 * every other settings panel. Session length is not here: it belongs to the
 * MCP sign-in and changes only on its own settings page. Render it last in
 * its panel: the footer closes it.
 */
export function UserIdentitySessionControls({
  userSessionIssuer,
  signInChangePending = false,
}: {
  userSessionIssuer: UserSessionIssuer;
  /** A different MCP sign-in is picked above but not saved. These controls
   * still edit the saved one, so they lock until the change is saved or
   * undone, rather than let someone change the wrong MCP sign-in. */
  signInChangePending?: boolean;
}): JSX.Element {
  const queryClient = useQueryClient();
  const savedMode = userSessionIssuer.clientIdMetadataAdmissionMode;
  const savedSelfRegistration =
    userSessionIssuer.dynamicClientRegistrationAdmissionMode;

  // Resync on the saved mode, NOT the issuer object: other saves in this
  // panel invalidate the issuer query, and keying on the object would discard
  // an unsaved selection. The id keeps a draft from crossing issuers.
  const [draftMode, setDraftMode] = useState<WritableMode | null>(null);
  useEffect(() => {
    setDraftMode(null);
  }, [savedMode, userSessionIssuer.id]);
  const [draftSelfRegistration, setDraftSelfRegistration] =
    useState<SelfRegistrationMode | null>(null);
  useEffect(() => {
    setDraftSelfRegistration(null);
  }, [savedSelfRegistration, userSessionIssuer.id]);

  // An organization-owned issuer is managed at the org level; a project
  // surface may read it but must not rewrite it.
  const organizationOwned = userSessionIssuer.projectId === "";
  // Edits wait, kept, while another MCP sign-in is picked above: they are
  // for the saved one, and come back if it is picked again. They are
  // dropped only when the saved MCP sign-in changes (the effects above).
  const isSupportSession = useIsSupportSession();
  const locked = organizationOwned || isSupportSession || signInChangePending;

  const modeDirty =
    !organizationOwned && draftMode !== null && draftMode !== savedMode;
  const selfRegistrationDirty =
    !organizationOwned &&
    draftSelfRegistration !== null &&
    draftSelfRegistration !== savedSelfRegistration;
  const dirty = modeDirty || selfRegistrationDirty;
  useReportUnsavedChanges(dirty);

  const update = useUpdateUserSessionIssuerMutation({
    onSuccess: async () => {
      await Promise.all([
        invalidateAllUserSessionIssuers(queryClient, { refetchType: "all" }),
        invalidateAllUserSessionIssuer(queryClient, { refetchType: "all" }),
        // The sidebar readiness bar reads these (AGE-3279).
        invalidateAllGetMcpServer(queryClient, { refetchType: "all" }),
        invalidateAllMcpServers(queryClient, { refetchType: "all" }),
        invalidateAllRemoteSessionClients(queryClient, { refetchType: "all" }),
      ]);
      toast.success("Client access updated");
    },
    // No error toast: the failure is shown in the footer, and reporting it
    // twice reads as two failures.
  });

  const save = () => {
    if (!dirty || locked || update.isPending) {
      return;
    }
    update.mutate({
      request: {
        updateUserSessionIssuerForm: {
          id: userSessionIssuer.id,
          ...(modeDirty && draftMode
            ? { clientIdMetadataAdmissionMode: draftMode }
            : {}),
          ...(selfRegistrationDirty && draftSelfRegistration
            ? { dynamicClientRegistrationAdmissionMode: draftSelfRegistration }
            : {}),
        },
      },
    });
  };

  // The custom-URL list follows the unsaved selection. An operator moving to
  // Verified clients can stage its URLs before the policy takes effect.
  const shownMode = draftMode ?? savedMode;
  const admitsCustomUrls =
    shownMode === WritableMode.Presets || shownMode === "reporting";

  return (
    <>
      <CimdAdmissionModeField
        readOnly={locked}
        userSessionIssuer={userSessionIssuer}
        draftMode={draftMode}
        onDraftModeChange={setDraftMode}
      >
        {admitsCustomUrls && !organizationOwned ? (
          // Disabled rather than removed while another MCP sign-in is
          // picked, so an entry in progress is still there afterwards.
          <fieldset disabled={signInChangePending} className="contents">
            <CimdCustomClientsField userSessionIssuer={userSessionIssuer} />
          </fieldset>
        ) : null}
      </CimdAdmissionModeField>
      <SelfRegistrationField
        readOnly={locked}
        savedMode={savedSelfRegistration}
        draftMode={draftSelfRegistration}
        onDraftModeChange={setDraftSelfRegistration}
      />
      {/* Follows the unsaved selection too, so the warning appears before
          Save rather than after it. */}
      <div className="px-6 pb-5 empty:hidden">
        <ClientLockoutWarning
          issuerId={userSessionIssuer.id}
          clientDocumentMode={shownMode}
          selfRegistrationMode={draftSelfRegistration ?? savedSelfRegistration}
        />
      </div>
      <SettingsSection.Footer>
        <SettingsSection.FooterHint>
          {update.isError ? (
            <span role="alert" className="text-destructive block">
              {update.error.message}
            </span>
          ) : null}
          {signInChangePending ? (
            <span className="block">
              {organizationOwned
                ? `These settings belong to ${userSessionIssuer.slug}, the saved MCP sign-in, and are managed in your organization's settings.`
                : `These settings belong to ${userSessionIssuer.slug}, the saved MCP sign-in. Save the new MCP sign-in, or pick ${userSessionIssuer.slug} again, to change them.`}
            </span>
          ) : organizationOwned && !update.isError ? (
            "Managed in your organization's settings."
          ) : null}
        </SettingsSection.FooterHint>
        {organizationOwned ? null : (
          <SettingsSection.FooterActions>
            {/* Render-function form: RequireScope's loading branch applies
                only pointer-events-none, so a keyboard user could still save
                while grants are in flight. */}
            <RequireScope
              scope="project:write"
              resourceId={userSessionIssuer.projectId}
              level="component"
              disallowSupport
            >
              {({ disabled }) => (
                <FooterSaveButton
                  pending={update.isPending}
                  disabled={disabled || !dirty || locked || update.isPending}
                  onClick={save}
                />
              )}
            </RequireScope>
          </SettingsSection.FooterActions>
        )}
      </SettingsSection.Footer>
    </>
  );
}
