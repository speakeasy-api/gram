import type { ComponentProps, JSX, MouseEvent } from "react";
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
  useSidebar,
} from "@/components/ui/sidebar";
import { ADMIN_NAV_GROUPS } from "@/lib/adminNav";
import { organizationQuery } from "@/lib/adminQueries";

// The stock toggle is not a Radix trigger, so the closed sheet has nowhere to
// return the keyboard to and drops it on the body. Attached inside the sheet, so
// its cleanup marks the sheet leaving, once the page behind can take focus.
function focusToggleAfterSheet(
  node: HTMLElement | null,
): (() => void) | undefined {
  if (!node) return undefined;
  return () => {
    setTimeout(() => {
      // Still here, or the page it led to has already placed the keyboard.
      if (node.isConnected || document.activeElement !== document.body) return;
      document
        .querySelector<HTMLElement>("[data-slot=sidebar-trigger]")
        ?.focus();
    });
  };
}

export function AppSidebar({
  ...props
}: ComponentProps<typeof Sidebar>): JSX.Element {
  const { pathname } = useLocation();
  const { isMobile, setOpenMobile } = useSidebar();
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

  // On a phone the sidebar is a sheet over the page, and stock shadcn leaves it
  // open across a navigation, hiding the page the operator just chose. Read off
  // the click rather than the address, so choosing the current page closes it
  // too. This is a no-op on desktop, where the sheet is never open.
  const closeSheetOnLink = (event: MouseEvent<HTMLElement>): void => {
    const link = (event.target as HTMLElement).closest("a");
    if (!link || (link.target && link.target !== "_self")) return;
    // These open the link somewhere else and leave this page where it is.
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey)
      return;
    setOpenMobile(false);
  };

  return (
    <Sidebar collapsible="icon" variant="inset" {...props}>
      {isMobile && <span ref={focusToggleAfterSheet} hidden />}
      <SidebarHeader onClick={closeSheetOnLink}>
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

      {/* Taller rows below `md`, where a finger picks them rather than a
          pointer. The badge is placed for the stock row height, so it moves. */}
      <SidebarContent
        onClick={closeSheetOnLink}
        className="max-md:[&_[data-slot=sidebar-menu-badge]]:top-2.5! max-md:[&_[data-slot=sidebar-menu-button]]:h-10"
      >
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
