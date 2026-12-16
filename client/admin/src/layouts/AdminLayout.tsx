import { useState, type CSSProperties, type JSX } from "react";
import { Outlet } from "@tanstack/react-router";

import { AppSidebar } from "@/components/app-sidebar";
import { SiteHeader } from "@/components/site-header";
import { SidebarInset, SidebarProvider } from "@/components/ui/sidebar";
import { IdleRevocationRunProvider } from "@/pages/api-keys/IdleRevocationRunProvider";

// Stock shadcn writes this cookie on every toggle but leaves the read to the
// application. The value only decides the first mount, so read it once, and
// read it on mount rather than on import so no browser global runs at module
// scope.
function sidebarOpen(): boolean {
  return !document.cookie.split("; ").includes("sidebar_state=false");
}

export function AdminLayout(): JSX.Element {
  const [defaultOpen] = useState(sidebarOpen);

  return (
    // The constraint belongs here rather than in sidebar.tsx: that file is
    // vendored shadcn and stays pristine so the registry can be re-pulled.
    <SidebarProvider
      className="h-svh"
      defaultOpen={defaultOpen}
      style={
        {
          "--sidebar-width": "calc(var(--spacing) * 72)",
          "--header-height": "calc(var(--spacing) * 12)",
        } as CSSProperties
      }
    >
      <AppSidebar />

      {/* A flex item is never narrower than its content by default, so without
          min-w-0 one long name would widen the whole pane past the window. */}
      <SidebarInset className="min-w-0">
        <SiteHeader />
        {/* One link without min-h-0 makes every child below content-sized. */}
        <div className="flex min-h-0 flex-1 flex-col">
          <div className="@container/main flex min-h-0 flex-1 flex-col gap-2">
            <div className="flex min-h-0 flex-1 flex-col gap-4 py-4 md:gap-6 md:py-6">
              {/* Keep end-of-content gestures from overscrolling the outer shell. */}
              <div className="flex min-h-0 flex-1 flex-col overflow-auto overscroll-y-contain px-4 lg:px-6">
                {/* An idle key run on demand outlives a visit to its page. */}
                <IdleRevocationRunProvider>
                  <Outlet />
                </IdleRevocationRunProvider>
              </div>
            </div>
          </div>
        </div>
      </SidebarInset>
    </SidebarProvider>
  );
}
