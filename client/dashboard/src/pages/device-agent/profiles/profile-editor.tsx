import { DangerSettingsSection } from "@/components/detail/settings-section";
import { InlineEmptyState } from "@/components/inline-empty-state";
import { PageEyebrow } from "@/components/page-eyebrow";
import { Page } from "@/components/page-layout";
import { RequireScope } from "@/components/require-scope";
import { Alert, ErrorAlert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { Checkbox } from "@/components/ui/Checkbox";
import { ConfirmDialog } from "@/components/ui/ConfirmDialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuTrigger,
} from "@/components/ui/Dropdown";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/Field";
import { Heading } from "@/components/ui/Heading";
import { Input } from "@/components/ui/Input";
import { SegmentedControl } from "@/components/ui/SegmentedControl";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/Select";
import { Skeleton } from "@/components/ui/Skeleton";
import { TextArea } from "@/components/ui/Textarea";
import { describeApiError } from "@/lib/api-error";
import { handleError } from "@/lib/errors";
import { useOrgRoutes } from "@/routes";
import type { DeviceProfile } from "@gram/client/models/components/deviceprofile.js";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { useCreateDeviceProfileMutation } from "@gram/client/react-query/createDeviceProfile.js";
import { useDeleteDeviceProfileMutation } from "@gram/client/react-query/deleteDeviceProfile.js";
import {
  invalidateAllDeviceProfile,
  useDeviceProfile,
} from "@gram/client/react-query/deviceProfile.js";
import { invalidateAllDeviceProfilePersonCheck } from "@gram/client/react-query/deviceProfilePersonCheck.js";
import {
  invalidateAllDeviceProfileRules,
  useDeviceProfileRules,
} from "@gram/client/react-query/deviceProfileRules.js";
import { invalidateAllDeviceProfiles } from "@gram/client/react-query/deviceProfiles.js";
import { useUpdateDeviceProfileMutation } from "@gram/client/react-query/updateDeviceProfile.js";
import { useQueryClient } from "@tanstack/react-query";
import { ArrowLeft, Plus } from "lucide-react";
import React, { useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { toast } from "sonner";
import {
  CONFIGURATION_LABELS,
  CONFIGURATION_TYPES,
  type ConfigurationType,
  describeAudience,
  draftConfigurations,
  draftFromProfile,
  EMPTY_HARD_CODED,
  EMPTY_INFERENCE,
  HARNESS_LABELS,
  type InferenceDraft,
  NEW_PROFILE_DRAFT,
  parseHardCoded,
  isVersionConflict,
  type ProfileDraft,
  type Provider,
  PROVIDER_LABELS,
} from "./profile-model";
import { useAudienceLookups } from "./use-audience-lookups";
import { useCanEditDeviceProfiles } from "./use-can-edit-device-profiles";

// Profiles › one profile, or a new one at device-profiles/new.
export default function DeviceProfileEditorPage(): React.JSX.Element {
  const { profileId } = useParams<{ profileId: string }>();
  return (
    <Page>
      <Page.Header>
        <Page.Header.Breadcrumbs />
      </Page.Header>
      <Page.Body>
        {/* Reading a profile needs org:read; creating one needs org:admin.
            An existing profile is read-only without org:admin. */}
        {profileId ? (
          <RequireScope scope="org:read" level="page">
            <ExistingProfile profileId={profileId} />
          </RequireScope>
        ) : (
          <RequireScope scope="org:admin" level="page">
            <ProfileEditor profile={null} />
          </RequireScope>
        )}
      </Page.Body>
    </Page>
  );
}

function ExistingProfile({ profileId }: { profileId: string }) {
  const query = useDeviceProfile({ id: profileId }, undefined, {
    throwOnError: false,
    retry: false,
  });
  const orgRoutes = useOrgRoutes();
  if (query.isPending) {
    return (
      <Skeleton>
        <div className="h-96" />
      </Skeleton>
    );
  }
  // A failed background refetch keeps showing the cached profile.
  if (!query.data) {
    return (
      <InlineEmptyState
        icon="triangle-alert"
        heading="Couldn't load this profile"
        action={
          <Button variant="secondary" asChild>
            <Link to={orgRoutes.deviceProfiles.href()}>Back to profiles</Link>
          </Button>
        }
      />
    );
  }
  // Keyed on the id, so opening another profile starts a fresh draft. Not
  // keyed on the version: a refetch must never replace an unsaved draft, so
  // ProfileEditor reconciles newer stored data itself.
  return <ProfileEditor key={query.data.id} profile={query.data} />;
}

function ProfileEditor({
  profile,
}: {
  profile: DeviceProfile | null;
}): React.JSX.Element {
  const orgRoutes = useOrgRoutes();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const canEdit = useCanEditDeviceProfiles();
  // The stored profile the draft started from. A save sends its version, so
  // a change saved elsewhere since then is refused, never overwritten.
  const [base, setBase] = useState<DeviceProfile | null>(profile);
  const [draft, setDraft] = useState<ProfileDraft>(() =>
    profile ? draftFromProfile(profile) : NEW_PROFILE_DRAFT,
  );
  const [saveError, setSaveError] = useState<string | null>(null);
  // Set when a save was refused because the stored profile changed, until
  // the admin reloads or keeps their draft.
  const [conflict, setConflict] = useState(false);
  const profilesHref = orgRoutes.deviceProfiles.href();

  // Newer stored data: an untouched draft follows it. An edited draft keeps
  // its base, and the admin chooses below; Save alone cannot overwrite.
  const changedElsewhere =
    profile !== null && base !== null && profile.version !== base.version;
  const pristine = base !== null && sameDraft(draft, draftFromProfile(base));
  if (changedElsewhere && pristine && !conflict) {
    setBase(profile);
    setDraft(draftFromProfile(profile));
  }
  const reloadStored = () => {
    if (!profile) return;
    setBase(profile);
    setDraft(draftFromProfile(profile));
    setConflict(false);
    setSaveError(null);
  };
  const keepDraft = () => {
    if (!profile) return;
    setBase(profile);
    setConflict(false);
    setSaveError(null);
  };

  const invalidate = () => {
    void invalidateAllDeviceProfiles(queryClient);
    void invalidateAllDeviceProfile(queryClient);
    void invalidateAllDeviceProfileRules(queryClient);
    void invalidateAllDeviceProfilePersonCheck(queryClient);
  };
  const onSaveError = (error: unknown) => {
    // Changed since it was read: load the stored profile, keep the draft and
    // let the admin choose. A 409 for a name already in use is not a version
    // conflict, so its message is shown as given.
    if (isVersionConflict(error) && profile) {
      void invalidateAllDeviceProfile(queryClient);
      setConflict(true);
      return;
    }
    if (error instanceof GramError && error.statusCode < 500) {
      setSaveError(describeApiError(error).message);
      return;
    }
    handleError(error, { title: "Profile not saved" });
  };
  const create = useCreateDeviceProfileMutation({
    onSuccess: () => {
      invalidate();
      toast.success("Profile created");
      void navigate(profilesHref);
    },
    onError: onSaveError,
  });
  const update = useUpdateDeviceProfileMutation({
    onSuccess: () => {
      invalidate();
      toast.success("Profile saved");
      void navigate(profilesHref);
    },
    onError: onSaveError,
  });
  const saving = create.isPending || update.isPending;

  const hardCodedParse =
    draft.hardCoded === null ? null : parseHardCoded(draft.hardCoded);
  const canSave =
    canEdit &&
    !conflict &&
    !(changedElsewhere && !pristine) &&
    draft.name.trim() !== "" &&
    draft.harnesses.length > 0 &&
    (hardCodedParse === null || hardCodedParse.ok) &&
    !saving;

  const save = () => {
    setSaveError(null);
    const configurations = draftConfigurations(draft);
    if (!configurations.ok) return;
    const body = {
      name: draft.name.trim(),
      layer: draft.layer,
      harnesses: draft.harnesses,
      configurations: configurations.configurations,
    };
    if (base) {
      update.mutate({
        request: {
          updateProfileRequestBody: {
            id: base.id,
            expectedVersion: base.version,
            ...body,
          },
        },
      });
    } else {
      create.mutate({ request: { createProfileRequestBody: body } });
    }
  };

  const added = new Set<ConfigurationType>([
    ...(draft.inference ? (["inference_endpoint"] as const) : []),
    ...(draft.hardCoded !== null ? (["hard_coded_config"] as const) : []),
  ]);
  const addConfiguration = (type: ConfigurationType) => {
    setDraft((current) =>
      type === "inference_endpoint"
        ? { ...current, inference: { ...EMPTY_INFERENCE } }
        : { ...current, hardCoded: EMPTY_HARD_CODED },
    );
  };

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        <Link
          to={profilesHref}
          className="text-muted-foreground hover:text-foreground inline-flex w-fit items-center gap-1 text-sm"
        >
          <ArrowLeft aria-hidden="true" className="size-3.5" />
          Profiles
        </Link>
        <PageEyebrow />
        <Heading variant="h4" className="text-display-sm font-thin">
          {base ? base.name : "New profile"}
        </Heading>
      </div>

      <div className="grid grid-cols-1 items-start gap-6 lg:grid-cols-[minmax(0,1fr)_280px]">
        <form
          className="flex min-w-0 flex-col gap-6"
          onSubmit={(event) => {
            event.preventDefault();
            if (canSave) save();
          }}
        >
          {/* Locked while saving: a save navigates away, so later edits would be lost. */}
          <fieldset disabled={saving || !canEdit} className="contents">
            <FieldGroup>
              <Field>
                <FieldLabel htmlFor="device-profile-name">
                  Profile name
                </FieldLabel>
                <Input
                  id="device-profile-name"
                  value={draft.name}
                  onChange={(name) => setDraft((d) => ({ ...d, name }))}
                />
              </Field>

              <Field>
                <FieldLabel>Layer</FieldLabel>
                <SegmentedControl
                  ariaLabel="Layer"
                  className="w-fit self-start"
                  value={draft.layer}
                  onChange={(layer) => setDraft((d) => ({ ...d, layer }))}
                  options={[
                    { value: "user", label: "User" },
                    { value: "managed", label: "Managed" },
                  ]}
                />
                <FieldDescription>
                  User writes ~/.claude/settings.json, which people can change.
                  Managed writes the system managed-settings.json through the
                  device helper, which people can&apos;t override. A managed
                  profile does nothing on a device without the helper; it does
                  not fall back to User.
                </FieldDescription>
              </Field>

              <fieldset className="flex flex-col gap-2">
                <legend className="mb-2 text-sm font-medium">Harnesses</legend>
                {Object.entries(HARNESS_LABELS).map(([harness, label]) => (
                  <label
                    key={harness}
                    className="inline-flex items-center gap-2 text-sm"
                  >
                    <Checkbox
                      checked={draft.harnesses.includes(harness)}
                      onCheckedChange={(checked) =>
                        setDraft((d) => ({
                          ...d,
                          harnesses:
                            checked === true
                              ? [...d.harnesses, harness]
                              : d.harnesses.filter((h) => h !== harness),
                        }))
                      }
                    />
                    {label}
                  </label>
                ))}
              </fieldset>
            </FieldGroup>

            <section className="flex flex-col gap-3">
              <div className="flex items-center justify-between gap-3">
                <Heading variant="h4" className="normal-case">
                  Configurations
                </Heading>
                {canEdit && added.size > 0 && (
                  <DropdownMenu>
                    <DropdownMenuTrigger asChild>
                      <Button
                        type="button"
                        variant="secondary"
                        size="sm"
                        icon="plus"
                        aria-label="Add configuration"
                        disabled={added.size === CONFIGURATION_TYPES.length}
                      />
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="end">
                      <DropdownMenuLabel className="text-eyebrow">
                        Configuration type
                      </DropdownMenuLabel>
                      {CONFIGURATION_TYPES.map((type) => (
                        <DropdownMenuItem
                          key={type}
                          disabled={added.has(type)}
                          onSelect={() => addConfiguration(type)}
                        >
                          {CONFIGURATION_LABELS[type]}
                        </DropdownMenuItem>
                      ))}
                    </DropdownMenuContent>
                  </DropdownMenu>
                )}
              </div>

              {canEdit && added.size === 0 && (
                <div className="grid grid-cols-1 gap-3 border border-dashed p-3 sm:grid-cols-2">
                  {CONFIGURATION_TYPES.map((type) => (
                    <button
                      key={type}
                      type="button"
                      onClick={() => addConfiguration(type)}
                      className="text-muted-foreground hover:text-foreground hover:bg-accent/50 focus-visible:ring-ring flex min-h-24 flex-col items-center justify-center gap-2 p-4 transition-colors focus-visible:ring-2 focus-visible:outline-none"
                    >
                      <Plus aria-hidden="true" className="size-5" />
                      <span>{CONFIGURATION_LABELS[type]}</span>
                    </button>
                  ))}
                </div>
              )}

              {draft.inference && (
                <InferenceCard
                  value={draft.inference}
                  onChange={(inference) =>
                    setDraft((d) => ({ ...d, inference }))
                  }
                  onRemove={() => setDraft((d) => ({ ...d, inference: null }))}
                />
              )}
              {draft.hardCoded !== null && (
                <ConfigurationCard
                  type="hard_coded_config"
                  onRemove={() => setDraft((d) => ({ ...d, hardCoded: null }))}
                >
                  <Field>
                    <FieldLabel htmlFor="device-profile-hard-coded">
                      Settings JSON
                    </FieldLabel>
                    <TextArea
                      id="device-profile-hard-coded"
                      rows={10}
                      className="font-mono text-sm"
                      value={draft.hardCoded}
                      onChange={(hardCoded) =>
                        setDraft((d) => ({ ...d, hardCoded }))
                      }
                    />
                    <FieldDescription>
                      We do not recommend using custom configuration to deliver
                      credentials or other sensitive values.
                    </FieldDescription>
                    {hardCodedParse && !hardCodedParse.ok && (
                      <FieldError>{hardCodedParse.error}</FieldError>
                    )}
                  </Field>
                </ConfigurationCard>
              )}
            </section>
          </fieldset>

          {(conflict || (changedElsewhere && !pristine)) && (
            <Alert variant="warning" title="Profile changed elsewhere">
              <div className="flex flex-col gap-3">
                <span>
                  Someone saved this profile after you opened it. Reload to see
                  their version, or keep your changes and save over it.
                </span>
                <div className="flex gap-2">
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    disabled={!changedElsewhere}
                    onClick={reloadStored}
                  >
                    <Button.Text>Reload</Button.Text>
                  </Button>
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    disabled={!changedElsewhere}
                    onClick={keepDraft}
                  >
                    <Button.Text>Keep my changes</Button.Text>
                  </Button>
                </div>
              </div>
            </Alert>
          )}
          {saveError && <ErrorAlert error={saveError} title="Not saved" />}

          {canEdit && (
            <div className="flex justify-end gap-2">
              <Button type="button" variant="secondary" asChild>
                <Link to={profilesHref}>Cancel</Link>
              </Button>
              <Button type="submit" disabled={!canSave}>
                <Button.Text>{saving ? "Saving…" : "Save profile"}</Button.Text>
              </Button>
            </div>
          )}

          {canEdit && profile && <DeleteProfileSection profile={profile} />}
        </form>

        {profile && <UsedByPanel profile={profile} />}
      </div>
    </div>
  );
}

