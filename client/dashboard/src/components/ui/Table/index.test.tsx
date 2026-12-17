import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { type Column, Table } from "@/components/ui/Table";

afterEach(cleanup);

type Row = {
  id: string;
  name: string;
  clickable?: boolean;
  defaultExpanded?: boolean;
};

const columns: Column<Row>[] = [
  {
    key: "name",
    header: "Name",
    render: (row) => row.name,
  },
];

const data: Row[] = [
  { id: "1", name: "Alpha", clickable: true },
  { id: "2", name: "Beta", clickable: false },
];

function rowKey(row: Row): string {
  return row.id;
}

// Grouped tables wrap each group's rows in a <div> inside <tbody>, which React
// reports as invalid nesting (it warns once per process). Accept exactly that
// warning and nothing else.
function expectOnlyGroupNestingWarnings(): () => void {
  const consoleError = vi
    .spyOn(console, "error")
    .mockImplementation(() => undefined);
  return () => {
    for (const [message] of consoleError.mock.calls) {
      expect(String(message)).toMatch(
        /cannot be a child of|cannot contain a nested/,
      );
    }
    consoleError.mockRestore();
  };
}

describe("Table row keyboard accessibility (DNO-758)", () => {
  it("makes clickable rows focusable and activates on Enter and Space", () => {
    const onRowClick = vi.fn<(row: Row) => void>();

    render(
      <Table
        columns={columns}
        data={data}
        rowKey={rowKey}
        onRowClick={onRowClick}
      />,
    );

    const alphaRow = screen.getByText("Alpha").closest("tr");
    expect(alphaRow).not.toBeNull();
    expect(alphaRow!.getAttribute("tabindex")).toBe("0");

    alphaRow!.focus();
    fireEvent.keyDown(alphaRow!, { key: "Enter" });
    expect(onRowClick).toHaveBeenCalledTimes(1);
    expect(onRowClick).toHaveBeenCalledWith(
      expect.objectContaining({ id: "1", name: "Alpha" }),
    );

    fireEvent.keyDown(alphaRow!, { key: " " });
    expect(onRowClick).toHaveBeenCalledTimes(2);
  });

  it("keeps non-clickable rows non-focusable when isRowClickable returns false", () => {
    const onRowClick = vi.fn<(row: Row) => void>();

    render(
      <Table columns={columns}>
        <Table.Header columns={columns} />
        <Table.Body
          columns={columns}
          data={data}
          rowKey={rowKey}
          onRowClick={onRowClick}
          isRowClickable={(row) => row.clickable !== false}
        />
      </Table>,
    );

    const alphaRow = screen.getByText("Alpha").closest("tr");
    const betaRow = screen.getByText("Beta").closest("tr");

    expect(alphaRow!.getAttribute("tabindex")).toBe("0");
    expect(betaRow!.getAttribute("tabindex")).toBeNull();

    fireEvent.keyDown(betaRow!, { key: "Enter" });
    fireEvent.click(betaRow!);
    expect(onRowClick).not.toHaveBeenCalled();

    fireEvent.keyDown(alphaRow!, { key: "Enter" });
    expect(onRowClick).toHaveBeenCalledTimes(1);
  });

  it("does not activate the row when Enter/Space originates from a nested control", () => {
    const onRowClick = vi.fn<(row: Row) => void>();
    const onButtonClick = vi.fn<() => void>();

    const columnsWithAction: Column<Row>[] = [
      {
        key: "name",
        header: "Name",
        render: (row) => (
          <span>
            {row.name}
            <button type="button" onClick={onButtonClick}>
              Edit {row.name}
            </button>
          </span>
        ),
      },
    ];

    render(
      <Table
        columns={columnsWithAction}
        data={[{ id: "1", name: "Alpha" }]}
        rowKey={rowKey}
        onRowClick={onRowClick}
      />,
    );

    const row = screen.getByText("Alpha").closest("tr");
    const button = screen.getByRole("button", { name: "Edit Alpha" });

    button.focus();
    fireEvent.keyDown(button, { key: "Enter" });
    fireEvent.keyDown(button, { key: " " });

    expect(onRowClick).not.toHaveBeenCalled();
    expect(row!.getAttribute("tabindex")).toBe("0");
  });

  it("does not make rows focusable when onRowClick is omitted", () => {
    render(<Table columns={columns} data={data} rowKey={rowKey} />);

    const alphaRow = screen.getByText("Alpha").closest("tr");
    expect(alphaRow!.getAttribute("tabindex")).toBeNull();
  });
});

