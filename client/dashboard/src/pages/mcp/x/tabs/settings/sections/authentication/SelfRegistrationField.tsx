import { Label } from "@/components/ui/Label";
import { RadioGroup, RadioGroupItem } from "@/components/ui/RadioGroup";
import { Text } from "@/components/ui/Text";
import type { UpdateUserSessionIssuerFormDynamicClientRegistrationAdmissionMode as SelfRegistrationMode } from "@gram/client/models/components/updateusersessionissuerform.js";
import { useId } from "react";
import { AuthRow, ExplainerDialog } from "./AuthRow";
import { SELF_REGISTRATION_OPTIONS } from "./sessionSettings";

/**
 * The self-registration (Dynamic Client Registration) row. The selection and
 * its Save live with the panel's other session settings, in
 * `UserIdentitySessionControls`.
 */
export function SelfRegistrationField({
  savedMode,
  draftMode,
  onDraftModeChange,
  readOnly = false,
}: {
  /** The effective saved mode. */
  savedMode: string;
  /** The unsaved selection, or null while it matches the saved mode. */
  draftMode: SelfRegistrationMode | null;
  onDraftModeChange: (mode: SelfRegistrationMode) => void;
  readOnly?: boolean;
}): JSX.Element {
  const fieldId = useId();
  const selectedMode = draftMode ?? savedMode;
  const explanation = SELF_REGISTRATION_OPTIONS.find(
    (option) => option.value === selectedMode,
  )?.explanation;

  return (
    <AuthRow
      label="Self-registration"
      hint={
        <>
          Whether MCP clients may register themselves.
          <ExplainerDialog title="Dynamic Client Registration (DCR)">
            <Text muted small className="block">
              Clients that publish no client ID metadata document register
              themselves the first time they connect, and Speakeasy gives each
              one its own client ID. Anyone can register this way, under any
              name.
            </Text>
            <Text muted small className="block">
              Turning it off stops new registrations only. Clients that already
              registered keep working, and you can revoke any of them from this
              server&apos;s Clients and Sessions tab. Speakeasy&apos;s
              assistants register this way too, unless they can use a client ID
              metadata document.
            </Text>
            <Text muted small className="block">
              With client access and self-registration both Off, no new client
              can connect by itself.
            </Text>
          </ExplainerDialog>
        </>
      }
    >
      <RadioGroup
        aria-label="Self-registration"
        aria-describedby={explanation ? `${fieldId}-explanation` : undefined}
        value={selectedMode}
        onValueChange={(next) =>
          onDraftModeChange(next as SelfRegistrationMode)
        }
        className="flex flex-wrap items-center gap-x-6 gap-y-2"
        disabled={readOnly}
      >
        {SELF_REGISTRATION_OPTIONS.map((option) => (
          <div key={option.value} className="flex items-center gap-2">
            <RadioGroupItem
              value={option.value}
              id={`${fieldId}-${option.value}`}
            />
            <Label
              htmlFor={`${fieldId}-${option.value}`}
              className="cursor-pointer text-sm"
            >
              {option.label}
            </Label>
          </div>
        ))}
      </RadioGroup>

      {explanation && (
        <Text muted small id={`${fieldId}-explanation`} className="block">
          {explanation}
        </Text>
      )}
    </AuthRow>
  );
}
