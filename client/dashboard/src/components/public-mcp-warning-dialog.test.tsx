import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PublicMcpWarningDialog } from "./public-mcp-warning-dialog";

const { useListToolSchemaStaticValues } = vi.hoisted(() => ({
  useListToolSchemaStaticValues: vi.fn(),
}));

vi.mock("@gram/client/react-query/listToolSchemaStaticValues.js", () => ({
  useListToolSchemaStaticValues,
}));

vi.mock("@/contexts/Sdk", () => ({
  useProjectSlugForRequests: () => "test-project",
}));

// moonshine's bundle imports lucide-react/dynamicIconImports which can't be
// resolved in the test environment (no package exports map). Mock the whole
// package so Button renders as a plain <button>.
vi.mock("@/components/ui/Button", () => ({
  Button: ({
    children,
    onClick,
    disabled,
  }: {
    children: React.ReactNode;
    onClick?: () => void;
    disabled?: boolean;
    variant?: string;
  }) => (
    <button onClick={onClick} disabled={disabled}>
      {children}
    </button>
  ),
}));

const defaultProps = {
  isOpen: true,
  onClose: vi.fn(),
  onConfirm: vi.fn(),
  toolsetSlug: "public-server",
  environmentSlug: "production",
  variableNames: ["STRIPE_API_KEY", "DATABASE_URL"],
  serverName: "Weather tools",
};

function makePublicButton(container: HTMLElement): HTMLButtonElement {
  return within(container).getByRole("button", {
    name: "Make public",
  }) as HTMLButtonElement;
}

describe("PublicMcpWarningDialog", () => {
  afterEach(cleanup);

  beforeEach(() => {
    useListToolSchemaStaticValues.mockReturnValue({
      isPending: false,
      isFetching: false,
      isError: false,
      isSuccess: true,
      data: {
        tools: [
          {
            toolUrn: "tools:weather",
            toolName: "get_weather",
            values: [
              {
                schemaPath: "/properties/api_key",
                keyword: "example",
                valueJson: '"example-value"',
              },
              {
                schemaPath: "",
                keyword: "const",
                valueJson: "null",
              },
              {
                schemaPath: "/properties/large_id",
                keyword: "const",
                valueJson: "9007199254740993",
              },
            ],
          },
        ],
      },
      refetch: vi.fn(),
    });
  });

  it("leads with the stored-values risk and lists the stored values", () => {
    render(<PublicMcpWarningDialog {...defaultProps} />);

    expect(
      screen.getByText("Anyone with the URL can use your stored values"),
    ).toBeTruthy();
    expect(
      screen.getByText(
        "Each call runs with the values below, as if you made it.",
      ),
    ).toBeTruthy();
    expect(screen.getByText("STRIPE_API_KEY")).toBeTruthy();
    expect(screen.getByText("DATABASE_URL")).toBeTruthy();
    expect(
      screen.getByText("Anyone with the URL can read these."),
    ).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /get_weather/ }));
    expect(screen.getByText("example")).toBeTruthy();
    expect(screen.getByText("/properties/api_key")).toBeTruthy();
    expect(screen.getByText('"example-value"')).toBeTruthy();
    expect(screen.getByText("(root)")).toBeTruthy();
    expect(screen.getByText("null")).toBeTruthy();
    expect(screen.getByText("9007199254740993")).toBeTruthy();

    expect(useListToolSchemaStaticValues).toHaveBeenCalledWith(
      { slug: "public-server", gramProject: "test-project" },
      undefined,
      expect.objectContaining({
        enabled: true,
        retry: false,
        throwOnError: false,
      }),
    );

    const link = screen.getByRole("link", {
      name: /Review in "Default Environment"/,
    });
    expect(link.getAttribute("href")).toBe("/environments/production");
    expect(link.getAttribute("target")).toBe("_blank");
  });

  describe("when the tool schemas have no static values", () => {
    beforeEach(() => {
      useListToolSchemaStaticValues.mockReturnValue({
        isPending: false,
        isFetching: false,
        isError: false,
        isSuccess: true,
        data: { tools: [] },
        refetch: vi.fn(),
      });
    });

    it("leaves the section out of the stored-values dialog", () => {
      render(<PublicMcpWarningDialog {...defaultProps} />);

      expect(screen.getByText("STRIPE_API_KEY")).toBeTruthy();
      expect(screen.queryByText("Tool schema static values")).toBeNull();
      expect(screen.queryByText("No hardcoded values found.")).toBeNull();
      expect(
        screen.queryByText("Anyone with the URL can read these."),
      ).toBeNull();
    });

    it("says so in the one-click dialog", () => {
      render(<PublicMcpWarningDialog {...defaultProps} variableNames={[]} />);

      expect(screen.getByText("Tool schema static values")).toBeTruthy();
      expect(screen.getByText("No hardcoded values found.")).toBeTruthy();
    });
  });

  it("requires typing the server name when stored values are used", () => {
    const onConfirm = vi.fn();
    const view = render(
      <PublicMcpWarningDialog
        {...defaultProps}
        onConfirm={() => void onConfirm()}
      />,
    );
    const dialog = view.baseElement;

    expect(makePublicButton(dialog).disabled).toBe(true);
    fireEvent.click(makePublicButton(dialog));
    expect(onConfirm).not.toHaveBeenCalled();

    fireEvent.change(within(dialog).getByLabelText(/type the server name/i), {
      target: { value: "  Weather tools " },
    });
    expect(makePublicButton(dialog).disabled).toBe(false);
    fireEvent.click(makePublicButton(dialog));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("keeps Make public off when the typed name is wrong", () => {
    const view = render(<PublicMcpWarningDialog {...defaultProps} />);
    const dialog = view.baseElement;

    fireEvent.change(within(dialog).getByLabelText(/type the server name/i), {
      target: { value: "weather tools" },
    });
    expect(makePublicButton(dialog).disabled).toBe(true);
  });

  it("makes public in one click when no stored values are used", () => {
    const onConfirm = vi.fn();
    const view = render(
      <PublicMcpWarningDialog
        {...defaultProps}
        variableNames={[]}
        onConfirm={() => void onConfirm()}
      />,
    );
    const dialog = view.baseElement;

    expect(
      within(dialog).getByText("Review public server values"),
    ).toBeTruthy();
    expect(within(dialog).getByText(/We recommend you review/)).toBeTruthy();
    expect(within(dialog).queryByLabelText(/type the server name/i)).toBeNull();
    fireEvent.click(makePublicButton(dialog));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("blocks publishing until static values load", () => {
    useListToolSchemaStaticValues.mockReturnValue({
      isPending: true,
      isFetching: true,
      isError: false,
      isSuccess: false,
      data: undefined,
      refetch: vi.fn(),
    });

    render(<PublicMcpWarningDialog {...defaultProps} />);

    expect(screen.getByText("Tool schema static values")).toBeTruthy();
    expect(screen.getByText("Loading tool schema values...")).toBeTruthy();
    expect(
      (screen.getByRole("button", { name: "Make public" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
  });

  it("fires onClose when Cancel is clicked", () => {
    const onClose = vi.fn();
    render(
      <PublicMcpWarningDialog
        {...defaultProps}
        onClose={() => void onClose()}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
