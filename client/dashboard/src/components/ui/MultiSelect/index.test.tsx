import { render, screen, fireEvent, cleanup } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

// moonshine's bundle imports lucide-react/dynamicIconImports which can't be
// resolved in the test environment. Mock it so the local Button renders plainly.
vi.mock("@/components/ui/Icon", () => ({
  Icon: ({ name }: { name: string }) => <span>{name}</span>,
}));

import { MultiSelect } from "@/components/ui/MultiSelect";
import { MemberFacepile } from "@/components/member-facepile";

vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: () => true,
    hasAnyScope: () => true,
    hasAllScopes: () => true,
    isLoading: false,
    grants: [],
    error: null,
  }),
}));

// This vitest project does not enable `globals`, so RTL's automatic cleanup is
// not registered. Without this, mounted popovers accumulate across tests.
afterEach(cleanup);

const EMAILS = [
  "alex@speakeasyapi.dev",
  "alec@speakeasyapi.dev",
  "alice@speakeasyapi.dev",
  "bob@speakeasyapi.dev",
  "carol@speakeasyapi.dev",
];

function openEmailSelect() {
  const onValueChange = vi.fn();
  render(
    <MultiSelect
      options={EMAILS.map((e) => ({ label: e, value: e }))}
      onValueChange={() => void onValueChange()}
      placeholder="Filter by user email"
      hideSelectAll
      singleLine
    />,
  );
  fireEvent.click(screen.getByText("Filter by user email"));
  const input = screen.getByPlaceholderText("Search options...");
  return { onValueChange, input };
}

// Footer actions ("Close"/"Clear") are also role="option"; exclude them so we
// assert on the actual data rows the user is filtering.
const FOOTER_ACTIONS = new Set(["Close", "Clear"]);

// Options that cmdk has filtered out are marked aria-hidden; the visible set is
// what the user actually sees in the dropdown.
function visibleOptionLabels(): string[] {
  return screen
    .queryAllByRole("option")
    .filter((el) => el.getAttribute("aria-hidden") !== "true")
    .map((el) => el.textContent?.trim() ?? "")
    .filter((label) => !FOOTER_ACTIONS.has(label));
}

function type(input: HTMLElement, value: string) {
  fireEvent.change(input, { target: { value } });
}

describe("MultiSelect search filtering (AIS-84)", () => {
  it("shows exactly the substring matches as the query narrows", () => {
    const { input } = openEmailSelect();

    type(input, "al");
    expect(visibleOptionLabels()).toEqual([
      "alex@speakeasyapi.dev",
      "alec@speakeasyapi.dev",
      "alice@speakeasyapi.dev",
    ]);

    type(input, "ale");
    expect(visibleOptionLabels()).toEqual([
      "alex@speakeasyapi.dev",
      "alec@speakeasyapi.dev",
    ]);

    type(input, "alex");
    expect(visibleOptionLabels()).toEqual(["alex@speakeasyapi.dev"]);
  });

  it("restores broader results when characters are deleted", () => {
    const { input } = openEmailSelect();

    type(input, "alex");
    type(input, "ale");

    const labels = visibleOptionLabels();
    expect(labels).toContain("alex@speakeasyapi.dev");
    expect(labels).toContain("alec@speakeasyapi.dev");
    expect(labels).not.toContain("alice@speakeasyapi.dev"); // "ale" not in "alice"
  });

  it("keeps footer actions available while searching (cmdk filtering disabled)", () => {
    // Regression guard: previously cmdk's own filter ran on top of our filter
    // and removed every item that did not match the query — including the
    // always-present "Close" action. With shouldFilter disabled, our list is
    // the single source of truth and the footer stays put.
    const { input } = openEmailSelect();

    type(input, "alex");

    expect(visibleOptionLabels()).toContain("alex@speakeasyapi.dev");
    expect(screen.getByText("Close")).toBeTruthy();
  });

  it("shows the empty state only for a genuine non-match", () => {
    const { input } = openEmailSelect();

    type(input, "alex");
    expect(screen.queryByText("No results found.")).toBeNull();

    type(input, "zzz");
    expect(visibleOptionLabels()).toEqual([]);
    expect(screen.getByText("No results found.")).toBeTruthy();
  });
});