function ConfigurationCard({
  type,
  summary,
  onRemove,
  children,
}: {
  type: ConfigurationType;
  summary?: string;
  onRemove: () => void;
  children: React.ReactNode;
}) {
  return (
    <div className="bg-card border">
      <div className="flex items-center justify-between gap-3 border-b px-4 py-2">
        <span className="flex min-w-0 items-baseline gap-3">
          <span className="text-eyebrow">{CONFIGURATION_LABELS[type]}</span>
          {summary && (
            <span className="text-muted-foreground truncate text-sm">
              {summary}
            </span>
          )}
        </span>
        <Button
          type="button"
          variant="tertiary"
          size="xs"
          aria-label={`Remove ${CONFIGURATION_LABELS[type].toLowerCase()} configuration`}
          onClick={onRemove}
        >
          <Button.Text>Remove</Button.Text>
        </Button>
      </div>
      <div className="p-4">{children}</div>
    </div>
  );
}

function InferenceCard({
  value,
  onChange,
  onRemove,
}: {
  value: InferenceDraft;
  onChange: (value: InferenceDraft) => void;
  onRemove: () => void;
}) {
  const set =
    (key: keyof InferenceDraft) =>
    (next: string): void =>
      onChange({ ...value, [key]: next });
  const summary = [PROVIDER_LABELS[value.provider], value.region]
    .filter(Boolean)
    .join(" · ");
  return (
    <ConfigurationCard
      type="inference_endpoint"
      summary={summary}
      onRemove={onRemove}
    >
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <Field>
          <FieldLabel htmlFor="device-profile-provider">Provider</FieldLabel>
          <Select
            value={value.provider}
            onValueChange={(provider) =>
              onChange({ ...value, provider: provider as Provider })
            }
          >
            <SelectTrigger id="device-profile-provider" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {(Object.keys(PROVIDER_LABELS) as Provider[]).map((provider) => (
                <SelectItem key={provider} value={provider}>
                  {PROVIDER_LABELS[provider]}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
        {value.provider !== "gateway" && (
          <TextField
            id="device-profile-region"
            label="Region"
            value={value.region}
            onChange={set("region")}
            placeholder={value.provider === "vertex" ? "us-east5" : "us-east-1"}
          />
        )}
        {value.provider === "bedrock" && (
          <TextField
            id="device-profile-aws-profile"
            label="AWS profile name on devices"
            value={value.awsProfile}
            onChange={set("awsProfile")}
            mono
          />
        )}
        {value.provider === "vertex" && (
          <TextField
            id="device-profile-vertex-project"
            label="GCP project"
            value={value.vertexProjectId}
            onChange={set("vertexProjectId")}
            mono
          />
        )}
        <TextField
          id="device-profile-base-url"
          label={value.provider === "gateway" ? "Base URL" : "Custom URL"}
          optional={value.provider !== "gateway"}
          value={value.baseURL}
          onChange={set("baseURL")}
          placeholder="https://"
          mono
        />
        <TextField
          id="device-profile-main-model"
          label="Main model"
          optional
          value={value.mainModel}
          onChange={set("mainModel")}
          mono
        />
        <TextField
          id="device-profile-fast-model"
          label="Fast model"
          optional
          value={value.fastModel}
          onChange={set("fastModel")}
          mono
        />
      </div>
    </ConfigurationCard>
  );
}

function TextField({
  id,
  label,
  value,
  onChange,
  placeholder,
  optional,
  mono,
}: {
  id: string;
  label: string;
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  optional?: boolean;
  mono?: boolean;
}) {
  return (
    <Field>
      <FieldLabel htmlFor={id}>
        {label}
        {optional && (
          <span className="text-muted-foreground font-normal"> (optional)</span>
        )}
      </FieldLabel>
      <Input
        id={id}
        value={value}
        onChange={onChange}
        placeholder={placeholder}
        className={mono ? "font-mono" : undefined}
      />
    </Field>
  );
}

function UsedByPanel({ profile }: { profile: DeviceProfile }) {
  const orgRoutes = useOrgRoutes();
  const lookups = useAudienceLookups();
  const rulesQuery = useDeviceProfileRules(undefined, undefined, {
    throwOnError: false,
  });
  const rules = (rulesQuery.data?.rules ?? []).filter(
    (rule) => rule.profileId === profile.id,
  );
  return (
    <aside
      aria-label="Profile usage"
      className="bg-card flex flex-col gap-3 border p-4"
    >
      <span className="text-eyebrow">Used by</span>
      {rulesQuery.isPending ? (
        <Skeleton>
          <div className="h-10" />
        </Skeleton>
      ) : rules.length === 0 ? (
        <span className="text-muted-foreground text-sm">No rules</span>
      ) : (
        <ul className="flex flex-col gap-1 text-sm">
          {rules.map((rule) => (
            <li key={rule.id}>
              Rule {rule.position + 1} ·{" "}
              {describeAudience(rule.principalUrn, lookups)}
            </li>
          ))}
        </ul>
      )}
      <Link
        to={orgRoutes.deviceProfiles.href()}
        className="text-sm underline-offset-2 hover:underline"
      >
        Edit rules
      </Link>
    </aside>
  );
}

function DeleteProfileSection({ profile }: { profile: DeviceProfile }) {
  const orgRoutes = useOrgRoutes();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const remove = useDeleteDeviceProfileMutation({
    onSuccess: () => {
      void invalidateAllDeviceProfiles(queryClient);
      void invalidateAllDeviceProfileRules(queryClient);
      toast.success("Profile deleted");
      void navigate(orgRoutes.deviceProfiles.href());
    },
    // In the hook options, not per call: the client's default error toast
    // runs only when the hook has no onError, so this is the one handler.
    onError: (error) => {
      if (error instanceof GramError && error.statusCode === 409) {
        void invalidateAllDeviceProfile(queryClient);
      } else {
        handleError(error, { title: "Profile not deleted" });
      }
    },
  });
  const refusal =
    remove.error instanceof GramError && remove.error.statusCode === 409
      ? describeApiError(remove.error).message
      : null;
  return (
    <>
      <DangerSettingsSection>
        <DangerSettingsSection.Header>
          <DangerSettingsSection.Title>
            Delete profile
          </DangerSettingsSection.Title>
        </DangerSettingsSection.Header>
        <DangerSettingsSection.Panel>
          <DangerSettingsSection.Body>
            <div>
              <Button
                type="button"
                variant="destructive-primary"
                disabled={profile.ruleCount > 0}
                tooltip={
                  profile.ruleCount > 0
                    ? "Remove the rules that apply this profile first"
                    : undefined
                }
                onClick={() => {
                  remove.reset();
                  setOpen(true);
                }}
              >
                <Button.Text>Delete profile</Button.Text>
              </Button>
            </div>
          </DangerSettingsSection.Body>
        </DangerSettingsSection.Panel>
      </DangerSettingsSection>
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title={`Delete ${profile.name}?`}
        description="This can't be undone."
        confirmLabel="Delete profile"
        pendingLabel="Deleting…"
        isPending={remove.isPending}
        error={refusal ?? undefined}
        onConfirm={() =>
          remove.mutate({
            request: { id: profile.id, expectedVersion: profile.version },
          })
        }
      />
    </>
  );
}

function sameDraft(a: ProfileDraft, b: ProfileDraft): boolean {
  return JSON.stringify(a) === JSON.stringify(b);
}
