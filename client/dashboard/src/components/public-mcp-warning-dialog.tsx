import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from "@/components/ui/Accordion";
import { Dialog } from "@/components/ui/Dialog";
import { Button } from "@/components/ui/Button";
import { Input } from "@/components/ui/Input";
import { Text } from "@/components/ui/Text";
import { useProjectSlugForRequests } from "@/contexts/Sdk";
import { useListToolSchemaStaticValues } from "@gram/client/react-query/listToolSchemaStaticValues.js";
import { ExternalLink, ShieldAlert } from "lucide-react";
import { useEffect, useId, useState } from "react";

interface PublicMcpWarningDialogProps {
  isOpen: boolean;
  onClose: () => void;
  onConfirm: () => void;
  isLoading?: boolean;
  toolsetSlug: string;
  environmentSlug: string;
  variableNames: string[];
  /** Typed to confirm when the server uses stored values. */
  serverName: string;
}

export function PublicMcpWarningDialog({
  isOpen,
  onClose,
  onConfirm,
  isLoading = false,
  toolsetSlug,
  environmentSlug,
  variableNames,
  serverName,
}: PublicMcpWarningDialogProps): JSX.Element {
  // Stored values let any caller act as the owner, so that case asks the
  // user to type the server name instead of taking one click.
  const usesStoredValues = variableNames.length > 0;
  const confirmValue = serverName.trim();
  const [typed, setTyped] = useState("");
  useEffect(() => {
    if (!isOpen) setTyped("");
  }, [isOpen]);
  const typedMatches = !usesStoredValues || typed.trim() === confirmValue;
  const confirmInputId = useId();
  const gramProject = useProjectSlugForRequests();
  const staticValues = useListToolSchemaStaticValues(
    { slug: toolsetSlug, gramProject },
    undefined,
    {
      enabled: isOpen,
      retry: false,
      throwOnError: false,
    },
  );

  // Once the check settles with no static values, the stored-values dialog has
  // nothing to show for them and drops the section. The one-click dialog keeps
  // it, because its text asks the user to review these values.
  const noStaticValues =
    staticValues.isSuccess &&
    !staticValues.isFetching &&
    staticValues.data.tools.length === 0;
  const showStaticValues = !(usesStoredValues && noStaticValues);

  const handleConfirm = () => {
    if (!typedMatches) return;
    onConfirm();
    onClose();
  };

  return (
    <Dialog open={isOpen} onOpenChange={onClose}>
      <Dialog.Content className="border-destructive max-w-2xl overflow-hidden border-t-2 p-0">
        <div className="p-6">
          <Dialog.Header>
            <Dialog.Title className="flex items-center gap-2">
              <ShieldAlert
                className="text-destructive h-5 w-5 shrink-0"
                aria-hidden="true"
              />
              {usesStoredValues
                ? "Anyone with the URL can use your stored values"
                : "Review public server values"}
            </Dialog.Title>
            {usesStoredValues ? (
              <Dialog.Description>
                Each call runs with the values below, as if you made it.
              </Dialog.Description>
            ) : (
              <Dialog.Description>
                Anyone with this server&apos;s URL can read its tool
                definitions. We recommend you review the static values in each
                tool&apos;s input schema and confirm they do not contain
                sensitive information. These values will be visible to anyone
                who can view this server&apos;s tools.
              </Dialog.Description>
            )}
          </Dialog.Header>

          <div className="mt-4 max-h-[60vh] space-y-5 overflow-y-auto pr-2 text-sm">
            {usesStoredValues && (
              <div className="space-y-2">
                <p className="text-eyebrow">Stored values</p>
                <ul className="border-border bg-muted/30 max-h-40 space-y-1 overflow-y-auto border p-3 font-mono">
                  {variableNames.map((name) => (
                    <li key={name} className="text-sm font-light">
                      {name}
                    </li>
                  ))}
                </ul>
                <a
                  href={`/environments/${environmentSlug}`}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-foreground inline-flex items-center gap-1 text-sm underline-offset-4 hover:underline"
                >
                  Review in &quot;Default Environment&quot;
                  <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
                </a>
              </div>
            )}

            {showStaticValues && (
              <div className="space-y-2">
                <p className="text-eyebrow">Tool schema static values</p>
                {usesStoredValues &&
                  staticValues.isSuccess &&
                  staticValues.data.tools.length > 0 && (
                    <Text className="text-muted-foreground">
                      Anyone with the URL can read these.
                    </Text>
                  )}
                {staticValues.isPending && (
                  <Text className="text-muted-foreground">
                    Loading tool schema values...
                  </Text>
                )}
                {staticValues.isFetching && !staticValues.isPending && (
                  <Text className="text-muted-foreground">
                    Refreshing tool schema values...
                  </Text>
                )}
                {staticValues.isError && (
                  <div className="border-destructive space-y-3 border p-3">
                    <Text>Tool schema values could not be loaded.</Text>
                    <Button
                      variant="tertiary"
                      size="sm"
                      onClick={() => void staticValues.refetch()}
                    >
                      Try again
                    </Button>
                  </div>
                )}
                {!usesStoredValues &&
                  staticValues.isSuccess &&
                  staticValues.data.tools.length === 0 && (
                    <Text className="text-muted-foreground">
                      No hardcoded values found.
                    </Text>
                  )}
                {staticValues.isSuccess &&
                  staticValues.data.tools.length > 0 && (
                    <Accordion
                      type="multiple"
                      className="border-border border px-3"
                    >
                      {staticValues.data.tools.map((tool) => (
                        <AccordionItem key={tool.toolUrn} value={tool.toolUrn}>
                          <AccordionTrigger>
                            <span className="flex min-w-0 items-center gap-2">
                              <span className="truncate font-mono">
                                {tool.toolName}
                              </span>
                              <span className="text-muted-foreground text-xs">
                                {tool.values.length}
                              </span>
                            </span>
                          </AccordionTrigger>
                          <AccordionContent className="space-y-3">
                            {tool.values.map((value, index) => (
                              <div
                                key={`${value.schemaPath}:${value.keyword}:${index}`}
                                className="border-border space-y-2 border p-3"
                              >
                                <div className="flex flex-wrap items-center gap-2">
                                  <span className="text-eyebrow">
                                    {value.keyword}
                                  </span>
                                  <code className="text-muted-foreground break-all text-xs">
                                    {value.schemaPath || "(root)"}
                                  </code>
                                </div>
                                <pre className="bg-muted/30 overflow-x-auto p-2 font-mono text-xs whitespace-pre-wrap break-all">
                                  {value.valueJson}
                                </pre>
                              </div>
                            ))}
                          </AccordionContent>
                        </AccordionItem>
                      ))}
                    </Accordion>
                  )}
              </div>
            )}
          </div>

          {usesStoredValues && (
            <div className="mt-5 grid gap-2">
              <label htmlFor={confirmInputId} className="text-sm">
                To confirm, type the server name:{" "}
                <strong className="break-all">{confirmValue}</strong>
              </label>
              <Input
                id={confirmInputId}
                value={typed}
                onChange={setTyped}
                placeholder={confirmValue}
                mutedPlaceholder
                disabled={isLoading}
                autoComplete="off"
              />
            </div>
          )}

          <Dialog.Footer className="mt-6 gap-2">
            <Button variant="tertiary" onClick={onClose}>
              Cancel
            </Button>
            <Button
              variant="destructive-primary"
              onClick={handleConfirm}
              disabled={
                isLoading ||
                !staticValues.isSuccess ||
                staticValues.isFetching ||
                !typedMatches
              }
            >
              {isLoading ? "Publishing..." : "Make public"}
            </Button>
          </Dialog.Footer>
        </div>
      </Dialog.Content>
    </Dialog>
  );
}
