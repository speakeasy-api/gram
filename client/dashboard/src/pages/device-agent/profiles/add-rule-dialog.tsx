import { Button } from "@/components/ui/Button";
import { Dialog } from "@/components/ui/Dialog";
import { Field, FieldGroup, FieldLabel } from "@/components/ui/Field";
import { MultiSelect } from "@/components/ui/MultiSelect";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/Select";
import {
  isEveryoneAssignmentPrincipal,
  normalizeToPrincipalUrn,
} from "@/pages/plugins/principals";
import { useAudienceOptions } from "@/pages/plugins/use-audience-options";
import type { DeviceProfile } from "@gram/client/models/components/deviceprofile.js";
import { useState } from "react";

export function AddRuleDialog({
  open,
  onOpenChange,
  profiles,
  pending,
  onAdd,
  allowEveryone,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  profiles: DeviceProfile[];
  pending: boolean;
  // True when the list has no Everyone rule, so one can be added back.
  allowEveryone: boolean;
  onAdd: (rule: { principalUrn: string; profileId: string }) => void;
}): JSX.Element {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <Dialog.Content className="sm:max-w-lg">
        <Dialog.Header>
          <Dialog.Title>Add rule</Dialog.Title>
        </Dialog.Header>
        {/* Remount per open so the form starts empty each time. */}
        {open && (
          <AddRuleForm
            profiles={profiles}
            pending={pending}
            onAdd={onAdd}
            allowEveryone={allowEveryone}
            onCancel={() => onOpenChange(false)}
          />
        )}
      </Dialog.Content>
    </Dialog>
  );
}

function AddRuleForm({
  profiles,
  pending,
  onAdd,
  allowEveryone,
  onCancel,
}: {
  profiles: DeviceProfile[];
  pending: boolean;
  onAdd: (rule: { principalUrn: string; profileId: string }) => void;
  allowEveryone: boolean;
  onCancel: () => void;
}): JSX.Element {
  const [audience, setAudience] = useState<string[]>([]);
  const [profileId, setProfileId] = useState("");
  // While an Everyone rule sits at the bottom, the picker offers every other
  // audience; once it is removed, Everyone can be added back. A typed email
  // becomes a person.
  const { groupedOptions } = useAudienceOptions(audience, {
    excludeEveryone: !allowEveryone,
    typedEmails: true,
  });
  const acceptable = (urn: string | null): urn is string =>
    urn !== null && (allowEveryone || !isEveryoneAssignmentPrincipal(urn));

  const chooseAudience = (values: string[]) => {
    const value = values[0];
    if (value === undefined) {
      setAudience([]);
      return;
    }
    // Typed text that is not an audience is never offered for creation
    // (canCreate below), so it stays in the box with the hint showing.
    const urn = normalizeToPrincipalUrn(value);
    if (!acceptable(urn)) return;
    setAudience([urn]);
  };

  const principalUrn = audience[0] ?? null;
  const canAdd = principalUrn !== null && profileId !== "" && !pending;

  return (
    <form
      onSubmit={(event) => {
        event.preventDefault();
        if (principalUrn && profileId) onAdd({ principalUrn, profileId });
      }}
    >
      <FieldGroup>
        <Field>
          <FieldLabel>Audience</FieldLabel>
          <MultiSelect
            options={groupedOptions}
            value={audience}
            onValueChange={chooseAudience}
            placeholder="Choose an audience"
            badgeClassName="h-6 gap-1.5 px-1.5 font-sans text-xs normal-case tracking-normal"
            single
            searchable
            creatable
            canCreate={(text) => acceptable(normalizeToPrincipalUrn(text))}
            emptyIndicator="Type a full email address, or choose an audience from the list."
            modalPopover
            popoverClassName="w-[var(--radix-popover-trigger-width)] min-w-0 max-w-none"
          />
        </Field>

        <Field>
          <FieldLabel htmlFor="device-profile-rule-profile">Profile</FieldLabel>
          <Select value={profileId} onValueChange={setProfileId}>
            <SelectTrigger id="device-profile-rule-profile" className="w-full">
              <SelectValue placeholder="Choose a profile" />
            </SelectTrigger>
            <SelectContent>
              {profiles.map((profile) => (
                <SelectItem key={profile.id} value={profile.id}>
                  {profile.name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
      </FieldGroup>

      <Dialog.Footer className="mt-6">
        <Button type="button" variant="secondary" onClick={onCancel}>
          <Button.Text>Cancel</Button.Text>
        </Button>
        <Button type="submit" disabled={!canAdd}>
          <Button.Text>{pending ? "Adding…" : "Add rule"}</Button.Text>
        </Button>
      </Dialog.Footer>
    </form>
  );
}
