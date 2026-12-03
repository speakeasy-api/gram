import { PageEyebrow } from "@/components/page-eyebrow";
import { Page } from "@/components/page-layout";
import { RequireScope } from "@/components/require-scope";
import { Heading } from "@/components/ui/Heading";
import React from "react";
import { Outlet } from "react-router";
import { DeviceProfilesTab } from "./device-profiles";

// Route shell for the profiles list, the new profile page and each profile.
export function DeviceProfilesRoot(): React.JSX.Element {
  return <Outlet />;
}

export default function DeviceProfilesPage(): React.JSX.Element {
  return (
    <Page>
      <Page.Header>
        <Page.Header.Breadcrumbs />
      </Page.Header>
      <Page.Body>
        {/* Anyone who can read the organization sees profiles and rules;
            changing them needs org:admin (useCanEditDeviceProfiles). */}
        <RequireScope scope="org:read" level="page">
          <div className="mb-6">
            <PageEyebrow className="mb-2" />
            <Heading variant="h4" className="text-display-sm font-thin">
              Profiles
            </Heading>
          </div>
          <DeviceProfilesTab />
        </RequireScope>
      </Page.Body>
    </Page>
  );
}