describe("MultiSelect option descriptions", () => {
  it("renders secondary descriptions under option labels", () => {
    render(
      <MultiSelect
        options={[
          {
            value: "manual",
            label: "Manual",
            description: "Added in Speakeasy by someone on your team.",
          },
          {
            value: "captured",
            label: "Captured",
            description:
              "Automatically recorded when an agent in your organization used the skill.",
          },
        ]}
        onValueChange={() => undefined}
        placeholder="Filter by source"
        hideSelectAll
        singleLine
      />,
    );

    fireEvent.click(screen.getByText("Filter by source"));

    expect(
      screen.getByText("Added in Speakeasy by someone on your team."),
    ).toBeTruthy();
    expect(
      screen.getByText(
        "Automatically recorded when an agent in your organization used the skill.",
      ),
    ).toBeTruthy();
  });

  it("matches options by description text while searching", () => {
    render(
      <MultiSelect
        options={[
          {
            value: "manual",
            label: "Manual",
            description: "Added in Speakeasy by someone on your team.",
          },
          {
            value: "captured",
            label: "Captured",
            description:
              "Automatically recorded when an agent in your organization used the skill.",
          },
        ]}
        onValueChange={() => undefined}
        placeholder="Filter by source"
        hideSelectAll
        singleLine
      />,
    );

    fireEvent.click(screen.getByText("Filter by source"));
    const input = screen.getByPlaceholderText("Search options...");
    type(input, "automatically recorded");

    const labels = visibleOptionLabels();
    expect(labels.some((label) => label.includes("Captured"))).toBe(true);
    expect(labels.some((label) => label.includes("Manual"))).toBe(false);
  });
});