describe("Table test hooks", () => {
  it("names the table and marks each data row with its rowKey", () => {
    render(
      <Table
        aria-label="Servers"
        data-testid="servers-table"
        columns={columns}
        data={data}
        rowKey={rowKey}
      />,
    );

    const table = screen.getByRole("table", { name: "Servers" });
    expect(table.getAttribute("data-testid")).toBe("servers-table");

    const alphaRow = screen.getByRole("row", { name: "Alpha" });
    expect(alphaRow.getAttribute("data-row-key")).toBe("1");
    expect(table.querySelector('[data-row-key="2"]')).toBe(
      screen.getByRole("row", { name: "Beta" }),
    );
  });

  it("renders a numeric rowKey as a string", () => {
    render(
      <Table
        columns={columns}
        data={data}
        rowKey={(row) => Number(row.id) * 10}
      />,
    );

    expect(
      screen.getByText("Alpha").closest("tr")!.getAttribute("data-row-key"),
    ).toBe("10");
    expect(
      screen.getByText("Beta").closest("tr")!.getAttribute("data-row-key"),
    ).toBe("20");
  });

  it("forwards attributes and marks rows in the children form", () => {
    render(
      <Table columns={columns} aria-label="Servers" data-testid="servers-table">
        <Table.Header columns={columns} />
        <Table.Body columns={columns} data={data} rowKey={rowKey} />
      </Table>,
    );

    const table = screen.getByRole("table", { name: "Servers" });
    expect(table.getAttribute("data-testid")).toBe("servers-table");
    expect(table.querySelector('[data-row-key="1"]')).toBe(
      screen.getByText("Alpha").closest("tr"),
    );
  });

  it("marks expandable rows, not their expanded-content rows, and nests inner tables' rows", () => {
    const inner: Row[] = [{ id: "1", name: "Inner alpha" }];
    render(
      <Table
        aria-label="Outer"
        columns={columns}
        data={[{ id: "1", name: "Alpha", defaultExpanded: true }]}
        rowKey={rowKey}
        renderExpandedContent={() => (
          <Table
            aria-label="Inner"
            columns={columns}
            data={inner}
            rowKey={rowKey}
          />
        )}
      />,
    );

    const outer = screen.getByRole("table", { name: "Outer" });
    const outerRow = screen.getByText("Alpha").closest("tr")!;
    const innerRow = screen.getByText("Inner alpha").closest("tr")!;

    // Both rows carry data-row-key="1": an unscoped query from the outer
    // table matches the nested row too, so scope it to the outer body.
    expect(outer.querySelectorAll('[data-row-key="1"]')).toHaveLength(2);
    expect(outer.querySelector(':scope > tbody > tr[data-row-key="1"]')).toBe(
      outerRow,
    );
    expect(innerRow.getAttribute("data-row-key")).toBe("1");
    // The expanded-content row that holds the inner table has no key.
    expect(outerRow.nextElementSibling?.hasAttribute("data-row-key")).toBe(
      false,
    );
  });

  it("marks grouped rows, where the same key may repeat across groups", () => {
    const checkWarnings = expectOnlyGroupNestingWarnings();
    render(
      <Table
        aria-label="Grouped"
        columns={columns}
        data={[
          { key: "team-a", items: [{ id: "1", name: "Alpha in A" }] },
          { key: "team-b", items: [{ id: "1", name: "Alpha in B" }] },
        ]}
        rowKey={rowKey}
        renderGroupHeader={(group) => <span>{group.key}</span>}
      />,
    );

    const table = screen.getByRole("table", { name: "Grouped" });
    const keyed = table.querySelectorAll('[data-row-key="1"]');
    expect(keyed).toHaveLength(2);
    expect(keyed[0]).toBe(screen.getByText("Alpha in A").closest("tr"));
    expect(keyed[1]).toBe(screen.getByText("Alpha in B").closest("tr"));
    checkWarnings();
  });

  it("leaves data-row-key off when a table opts out", () => {
    const checkWarnings = expectOnlyGroupNestingWarnings();
    const { container } = render(
      <>
        <Table
          columns={columns}
          data={data}
          rowKey={rowKey}
          exposeRowKey={false}
        />
        <Table
          columns={columns}
          data={[{ key: "group", items: data }]}
          rowKey={rowKey}
          exposeRowKey={false}
        />
        <Table
          columns={columns}
          data={data}
          rowKey={rowKey}
          exposeRowKey={false}
          renderExpandedContent={(row) => <span>{row.name} details</span>}
        />
        <Table columns={columns}>
          <Table.Body
            columns={columns}
            data={data}
            rowKey={rowKey}
            exposeRowKey={false}
          />
        </Table>
      </>,
    );

    expect(screen.getAllByText("Alpha")).toHaveLength(4);
    expect(container.querySelector("[data-row-key]")).toBeNull();
    checkWarnings();
  });

  it("computes each row's key once per render", () => {
    const getKey = vi.fn<(row: Row) => string>(rowKey);
    render(<Table columns={columns} data={data} rowKey={getKey} />);
    expect(getKey).toHaveBeenCalledTimes(data.length);

    // An expandable row needs its key in two components: once for React's
    // reconciliation and once for expansion and the DOM marker.
    getKey.mockClear();
    render(
      <Table
        columns={columns}
        data={data}
        rowKey={getKey}
        renderExpandedContent={(row) => <span>{row.name} details</span>}
      />,
    );
    expect(getKey).toHaveBeenCalledTimes(data.length * 2);
  });

  it("lets cellPadding win over a forwarded data-cell-padding, which applies otherwise", () => {
    render(
      <>
        <Table
          aria-label="Forwarded"
          columns={columns}
          data={data}
          rowKey={rowKey}
          data-cell-padding="condensed"
        />
        <Table
          aria-label="Both"
          columns={columns}
          data={data}
          rowKey={rowKey}
          cellPadding="spacious"
          data-cell-padding="condensed"
        />
        <Table
          aria-label="Children form"
          columns={columns}
          data-cell-padding="condensed"
        >
          <Table.Body columns={columns} data={data} rowKey={rowKey} />
        </Table>
      </>,
    );

    const padding = (name: string) =>
      screen.getByRole("table", { name }).getAttribute("data-cell-padding");
    expect(padding("Forwarded")).toBe("condensed");
    expect(padding("Both")).toBe("spacious");
    expect(padding("Children form")).toBe("condensed");
  });

  it("omits a data attribute whose value is null", () => {
    const testId: string | null = null;
    render(
      <Table
        aria-label="Servers"
        columns={columns}
        data={data}
        rowKey={rowKey}
        data-testid={testId}
      />,
    );

    expect(
      screen
        .getByRole("table", { name: "Servers" })
        .hasAttribute("data-testid"),
    ).toBe(false);
  });
});
