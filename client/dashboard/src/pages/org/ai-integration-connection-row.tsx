import { RequireScope } from "@/components/require-scope";
import { AgentProviderIcon } from "@/components/agent-providers/AgentProviderIcon";
import { AGENT_PROVIDERS } from "@/components/agent-providers/agent-providers";
import { Switch } from "@/components/ui/Switch";
import { SimpleTooltip } from "@/components/ui/Tooltip";
import { Text } from "@/components/ui/Text";
import { Button } from "@/components/ui/Button";
import { Stack } from "@/components/ui/Stack";
import { ChevronDown, PlugZap, Trash2 } from "lucide-react";
import { useMemo, useState } from "react";
import {
  ConfigureSheet,
  ConnectionStatusBadge,
} from "./ai-integration-configure-sheet";
import {
  type AIIntegrationProvider,
  providerSchedules,
} from "./ai-integration-providers";
import {
  type AIIntegrationStreamRow,
  AIIntegrationStreamsTable,
} from "./ai-integration-streams-table";
import { useAIIntegrationConfigForm } from "./use-ai-integration-config-form";
import {
  runtimeOrDefault,
  useScheduleRuntimes,
} from "./use-ai-integration-schedules";

// One provider connection: a collapsed row that expands to reveal the
// provider's event and metric streams, with the credential form in a side
// sheet. A deleteOnly row appears only for a saved connection and offers just
// its Delete action, for a provider whose setup is turned off.
export function AIIntegrationConnectionRow({
  provider,
  deleteOnly = false,
}: {
  provider: AIIntegrationProvider;
  deleteOnly?: boolean;
}): JSX.Element | null {
  const [configureOpen, setConfigureOpen] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const form = useAIIntegrationConfigForm(provider, {
    onSaveSuccess: () => setConfigureOpen(false),
    onDeleteSuccess: () => setConfigureOpen(false),
  });
  const schedules = useMemo(() => providerSchedules(provider), [provider]);
  const { runtimes, toggle, retry } = useScheduleRuntimes(provider);
  const iconSource = AGENT_PROVIDERS[provider.providerId].iconSource;

  const activeCount = schedules.filter(
    (schedule) => runtimeOrDefault(runtimes, schedule.schedule).enabled,
  ).length;
  const summary = streamSummary({
    configured: form.isConfigured,
    activeCount,
    total: schedules.length,
  });

  const streamRows = schedules.map((schedule): AIIntegrationStreamRow => ({
    key: `${provider.provider}:${schedule.schedule}`,
    schedule,
    runtime: runtimeOrDefault(runtimes, schedule.schedule),
    configured: form.isConfigured,
    connectionEnabled: form.enabled,
    toggle,
    retry,
  }));

  const handleDelete = () => {
    if (!form.isConfigured) return;
    if (!window.confirm(`Delete the ${provider.name} AI integration?`)) return;
    form.remove();
  };

  if (deleteOnly) {
    if (!form.isConfigured) return null;
    return (
      <div className="p-4">
        <Stack
          direction="horizontal"
          justify="space-between"
          align="center"
          gap={4}
        >
          <Stack gap={1} className="min-w-0 flex-1">
            <Stack
              direction="horizontal"
              align="center"
              gap={2}
              className="min-w-0"
            >
              <AgentProviderIcon
                source={iconSource}
                className="text-foreground h-4 w-4 shrink-0"
              />
              <Text variant="body" className="min-w-0 truncate font-medium">
                {provider.name}
              </Text>
            </Stack>
            <Text muted small className="ml-6">
              Turned off while Speakeasy rebuilds this import. You can still
              delete the saved connection and its key.
            </Text>
          </Stack>
          <RequireScope scope="org:admin" level="component">
            <Button
              variant="destructive-secondary"
              size="sm"
              onClick={handleDelete}
              disabled={form.isMutating}
            >
              <Button.LeftIcon>
                <Trash2 className="size-3.5" />
              </Button.LeftIcon>
              <Button.Text>Delete connection</Button.Text>
            </Button>
          </RequireScope>
        </Stack>
      </div>
    );
  }

  return (
    <div className="flex flex-col">
      {/* The whole header row toggles the streams, so interactive children
          stop propagation to keep their own clicks from collapsing it. */}
      <div
        role="button"
        tabIndex={0}
        aria-expanded={expanded}
        aria-label={`${expanded ? "Hide" : "Show"} ${provider.name} streams`}
        onClick={() => setExpanded((current) => !current)}
        onKeyDown={(event) => {
          if (event.key !== "Enter" && event.key !== " ") return;
          event.preventDefault();
          setExpanded((current) => !current);
        }}
        className="hover:bg-muted/50 cursor-pointer p-4 transition-colors focus-visible:outline-none"
      >
        <Stack
          direction="horizontal"
          justify="space-between"
          align="center"
          gap={4}
        >
          <Stack gap={1} className="min-w-0 flex-1">
            <Stack
              direction="horizontal"
              align="center"
              gap={2}
              className="min-w-0"
            >
              <AgentProviderIcon
                source={iconSource}
                className="text-foreground h-4 w-4 shrink-0"
              />
              <Text variant="body" className="min-w-0 truncate font-medium">
                {provider.name}
              </Text>
              <ConnectionStatusBadge
                enabled={form.enabled}
                configured={form.isConfigured}
              />
            </Stack>
            <Text muted small className="ml-6 truncate">
              {provider.description}
            </Text>
          </Stack>

          <Stack
            direction="horizontal"
            align="center"
            gap={3}
            className="shrink-0"
          >
            {/* Secondary info: drop it before squeezing the provider name.
                Sized against the main content container, not the viewport. */}
            <Text muted small className="hidden whitespace-nowrap @3xl:block">
              {summary}
            </Text>
            <RequireScope scope="org:admin" level="component">
              <SimpleTooltip
                tooltip={
                  form.isConfigured
                    ? "Pause or resume the whole connection. Applies immediately."
                    : "Connect the provider before enabling it."
                }
              >
                <span onClick={(event) => event.stopPropagation()}>
                  <Switch
                    checked={form.enabled}
                    onCheckedChange={form.saveEnabled}
                    disabled={
                      !form.isConfigured || form.isLoading || form.isMutating
                    }
                    aria-label={`Enable ${provider.name} connection`}
                  />
                </span>
              </SimpleTooltip>
            </RequireScope>
            <RequireScope scope="org:admin" level="component">
              <Button
                variant="secondary"
                size="sm"
                onClick={(event) => {
                  event.stopPropagation();
                  setConfigureOpen(true);
                }}
              >
                <Button.LeftIcon>
                  <PlugZap className="size-3.5" />
                </Button.LeftIcon>
                <Button.Text>
                  {form.isConfigured ? "Configure" : "Connect"}
                </Button.Text>
              </Button>
            </RequireScope>
            <ChevronDown
              aria-hidden
              className={`text-muted-foreground h-4 w-4 shrink-0 transition-transform ${expanded ? "rotate-180" : ""}`}
            />
          </Stack>
        </Stack>
      </div>

      {expanded ? (
        <Stack gap={3} className="px-4 pb-4 pl-10">
          <AIIntegrationStreamsTable rows={streamRows} />
          {form.isConfigured ? (
            <Stack direction="horizontal" justify="end" align="center">
              <RequireScope scope="org:admin" level="component">
                <Button
                  variant="destructive-secondary"
                  size="sm"
                  onClick={handleDelete}
                  disabled={form.isMutating}
                >
                  <Button.LeftIcon>
                    <Trash2 className="size-3.5" />
                  </Button.LeftIcon>
                  <Button.Text>Delete connection</Button.Text>
                </Button>
              </RequireScope>
            </Stack>
          ) : null}
        </Stack>
      ) : null}

      <ConfigureSheet
        provider={provider}
        form={form}
        open={configureOpen}
        onOpenChange={setConfigureOpen}
      />
    </div>
  );
}

function streamSummary({
  configured,
  activeCount,
  total,
}: {
  configured: boolean;
  activeCount: number;
  total: number;
}): string {
  const noun = total === 1 ? "stream" : "streams";
  if (!configured) return `${total} ${noun} available`;
  return `${activeCount} of ${total} ${noun} active`;
}
