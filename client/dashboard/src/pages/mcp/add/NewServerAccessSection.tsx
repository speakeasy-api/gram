import { InlineChoice } from "@/components/access/AccessListRow";
import { Alert } from "@/components/ui/Alert";
import { Avatar, AvatarFallback } from "@/components/ui/Avatar";
import { Button } from "@/components/ui/Button";
import { Checkbox } from "@/components/ui/Checkbox";
import { Skeleton } from "@/components/ui/Skeleton";
import { Text } from "@/components/ui/Text";
import { useUser } from "@/contexts/Auth";
import { AddAudienceDialog } from "@/pages/mcp/access/AddAudienceDialog";
import { PrincipalBadge } from "@/pages/mcp/access/PrincipalBadge";
import { useAudienceOptions } from "@gram/client/react-query/audienceOptions.js";
import { Plus, X } from "lucide-react";
import { useState, type JSX, type ReactNode } from "react";
import {
  NEW_SERVER_ACCESS_LEVELS,
  type NewServerAccessLevel,
  type NewServerAccessRow,
} from "./newServerAccess";
import type { NewServerAccess } from "./useNewServerAccess";

const LEVEL_HELP: Record<NewServerAccessLevel, string> = {
  Use: "Connect to the server and call its tools.",
  View: "See the server and its settings.",
  Manage: "Change its settings, tools and endpoints.",
  "Manage and use": "Change it, and connect to it.",
};

/**
 * Who will reach a server once it exists, shown before anything is created.
 * Creating gives the creator Manage only; being able to connect is a choice
 * they make here.
 */
export function NewServerAccessSection({
  access,
  serverName,
  disabled,
  startsOff,
}: {
  access: NewServerAccess;
  serverName: string;
  disabled?: boolean;
  /**
   * When the server starts turned off: always, or only when its sign-in setup
   * can't be finished. Use takes effect once it is turned on.
   */
  startsOff?: "always" | "when-setup-is-unfinished";
}): JSX.Element {
  const user = useUser();
  const [adding, setAdding] = useState(false);

  if (access.blocked.manage) {
    return (
      <Alert variant="error" dismissible={false} title="You can't create it">
        A rule in your organization blocks you from managing MCP servers in this
        project, and you would manage the one you create. Ask an org admin to
        lift the block.
      </Alert>
    );
  }

  const creator: NewServerAccessRow = {
    key: `user:${user.id}`,
    name: user.displayName || user.email,
    kind: "user",
    level: access.creatorConnects ? "Manage and use" : "Manage",
  };

  return (
    <div className="border-border space-y-4 border p-4">
      <div>
        <h3 className="text-sm font-medium">Access</h3>
        <Text small muted>
          Who can reach {serverName} through Speakeasy once it is created.
          {startsOff === "always"
            ? " It starts turned off, so nobody can connect until it is turned on."
            : startsOff === "when-setup-is-unfinished"
              ? " If its sign-in setup can't be finished, it starts turned off, and nobody can connect until it is turned on."
              : ""}{" "}
          You can change this later on its Team access tab.
        </Text>
      </div>

      {access.status === "loading" ? (
        <Skeleton label="Loading access" className="h-24 w-full" />
      ) : (
        <div className="divide-border max-h-80 divide-y overflow-y-auto border">
          <Row row={creator} note="You are creating it">
            <label className="flex items-start gap-2 pt-2 pl-10">
              <Checkbox
                checked={access.creatorConnects}
                disabled={disabled || access.blocked.connect}
                onCheckedChange={(checked) =>
                  access.setCreatorConnects(checked === true)
                }
                aria-label="Let me use it too"
              />
              <span>
                <span className="text-sm">Let me use it too</span>
                <Text small muted>
                  {access.blocked.connect
                    ? "A rule in your organization blocks you from connecting to MCP servers in this project."
                    : "Connect to it and call its tools, yourself or through agents you own. Managing it does not include this."}
                </Text>
              </span>
            </label>
          </Row>
          {access.everyServerRules.map((row) => (
            <Row
              key={row.key}
              row={row}
              note={
                row.narrowed
                  ? "From a rule on every server, for some of its tools"
                  : "From a rule on every server"
              }
            />
          ))}
          {access.added.map((row) => (
            <Row
              key={row.key}
              row={row}
              editable={!disabled}
              onLevelChange={access.setLevel}
              onRemove={access.remove}
            />
          ))}
        </div>
      )}

      {access.status === "failed" ? (
        <Text small muted>
          The rules on every server in this project could not be loaded, so they
          are not shown here.
        </Text>
      ) : null}

      {access.canShare ? (
        <Button
          type="button"
          variant="secondary"
          size="sm"
          disabled={disabled}
          onClick={() => setAdding(true)}
        >
          <Button.LeftIcon>
            <Plus className="h-4 w-4" />
          </Button.LeftIcon>
          <Button.Text>Add people or roles</Button.Text>
        </Button>
      ) : (
        <Text small muted>
          Only an org admin can share a server with roles or other people. Ask
          one to add them from its Team access tab once it is created.
        </Text>
      )}

      {access.nobodyCanConnect ? (
        <Alert
          variant="warning"
          dismissible={false}
          title="Nobody can connect to it yet"
        >
          It will be created, but no person or agent will be able to connect to
          it.{" "}
          {access.blocked.connect
            ? access.canShare
              ? "Add a role with Use if anyone should."
              : "Ask an admin to share it if anyone should."
            : access.canShare
              ? "Tick Let me use it too, or add a role with Use, if anyone should."
              : "Tick Let me use it too if you should, or ask an admin to share it."}
        </Alert>
      ) : null}

      {adding ? (
        <AddPrincipals
          serverName={serverName}
          alreadyAdded={[creator.key, ...access.added.map((row) => row.key)]}
          onAdd={(rows) => {
            access.add(rows);
            setAdding(false);
          }}
          onClose={() => setAdding(false)}
        />
      ) : null}
    </div>
  );
}