describe("MultiSelect disabled selected options", () => {
  it("allows a selected disabled option to be removed", () => {
    const onValueChange = vi.fn<(values: string[]) => void>();
    render(
      <MultiSelect
        options={[
          {
            heading: "Legacy assignments",
            options: [
              {
                label: "Legacy assignment",
                value: "legacy",
                disabled: true,
              },
            ],
          },
        ]}
        defaultValue={["legacy"]}
        onValueChange={onValueChange}
      />,
    );

    fireEvent.click(
      screen.getByRole("button", {
        name: "Remove Legacy assignment from selection",
      }),
    );

    expect(onValueChange).toHaveBeenCalledWith([]);
  });

  it("keeps a locked option on clear and gives it no remove button", () => {
    const onValueChange = vi.fn<(values: string[]) => void>();
    render(
      <MultiSelect
        options={[
          { label: "Owner", value: "owner", disabled: true, locked: true },
          { label: "Other", value: "other" },
        ]}
        defaultValue={["owner", "other"]}
        onValueChange={onValueChange}
      />,
    );

    expect(
      screen.queryByRole("button", { name: "Remove Owner from selection" }),
    ).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: "Clear all 2 selected options" }),
    );
    expect(onValueChange).toHaveBeenCalledWith(["owner"]);
  });

  it("hides clear all when only locked options are selected", () => {
    render(
      <MultiSelect
        options={[{ label: "Owner", value: "owner", locked: true }]}
        defaultValue={["owner"]}
        onValueChange={() => undefined}
      />,
    );
    expect(screen.queryByRole("button", { name: /Clear all/ })).toBeNull();
  });

  it("removes nested actions from keyboard navigation", () => {
    render(
      <MultiSelect
        options={[{ label: "Selected", value: "selected" }]}
        defaultValue={["selected"]}
        onValueChange={() => undefined}
        disabled
      />,
    );

    expect(screen.getByRole("combobox").hasAttribute("inert")).toBe(true);
    expect(
      (
        screen.getByRole("button", {
          name: "Remove Selected from selection",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
    expect(
      (
        screen.getByRole("button", {
          name: "Clear all 1 selected options",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
  });

  it("does not toggle the options list when removing a selection by keyboard", () => {
    const onValueChange = vi.fn<(values: string[]) => void>();
    render(
      <MultiSelect
        options={[{ label: "Selected", value: "selected" }]}
        defaultValue={["selected"]}
        onValueChange={onValueChange}
      />,
    );

    const removeButton = screen.getByRole("button", {
      name: "Remove Selected from selection",
    });
    fireEvent.keyDown(removeButton, { key: "Enter" });
    fireEvent.click(removeButton);

    expect(onValueChange).toHaveBeenCalledWith([]);
    expect(screen.queryByRole("listbox")).toBeNull();
  });

  it("does not toggle the options list when clearing selections by keyboard", () => {
    const onValueChange = vi.fn<(values: string[]) => void>();
    render(
      <MultiSelect
        options={[{ label: "Selected", value: "selected" }]}
        defaultValue={["selected"]}
        onValueChange={onValueChange}
      />,
    );

    const clearButton = screen.getByRole("button", {
      name: "Clear all 1 selected options",
    });
    fireEvent.keyDown(clearButton, { key: " " });
    fireEvent.click(clearButton);

    expect(onValueChange).toHaveBeenCalledWith([]);
    expect(screen.queryByRole("listbox")).toBeNull();
  });

  it("keeps visually muted options selectable", () => {
    const onValueChange = vi.fn<(values: string[]) => void>();
    render(
      <MultiSelect
        options={[
          { label: "Everyone", value: "*" },
          {
            label: "Engineering",
            value: "role:engineering",
            className: "opacity-60",
          },
        ]}
        defaultValue={["*"]}
        onValueChange={onValueChange}
      />,
    );

    fireEvent.click(screen.getByRole("combobox"));
    const engineering = screen.getByRole("option", { name: /Engineering/ });
    expect(engineering.className).toContain("opacity-60");

    fireEvent.click(engineering);
    expect(onValueChange).toHaveBeenCalledWith(["*", "role:engineering"]);
  });
});

describe("MultiSelect collapsed selections", () => {
  it("retains collapsed values when removing extra visible badges", () => {
    const onValueChange = vi.fn<(values: string[]) => void>();
    render(
      <MultiSelect
        options={[
          { label: "Collapsed one", value: "collapsed-1" },
          { label: "Visible one", value: "visible-1" },
          { label: "Visible two", value: "visible-2" },
          { label: "Visible three", value: "visible-3" },
          { label: "Visible four", value: "visible-4" },
          { label: "Visible five", value: "visible-5" },
          { label: "Collapsed two", value: "collapsed-2" },
        ]}
        defaultValue={[
          "collapsed-1",
          "visible-1",
          "visible-2",
          "visible-3",
          "visible-4",
          "visible-5",
          "collapsed-2",
        ]}
        onValueChange={onValueChange}
        maxCount={3}
        collapseSelectedValues={(values) => ({
          values: values.filter((value) => value.startsWith("collapsed")),
          summary: <span>Collapsed members</span>,
        })}
      />,
    );

    fireEvent.click(
      screen.getByRole("button", {
        name: "Remove 2 extra selected options",
      }),
    );

    expect(onValueChange).toHaveBeenCalledWith([
      "collapsed-1",
      "visible-1",
      "visible-2",
      "visible-3",
      "collapsed-2",
    ]);
  });

  it("uses a controlled selection immediately", () => {
    const { rerender } = render(
      <MultiSelect
        options={[
          { label: "Everyone", value: "*" },
          { label: "Engineering", value: "role:engineering" },
        ]}
        value={["*"]}
        onValueChange={() => undefined}
      />,
    );

    expect(screen.getByText("Everyone")).toBeTruthy();

    rerender(
      <MultiSelect
        options={[
          { label: "Everyone", value: "*" },
          { label: "Engineering", value: "role:engineering" },
        ]}
        value={["role:engineering"]}
        onValueChange={() => undefined}
      />,
    );

    expect(screen.getByText("Engineering")).toBeTruthy();
    expect(screen.queryByText("Everyone")).toBeNull();
  });

  it("opens a custom summary without opening the options list", () => {
    render(
      // The facepile's roster links each member to their identity page.
      <MemoryRouter>
        <MultiSelect
          options={[{ label: "Selected", value: "selected" }]}
          defaultValue={["selected"]}
          onValueChange={() => undefined}
          collapseSelectedValues={(values) => ({
            values,
            summary: (
              <MemberFacepile
                members={[
                  {
                    id: "member-1",
                    name: "Test Member",
                    email: "member@example.test",
                  },
                ]}
                renderTrigger={({ label, onClick, onKeyDown }) => (
                  <span
                    role="button"
                    tabIndex={0}
                    aria-label={`Show ${label}`}
                    onClick={onClick}
                    onKeyDown={onKeyDown}
                  >
                    {label}
                  </span>
                )}
              />
            ),
          })}
        />
      </MemoryRouter>,
    );

    fireEvent.keyDown(screen.getByRole("button", { name: "Show 1 member" }), {
      key: "Enter",
    });

    expect(screen.getByText("member@example.test")).toBeTruthy();
    expect(screen.queryByRole("listbox")).toBeNull();
  });
});

describe("MultiSelect group icons", () => {
  it("renders an icon beside a group heading", () => {
    const GroupIcon = ({ className }: { className?: string }) => (
      <span data-testid="group-icon" className={className} />
    );
    render(
      <MultiSelect
        options={[
          {
            heading: "Directory groups",
            icon: GroupIcon,
            options: [{ label: "Engineering", value: "engineering" }],
          },
        ]}
        onValueChange={() => undefined}
      />,
    );

    fireEvent.click(screen.getByText("Select options"));

    expect(screen.getByTestId("group-icon")).toBeTruthy();
  });
});

describe("MultiSelect creatable values", () => {
  function openCreatable(caseSensitiveCreate: boolean) {
    const onValueChange = vi.fn<(value: string[]) => void>();
    render(
      <MultiSelect
        options={[{ label: "read", value: "read" }]}
        onValueChange={onValueChange}
        placeholder="Pick values"
        creatable
        caseSensitiveCreate={caseSensitiveCreate}
        hideSelectAll
      />,
    );
    fireEvent.click(screen.getByText("Pick values"));
    fireEvent.change(screen.getByPlaceholderText("Search options..."), {
      target: { value: "Read" },
    });
    return onValueChange;
  }

  it("treats a value differing only by case as existing by default", () => {
    openCreatable(false);

    expect(screen.queryByRole("option", { name: /Create new option/ })).toBe(
      null,
    );
  });

  it("creates a value differing only by case when case-sensitive", () => {
    const onValueChange = openCreatable(true);

    fireEvent.click(screen.getByRole("option", { name: /Create new option/ }));

    expect(onValueChange).toHaveBeenCalledWith(["Read"]);
  });
});

describe("MultiSelect single selection", () => {
  function openSingle(value: string[]) {
    const onValueChange = vi.fn<(value: string[]) => void>();
    render(
      <MultiSelect
        options={[
          { label: "Admin", value: "admin" },
          { label: "Member", value: "member" },
        ]}
        value={value}
        onValueChange={onValueChange}
        placeholder="Pick one"
        single
        searchable
        creatable
      />,
    );
    fireEvent.click(screen.getByRole("combobox"));
    return onValueChange;
  }

  it("replaces the current value and offers no Select all", () => {
    const onValueChange = openSingle(["admin"]);

    expect(screen.queryByRole("option", { name: /Select all/ })).toBe(null);
    fireEvent.click(screen.getByRole("option", { name: /Member/ }));

    expect(onValueChange).toHaveBeenCalledWith(["member"]);
  });

  it("clears the value when the selected option is chosen again", () => {
    const onValueChange = openSingle(["admin"]);

    fireEvent.click(screen.getByRole("option", { name: /Admin/ }));

    expect(onValueChange).toHaveBeenCalledWith([]);
  });

  it("replaces the current value with a created one", () => {
    const onValueChange = openSingle(["admin"]);
    fireEvent.change(screen.getByPlaceholderText("Search options..."), {
      target: { value: "sam@example.com" },
    });

    fireEvent.click(screen.getByRole("option", { name: /Create new option/ }));

    expect(onValueChange).toHaveBeenCalledWith(["sam@example.com"]);
  });
});
