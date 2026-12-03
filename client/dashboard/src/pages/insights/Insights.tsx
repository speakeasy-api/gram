import type { ReactNode } from "react";
import { Outlet } from "react-router";
import { InsightsToolsContent } from "@/components/observe/InsightsTools";
import { Page } from "@/components/page-layout";
import { RequireScope } from "@/components/require-scope";
import { useOrganization } from "@/contexts/Auth";
import { orgAdminReadCheck } from "@/lib/demo";

export function InsightsRoot(): JSX.Element {
  return (
    <ObservePageShell>
      <Outlet />
    </ObservePageShell>
  );
}

function ObservePageShell({
  children,
  substitutions,
}: {
  children: ReactNode;
  substitutions?: Record<string, string | undefined>;
}) {
  return (
    <div className="flex h-full flex-col">
      {/* ^ Wrapper needed to fill page height, allow inner content scrolls. */}
      <Page>
        <Page.Header>
          <Page.Header.Breadcrumbs fullWidth substitutions={substitutions} />
        </Page.Header>
        <Page.Body fullWidth overflowHidden noPadding>
          {children}
        </Page.Body>
      </Page>
    </div>
  );
}

export function InsightsHooksPage(): JSX.Element {
  const organization = useOrganization();
  return (
    <RequireScope check={orgAdminReadCheck(organization)} level="page">
      <InsightsToolsContent />
    </RequireScope>
  );
}