function AddPrincipals({
  serverName,
  alreadyAdded,
  onAdd,
  onClose,
}: {
  serverName: string;
  alreadyAdded: string[];
  onAdd: (rows: NewServerAccessRow[]) => void;
  onClose: () => void;
}): JSX.Element {
  const options = useAudienceOptions();
  return (
    <AddAudienceDialog
      title="Share the new server"
      description={`Give people or roles access to ${serverName} once it is created. They start with Use; change it on their row.`}
      kinds={["role", "user"]}
      alreadyAdded={alreadyAdded}
      pending={false}
      onAdd={(principalUrns) =>
        onAdd(
          principalUrns.map((principalUrn) => {
            const option = options.data?.options.find(
              (candidate) => candidate.principalUrn === principalUrn,
            );
            return {
              key: principalUrn,
              name: option?.displayName ?? principalUrn,
              kind: option?.kind ?? "unknown",
              level: "Use",
            };
          }),
        )
      }
      onClose={onClose}
    />
  );
}

function Row({
  row,
  note,
  editable,
  onLevelChange,
  onRemove,
  children,
}: {
  row: NewServerAccessRow;
  note?: string;
  children?: ReactNode;
  editable?: boolean;
  onLevelChange?: (key: string, level: NewServerAccessLevel) => void;
  onRemove?: (key: string) => void;
}): JSX.Element {
  return (
    <div className="px-3 py-2">
      <div className="flex items-center justify-between gap-4">
        <div className="flex min-w-0 items-center gap-3">
          <Avatar className="h-7 w-7">
            <AvatarFallback className="text-xs">
              {row.name
                .split(" ")
                .map((part) => part[0])
                .join("")
                .slice(0, 2)
                .toUpperCase()}
            </AvatarFallback>
          </Avatar>
          <div className="min-w-0">
            <div className="flex items-center gap-2">
              <span className="truncate text-sm font-medium">{row.name}</span>
              <PrincipalBadge kind={row.kind} />
            </div>
            {note ? (
              <Text small muted>
                {note}
              </Text>
            ) : null}
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          {editable ? (
            <>
              <InlineChoice
                value={row.level}
                options={NEW_SERVER_ACCESS_LEVELS.map((level) => ({
                  label: level,
                  description: LEVEL_HELP[level],
                  onSelect: () => onLevelChange?.(row.key, level),
                }))}
              />
              <Button
                type="button"
                variant="tertiary"
                size="sm"
                aria-label={`Remove ${row.name}`}
                onClick={() => onRemove?.(row.key)}
              >
                <Button.LeftIcon>
                  <X className="h-4 w-4" />
                </Button.LeftIcon>
              </Button>
            </>
          ) : (
            <Text small>{row.level}</Text>
          )}
        </div>
      </div>
      {children}
    </div>
  );
}
