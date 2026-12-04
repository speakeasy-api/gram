import type { ComponentProps, JSX } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link, useLocation, useMatchRoute } from "@tanstack/react-router";

import { DemoOrganizationNavItem } from "@/components/demo-organization-nav-item";
import { NavUser } from "@/components/nav-user";
import { RecordNav } from "@/components/record-nav";
import { SpeakeasyMark } from "@/components/speakeasy-mark";
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
} from "@/components/ui/sidebar";
import { ADMIN_NAV_GROUPS } from "@/lib/adminNav";
import { organizationQuery } from "@/lib/adminQueries";

export function AppSidebar({
  ...props
}: ComponentProps<typeof Sidebar>): JSX.Element {
  const { pathname } = useLocation();
  const matchRoute = useMatchRoute();
  const record = matchRoute({ to: "/organizations/$idOrSlug", fuzzy: true });
  const idOrSlug = record ? record.idOrSlug : "";

  // The same query the record layout reads, so it costs no second request and
  // the two cannot disagree about which record this is. The sidebar has to ask:
  // a contextual nav over a record that never arrived leaves the operator a
  // back link and nothing else. `RecordLayout` branches on this same `data`, so
  // a record held through a failed refetch keeps its nav as well as its views.
  const { data: org } = useQuery({
    ...organizationQuery(idOrSlug),
    enabled: !!idOrSlug,
  });

  const renderNavItem = (
    item: (typeof ADMIN_NAV_GROUPS)[number]["items"][number],
  ): JSX.Element => {
    const { to, label, icon: Icon } = item;
    const activePrefix = "activePrefix" in item ? item.activePrefix : to;
    return (
      <SidebarMenuItem key={to}>
        <SidebarMenuButton
          asChild
          isActive={pathname.startsWith(activePrefix)}
          tooltip={label}
        >
          <Link to={to}>
            <Icon />
            <span>{label}</span>
          </Link>
        </SidebarMenuButton>
      </SidebarMenuItem>
    );
  };

  return (
    <Sidebar collapsible="icon" variant="inset" {...props}>
      <SidebarHeader>
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton
              asChild
              className="data-[slot=sidebar-menu-button]:!p-1.5"
            >
              <Link to="/">
                <SpeakeasyMark className="!size-5 group-data-[collapsible=icon]:!size-4" />
                <span className="text-base font-semibold">
                  AI Control Plane Admin
                </span>
              </Link>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>

      <SidebarContent>
        {org ? (
          <RecordNav idOrSlug={idOrSlug} org={org} />
        ) : (
          ADMIN_NAV_GROUPS.map(({ label: groupLabel, items }) => (
            <SidebarGroup key={groupLabel}>
              <SidebarGroupLabel>{groupLabel}</SidebarGroupLabel>
              <SidebarGroupContent>
                <SidebarMenu>
                  {items
                    .filter((item) => !("afterDemoOrganization" in item))
                    .map(renderNavItem)}
                  {groupLabel === "Platform Management" && (
                    <DemoOrganizationNavItem />
                  )}
                  {items
                    .filter((item) => "afterDemoOrganization" in item)
                    .map(renderNavItem)}
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>
          ))
        )}
      </SidebarContent>

      <SidebarFooter>
        <NavUser />
      </SidebarFooter>
    </Sidebar>
  );
}
