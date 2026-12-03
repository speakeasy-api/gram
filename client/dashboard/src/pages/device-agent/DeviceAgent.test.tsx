import type { ReactNode } from "react";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  demo: false,
  admin: false,
}));

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () =>
    mocks.demo
      ? { id: "org-demo", slug: "acme-demo" }
      : { id: "org-1", slug: "example" },
}));
vi.mock("@/hooks/useRBAC", () => {
  // The read-only demo holds org:demo_admin_read and never org:admin.
  const holds = (scope: string) =>
    mocks.demo ? scope === "org:demo_admin_read" : mocks.admin;
  return {
    useRBAC: () => ({
      can: (check: { scope: string }) => holds(check.scope),
      hasScope: holds,
      isLoading: false,
    }),
  };
});
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
vi.mock("@/components/page-eyebrow", () => ({ PageEyebrow: () => null }));
vi.mock("@/components/page-layout", () => {
  function Page({ children }: { children: ReactNode }) {
    return <div>{children}</div>;
  }
  function Header({ children }: { children?: ReactNode }) {
    return <div>{children}</div>;
  }
  Header.Breadcrumbs = () => null;
  function Body({ children }: { children: ReactNode }) {
    return <main>{children}</main>;
  }
  Page.Header = Header;
  Page.Body = Body;
  return { Page };
});
vi.mock("./ai-scan-targets", () => ({
  AiScanTargetsSection: () => <div>Scan targets library</div>,
}));
vi.mock("./device-agent-configuration", () => ({
  DeviceAgentConfigurationTab: () => <div>Fleet configuration</div>,
}));
vi.mock("./device-agent-devices", () => ({
  DeviceAgentDevicesTab: () => <div>Devices list</div>,
}));
vi.mock("./device-agent-setup", () => ({
  DeviceAgentSetup: () => <div>Setup guide</div>,
}));
vi.mock("@/pages/org/device-integrations/DeviceIntegrations", () => ({
  MdmIntegrationsTab: () => <div>MDM catalog</div>,
}));

import DeviceAgent from "./DeviceAgent";

function show(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/acme/device-agent/*" element={<DeviceAgent />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe("DeviceAgent tabs", () => {
  afterEach(cleanup);
  beforeEach(() => {
    mocks.demo = false;
    mocks.admin = false;
  });

  it("lets demo readers open Scan Targets but not Configuration", () => {
    mocks.demo = true;
    show("/acme/device-agent/scan-targets");
    expect(screen.getByRole("tab", { name: /Scan Targets/ })).toBeTruthy();
    expect(screen.queryByRole("tab", { name: "Configuration" })).toBeNull();
    expect(screen.getByText("Scan targets library")).toBeTruthy();
  });

  it("redirects demo readers from Configuration to Setup", () => {
    mocks.demo = true;
    show("/acme/device-agent/configuration");
    expect(screen.queryByText("Fleet configuration")).toBeNull();
    expect(screen.getByText("Setup guide")).toBeTruthy();
  });

  it("redirects members without admin access from Scan Targets to Setup", () => {
    show("/acme/device-agent/scan-targets");
    expect(screen.queryByRole("tab", { name: /Scan Targets/ })).toBeNull();
    expect(screen.queryByText("Scan targets library")).toBeNull();
    expect(screen.getByText("Setup guide")).toBeTruthy();
  });

  it("shows both admin tabs to organization admins", () => {
    mocks.admin = true;
    show("/acme/device-agent/configuration");
    expect(screen.getByRole("tab", { name: /Scan Targets/ })).toBeTruthy();
    expect(screen.getByText("Fleet configuration")).toBeTruthy();
  });
});
