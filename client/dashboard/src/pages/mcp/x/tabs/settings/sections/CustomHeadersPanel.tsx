import {
  FooterSaveButton,
  SettingsSection,
} from "@/components/detail/settings-section";
import { useReportUnsavedChanges } from "@/components/detail/settings-layout";
import { Alert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { Checkbox } from "@/components/ui/Checkbox";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/Collapsible";
import { FieldError } from "@/components/ui/Field";
import { Input } from "@/components/ui/Input";
import { Label } from "@/components/ui/Label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/Select";
import { Text } from "@/components/ui/Text";
import { useRBAC } from "@/hooks/useRBAC";
import { mcpServerRouteParam } from "@/lib/sources";
import { cn } from "@/lib/utils";
import { useRoutes } from "@/routes";
import type { AuthClient } from "@gram/client/models/components/authclient.js";
import type { McpServer } from "@gram/client/models/components/mcpserver.js";
import { useMcpServerAuthentication } from "@gram/client/react-query/mcpServerAuthentication.js";
import { useMcpServers } from "@gram/client/react-query/mcpServers.js";
import { ChevronRight, Plus, Trash2 } from "lucide-react";
import { useEffect, useState } from "react";
import { Link, useLocation } from "react-router";
import { toast } from "sonner";
import {
  credentialsSettingHeader,
  keepsStoredSecret,
  type CustomHeaderDraft,
} from "./customHeaders";
import { useCustomHeaders, type CustomHeaders } from "./useCustomHeaders";

export const CUSTOM_HEADERS_ID = "custom-headers";

const NAME_LIST = new Intl.ListFormat("en", { type: "conjunction" });

/**
 * The headers a remote server gets on every call, whoever makes it. They are
 * stored on the remote source, so every MCP server in front of it sends them.
 * Few servers need any, so they fold under Advanced below the credentials, open
 * when some are set so the headers in force are visible.
 */
export function CustomHeadersPanel({
  mcpServer,
  remoteMcpServerId,
}: {
  mcpServer: McpServer;
  remoteMcpServerId: string;
}): JSX.Element {
  const { hasScope } = useRBAC();
  const headers = useCustomHeaders(remoteMcpServerId);
  const sharing = useMcpServers({ remoteMcpServerId }, undefined, {
    throwOnError: false,
  });
  const siblings = (sharing.data?.mcpServers ?? []).filter(
    (server) =>
      server.remoteMcpServerId === remoteMcpServerId &&
      server.id !== mcpServer.id,
  );
  // A change reaches every server on the source, and needs write on each.
  const canWrite = [mcpServer, ...siblings].every((server) =>
    hasScope("mcp:write", server.id, server.projectId),
  );
  const credentials = useMcpServerAuthentication(
    { mcpServerId: mcpServer.id },
    undefined,
    { throwOnError: false },
  );
  const sharingUnknown = sharing.isLoading || sharing.isError;
  const [openChoice, setOpen] = useOpenFromLink();
  // Unsaved edits, and a failed save, are never folded away.
  const open =
    headers.dirty ||
    (openChoice ?? (headers.isError || headers.drafts.length > 0));
  const [error, setError] = useState<string | null>(null);
  useReportUnsavedChanges(canWrite && headers.dirty);

  const save = async () => {
    setError(null);
    // Saving the removal of the last header shouldn't fold the panel.
    setOpen(true);
    try {
      await headers.save();
      toast.success("Custom headers updated");
    } catch (err) {
      setError(
        err instanceof Error
          ? err.message
          : "The headers could not be saved. Try again.",
      );
    }
  };

  return (
    <div id={CUSTOM_HEADERS_ID} className="scroll-mt-4">
      <Collapsible open={open} onOpenChange={setOpen}>
        <CollapsibleTrigger asChild>
          <Button variant="tertiary" size="sm" disabled={headers.dirty}>
            <Button.LeftIcon>
              <ChevronRight
                aria-hidden="true"
                className={cn(
                  "size-4 transition-transform",
                  open && "rotate-90",
                )}
              />
            </Button.LeftIcon>
            <Button.Text>Advanced</Button.Text>
          </Button>
        </CollapsibleTrigger>
        <CollapsibleContent className="pt-3">
          <div className="bg-card border">
            <SettingsSection.Body>
              <div className="space-y-1">
                <Text className="block text-sm font-medium">
                  Custom headers
                </Text>
                <Text muted small className="block max-w-3xl">
                  Included on every request to the server. You should usually
                  prefer a credential, but some servers need custom headers to
                  connect.
                  {canWrite
                    ? ""
                    : " Only people who can edit every MCP server that uses these headers can change them."}
                </Text>
              </div>
              {siblings.length > 0 ? (
                <SharedNotice siblings={siblings} />
              ) : null}
              <HeaderList
                headers={headers}
                credentials={credentials.data?.clients ?? []}
                readOnly={!canWrite || headers.saving || sharingUnknown}
              />
              {sharing.isError ? (
                <FieldError>
                  Couldn&apos;t check which other MCP servers use these headers,
                  so they can&apos;t be changed right now. Reload the page to
                  try again.
                </FieldError>
              ) : null}
              {error ? (
                <Alert variant="error" dismissible={false}>
                  {error}
                </Alert>
              ) : null}
            </SettingsSection.Body>
            {canWrite && headers.dirty ? (
              <SettingsSection.Footer>
                {headers.problem ? (
                  <SettingsSection.FooterHint>
                    {headers.problem}
                  </SettingsSection.FooterHint>
                ) : null}
                <SettingsSection.FooterActions>
                  <Button
                    variant="secondary"
                    size="md"
                    disabled={headers.saving}
                    onClick={() => {
                      setError(null);
                      headers.discard();
                    }}
                  >
                    <Button.Text>Cancel</Button.Text>
                  </Button>
                  <FooterSaveButton
                    pending={headers.saving}
                    disabled={
                      headers.problem !== null ||
                      headers.saving ||
                      sharingUnknown
                    }
                    onClick={() => void save()}
                  />
                </SettingsSection.FooterActions>
              </SettingsSection.Footer>
            ) : null}
          </div>
        </CollapsibleContent>
      </Collapsible>
    </div>
  );
}

/**
 * Whether the reader opened or closed the panel, or null before they did
 * either. A link to the headers opens it, also when it is already on screen.
 */
function useOpenFromLink(): [boolean | null, (open: boolean) => void] {
  const location = useLocation();
  const [open, setOpen] = useState<boolean | null>(null);
  useEffect(() => {
    if (location.hash === `#${CUSTOM_HEADERS_ID}`) setOpen(true);
  }, [location]);
  return [open, setOpen];
}

function SharedNotice({
  siblings,
}: {
  siblings: readonly McpServer[];
}): JSX.Element {
  const routes = useRoutes();
  return (
    <Text muted small className="block">
      These headers are shared. Changes also apply to{" "}
      {siblings.map((server, index) => (
        <span key={server.id}>
          {index > 0 ? ", " : ""}
          <Link
            to={routes.mcp.details.settings.href(mcpServerRouteParam(server))}
            className="underline underline-offset-2"
          >
            {server.name || "Unnamed MCP server"}
          </Link>
        </span>
      ))}
      .
    </Text>
  );
}

function HeaderList({
  headers,
  credentials,
  readOnly,
}: {
  headers: CustomHeaders;
  credentials: readonly AuthClient[];
  readOnly: boolean;
}): JSX.Element {
  if (headers.isLoading) {
    return (
      <Text muted small className="block">
        Loading…
      </Text>
    );
  }
  if (headers.isError) {
    return (
      <div className="flex items-center gap-2">
        <FieldError>The custom headers could not be loaded.</FieldError>
        <Button variant="secondary" size="sm" onClick={headers.retry}>
          <Button.Text>Retry</Button.Text>
        </Button>
      </div>
    );
  }
  return (
    <>
      {headers.drafts.length === 0 ? (
        <Text muted small className="block">
          No custom headers.
        </Text>
      ) : (
        <ul className="border-border divide-y border">
          {headers.drafts.map((draft) => (
            <HeaderRow
              key={draft.key}
              draft={draft}
              overriddenBy={credentialsSettingHeader(draft.name, credentials)}
              readOnly={readOnly}
              onChange={headers.change}
              onRemove={() => headers.remove(draft)}
            />
          ))}
        </ul>
      )}
      {readOnly && !headers.saving ? null : (
        <Button
          variant="secondary"
          size="sm"
          disabled={headers.saving}
          onClick={headers.add}
        >
          <Button.LeftIcon>
            <Plus className="h-4 w-4" />
          </Button.LeftIcon>
          <Button.Text>Add header</Button.Text>
        </Button>
      )}
    </>
  );
}

function HeaderRow({
  draft,
  overriddenBy,
  readOnly,
  onChange,
  onRemove,
}: {
  draft: CustomHeaderDraft;
  /** The credentials whose own value for this name is sent instead. */
  overriddenBy: readonly string[];
  readOnly: boolean;
  onChange: (draft: CustomHeaderDraft) => void;
  onRemove: () => void;
}): JSX.Element {
  const label = draft.name || "this header";
  const stored = draft.source === "stored";
  return (
    <li className="space-y-3 px-3 py-3">
      <div className="flex items-start gap-2">
        <div className="grid min-w-0 flex-1 gap-2 md:grid-cols-[minmax(0,1fr)_11rem_minmax(0,1.5fr)]">
          <Input
            aria-label="Header name"
            placeholder="Header name"
            value={draft.name}
            disabled={readOnly}
            noAutofill
            onChange={(name) => onChange({ ...draft, name })}
          />
          <Select
            value={draft.source}
            disabled={readOnly}
            onValueChange={(source) =>
              onChange({
                ...draft,
                source: source === "forwarded" ? "forwarded" : "stored",
              })
            }
          >
            <SelectTrigger
              className="w-full"
              aria-label={`Value source for ${label}`}
            >
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="stored">Stored value</SelectItem>
              <SelectItem value="forwarded">Caller&apos;s header</SelectItem>
            </SelectContent>
          </Select>
          {stored ? (
            <Input
              aria-label={`Value for ${label}`}
              placeholder={
                keepsStoredSecret(draft)
                  ? readOnly
                    ? "Stored"
                    : "Stored. Enter a new value to replace it."
                  : "Value"
              }
              value={draft.value}
              disabled={readOnly}
              // Rows are read-only while saving, so a secret stays masked then too.
              type={draft.isSecret ? "password" : undefined}
              reveal={draft.isSecret && !readOnly}
              noAutofill
              onChange={(value) => onChange({ ...draft, value })}
            />
          ) : (
            <Input
              aria-label={`Caller header for ${label}`}
              placeholder="Header to copy, e.g. X-Service-Token"
              value={draft.fromHeader}
              disabled={readOnly}
              noAutofill
              onChange={(fromHeader) => onChange({ ...draft, fromHeader })}
            />
          )}
        </div>
        {readOnly ? null : (
          <Button
            variant="tertiary"
            size="sm"
            aria-label={`Remove ${draft.name || "header"}`}
            onClick={onRemove}
          >
            <Trash2 className="h-4 w-4" />
          </Button>
        )}
      </div>
      <div className="flex flex-wrap gap-x-6 gap-y-2">
        {stored ? (
          <HeaderCheckbox
            id={`${draft.key}-secret`}
            checked={draft.isSecret}
            disabled={readOnly}
            onChange={(isSecret) => onChange({ ...draft, isSecret })}
          >
            Secret: stored encrypted, never shown
          </HeaderCheckbox>
        ) : null}
        <HeaderCheckbox
          id={`${draft.key}-required`}
          checked={draft.isRequired}
          disabled={readOnly}
          onChange={(isRequired) => onChange({ ...draft, isRequired })}
        >
          {stored ? "Required" : "Required: calls without it are refused"}
        </HeaderCheckbox>
      </div>
      {overriddenBy.length > 0 ? (
        <Alert variant="warning" title={null} dismissible={false}>
          {NAME_LIST.format(overriddenBy)} also{" "}
          {overriddenBy.length === 1 ? "sets" : "set"} {draft.name.trim()}.
          Calls that use{" "}
          {overriddenBy.length === 1
            ? "that credential send its value"
            : "one of those credentials send its value"}{" "}
          instead of this one.
        </Alert>
      ) : null}
    </li>
  );
}

function HeaderCheckbox({
  id,
  checked,
  disabled,
  onChange,
  children,
}: {
  id: string;
  checked: boolean;
  disabled: boolean;
  onChange: (checked: boolean) => void;
  children: string;
}): JSX.Element {
  return (
    <div className="flex items-center gap-2">
      <Checkbox
        id={id}
        checked={checked}
        disabled={disabled}
        onCheckedChange={(next) => onChange(next === true)}
      />
      <Label htmlFor={id}>
        <Text small>{children}</Text>
      </Label>
    </div>
  );
}
