import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import type { TriggerInstance } from "@gram/client/models/components/triggerinstance.js";
import { TriggerInstanceStatus$inboundSchema } from "@gram/client/models/components/triggerinstance.js";
import { MemoryRouter } from "react-router";
import { TriggersPanel } from "./Triggers";
import { AssistantTriggersList } from "../assistants/onboarding/AssistantTriggersList";

const mocks = vi.hoisted(() => ({
  update: vi.fn(),
  remove: vi.fn(),
  canWrite: true,
}));
const trigger: TriggerInstance = {
  id: "trigger-test",
  projectId: "project-test",
  name: "Retired schedule",
  definitionSlug: "cron",
  status: TriggerInstanceStatus$inboundSchema.parse("suspended"),
  config: { schedule: "0 9 * * *" },
  targetKind: "assistant",
  targetRef: "assistant-test",
  targetDisplay: "Test assistant",
  createdAt: new Date(),
  updatedAt: new Date(),
};
vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project-test" }),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: (scope: string) => scope !== "project:write" || mocks.canWrite,
  }),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: React.ReactNode }) =>
    mocks.canWrite ? children : null,
}));
vi.mock("@/routes", () => ({
  useRoutes: () => ({
    logs: {
      Link: ({ children }: { children: React.ReactNode }) => (
        <span>{children}</span>
      ),
    },
  }),
}));
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
}));
vi.mock("@gram/client/react-query/triggers.js", () => ({
  useTriggers: () => ({ data: { triggers: [trigger] } }),
  invalidateAllTriggers: vi.fn(),
}));
vi.mock("@gram/client/react-query/trigger.js", () => ({
  invalidateAllTrigger: vi.fn(),
}));
vi.mock("@gram/client/react-query/triggerDefinitions.js", () => ({
  useTriggerDefinitions: () => ({ data: { definitions: [] } }),
}));
vi.mock("@gram/client/react-query/listEnvironments.js", () => ({
  useListEnvironments: () => ({ data: { environments: [] } }),
}));
vi.mock("@gram/client/react-query/createTrigger.js", () => ({
  useCreateTriggerMutation: () => ({ mutateAsync: vi.fn() }),
}));
vi.mock("@gram/client/react-query/updateTrigger.js", () => ({
  useUpdateTriggerMutation: () => ({ mutateAsync: mocks.update }),
}));
vi.mock("@gram/client/react-query/deleteTrigger.js", () => ({
  useDeleteTriggerMutation: () => ({ mutateAsync: mocks.remove }),
}));
vi.mock("@/pages/chatLogs/useChatDetailSheet", () => ({
  useChatDetailSheet: () => ({ openChat: vi.fn(), sheet: null }),
}));
vi.mock("@gram/client/react-query/triggerEvents.js", () => ({
  useTriggerEvents: () => ({ data: { events: [] } }),
}));
afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  mocks.canWrite = true;
  trigger.status = TriggerInstanceStatus$inboundSchema.parse("suspended");
});

it("keeps suspended configuration inspectable and deletion available without editing", () => {
  render(
    <MemoryRouter>
      <TriggersPanel />
    </MemoryRouter>,
  );
  expect(screen.getByText("Suspended")).toBeTruthy();
  fireEvent.click(screen.getByText("Retired schedule"));
  expect(screen.getByText("Suspended Trigger")).toBeTruthy();
  expect(screen.getByText(/cannot be edited or resumed/)).toBeTruthy();
  expect(screen.getByText(/0 9 \* \* \*/)).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Save Changes" })).toBeNull();
  expect(screen.queryByRole("textbox")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Delete" }));
  expect(screen.getByRole("button", { name: "Confirm Delete" })).toBeTruthy();
  expect(mocks.update).not.toHaveBeenCalled();
});

it("labels suspended assistant triggers and preserves traffic inspection", () => {
  render(<AssistantTriggersList triggers={[trigger]} />);
  expect(screen.getByText("Suspended")).toBeTruthy();
  expect(
    screen.getByText(/create a new trigger with fresh credentials/),
  ).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { expanded: false }));
  expect(screen.getByText(/No traffic yet/)).toBeTruthy();
});

it("lets project readers inspect suspended configuration without mutation controls", () => {
  mocks.canWrite = false;
  render(
    <MemoryRouter>
      <TriggersPanel />
    </MemoryRouter>,
  );
  fireEvent.click(screen.getByText("Retired schedule"));
  expect(screen.getByText("Suspended Trigger")).toBeTruthy();
  expect(screen.getByText(/cannot be edited or resumed/)).toBeTruthy();
  expect(screen.getByText(/0 9 \* \* \*/)).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Save Changes" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Delete" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Create Trigger" })).toBeNull();
  expect(screen.queryByRole("textbox")).toBeNull();
  fireEvent.click(screen.getAllByRole("button", { name: "Close" })[0]!);
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(mocks.update).not.toHaveBeenCalled();
  expect(mocks.remove).not.toHaveBeenCalled();
});

it("does not let project readers open the active-trigger edit dialog", () => {
  mocks.canWrite = false;
  trigger.status = TriggerInstanceStatus$inboundSchema.parse("active");
  render(
    <MemoryRouter>
      <TriggersPanel />
    </MemoryRouter>,
  );
  fireEvent.click(screen.getByText("Retired schedule"));
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.queryByRole("button", { name: "Create Trigger" })).toBeNull();
});
