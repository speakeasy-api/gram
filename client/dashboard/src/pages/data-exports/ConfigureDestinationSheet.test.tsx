import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  ConfigureDestinationSheet,
  type ConfigureDestinationValues,
} from "./ConfigureDestinationSheet";
import type { OtelDataExportDestination } from "./ConfigureExportSheet";

vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: React.ReactNode }) => children,
}));

vi.mock("@/components/ui/Sheet", () => ({
  Sheet: ({ children }: { children: React.ReactNode }) => children,
  SheetContent: ({ children }: { children: React.ReactNode }) => (
    <div>{children}</div>
  ),
  SheetDescription: ({ children }: { children: React.ReactNode }) => (
    <p>{children}</p>
  ),
  SheetFooter: ({ children }: { children: React.ReactNode }) => (
    <footer>{children}</footer>
  ),
  SheetHeader: ({ children }: { children: React.ReactNode }) => (
    <header>{children}</header>
  ),
  SheetTitle: ({ children }: { children: React.ReactNode }) => (
    <h2>{children}</h2>
  ),
}));

const destination = {
  createdAt: new Date(0),
  destinationType: "otel",
  id: "destination-1",
  name: "Clickstack",
  otel: {
    endpointUrl: "https://clickstack.example.com",
    headers: [{ name: "Authorization", hasValue: true }],
  },
  projectId: "project-1",
  sensitiveData: "exclude",
  updatedAt: new Date(0),
} satisfies OtelDataExportDestination;

describe("ConfigureDestinationSheet", () => {
  afterEach(() => {
    cleanup();
  });

  it("prefills and saves an existing destination without exposing stored header values", async () => {
    const onClose = vi.fn<() => void>();
    const onSave =
      vi.fn<(values: ConfigureDestinationValues) => Promise<void>>();
    onSave.mockResolvedValue(undefined);

    render(
      <ConfigureDestinationSheet
        destination={destination}
        saving={false}
        onClose={onClose}
        onSave={onSave}
      />,
    );

    expect(screen.getByDisplayValue("Clickstack")).toBeTruthy();
    expect(
      screen.getByDisplayValue("https://clickstack.example.com"),
    ).toBeTruthy();
    expect(screen.getByDisplayValue("Authorization")).toBeTruthy();
    expect(screen.queryByDisplayValue(/Bearer|token/i)).toBeNull();

    fireEvent.change(screen.getByLabelText("Destination name"), {
      target: { value: "Primary collector" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save destination" }));

    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(1));
    expect(onSave).toHaveBeenCalledWith({
      destinationName: "Primary collector",
      endpointUrl: "https://clickstack.example.com",
      includeSensitiveData: false,
      headers: [
        {
          rowID: "existing-0-Authorization",
          name: "Authorization",
          storedName: "Authorization",
          hasStoredValue: true,
          value: "",
        },
      ],
    });
  });

  it("clears stored header placeholders and requires re-entry when the endpoint URL changes", async () => {
    const onClose = vi.fn<() => void>();
    const onSave =
      vi.fn<(values: ConfigureDestinationValues) => Promise<void>>();
    onSave.mockResolvedValue(undefined);

    render(
      <ConfigureDestinationSheet
        destination={destination}
        saving={false}
        onClose={onClose}
        onSave={onSave}
      />,
    );

    const valueInput = screen.getByLabelText("Header 1 value");
    const saveButton = screen.getByRole("button", { name: "Save destination" });

    expect(valueInput.getAttribute("placeholder")).toBe("••••");
    expect((saveButton as HTMLButtonElement).disabled).toBe(false);

    fireEvent.change(screen.getByLabelText("OTLP endpoint"), {
      target: { value: "https://other.example.com" },
    });

    expect(valueInput.getAttribute("placeholder")).toBe("Header value");
    expect((saveButton as HTMLButtonElement).disabled).toBe(true);

    fireEvent.change(valueInput, {
      target: { value: "Bearer reentered-secret" },
    });

    expect((saveButton as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(saveButton);

    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(1));
    expect(onSave).toHaveBeenCalledWith({
      destinationName: "Clickstack",
      endpointUrl: "https://other.example.com",
      includeSensitiveData: false,
      headers: [
        {
          rowID: "existing-0-Authorization",
          name: "Authorization",
          storedName: null,
          hasStoredValue: false,
          value: "Bearer reentered-secret",
        },
      ],
    });
  });

  it.each([
    "https://clickstack.example.com/",
    "https://CLICKSTACK.EXAMPLE.COM",
  ])(
    "requires header re-entry on any endpoint spelling change (%s)",
    (changedEndpoint) => {
      render(
        <ConfigureDestinationSheet
          destination={destination}
          saving={false}
          onClose={vi.fn<() => void>()}
          onSave={vi.fn<() => Promise<void>>()}
        />,
      );

      const endpointInput = screen.getByLabelText("OTLP endpoint");
      const valueInput = screen.getByLabelText("Header 1 value");
      const saveButton = screen.getByRole("button", {
        name: "Save destination",
      });

      fireEvent.change(endpointInput, {
        target: { value: `  ${destination.otel.endpointUrl}  ` },
      });
      expect(valueInput.getAttribute("placeholder")).toBe("••••");
      expect((saveButton as HTMLButtonElement).disabled).toBe(false);

      fireEvent.change(endpointInput, {
        target: { value: changedEndpoint },
      });
      expect(valueInput.getAttribute("placeholder")).toBe("Header value");
      expect((saveButton as HTMLButtonElement).disabled).toBe(true);
    },
  );
});
