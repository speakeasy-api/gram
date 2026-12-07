import type { Dashboard } from "@gram/client/models/components/dashboard.js";
import type { DashboardFilters } from "@gram/client/models/components/dashboardfilters.js";
import type { PlacementInput } from "@gram/client/models/components/placementinput.js";
import { useAddDashboardWidgetMutation } from "@gram/client/react-query/addDashboardWidget.js";
import { useCreateDashboardMutation } from "@gram/client/react-query/createDashboard.js";
import { invalidateAllDashboard } from "@gram/client/react-query/dashboard.js";
import { invalidateAllDashboards } from "@gram/client/react-query/dashboards.js";
import { useDeleteDashboardMutation } from "@gram/client/react-query/deleteDashboard.js";
import { useDuplicateBuiltInDashboardMutation } from "@gram/client/react-query/duplicateBuiltInDashboard.js";
import { useDuplicateDashboardMutation } from "@gram/client/react-query/duplicateDashboard.js";
import { useRemoveDashboardWidgetMutation } from "@gram/client/react-query/removeDashboardWidget.js";
import { useSaveDashboardFiltersMutation } from "@gram/client/react-query/saveDashboardFilters.js";
import { useSaveDashboardLayoutMutation } from "@gram/client/react-query/saveDashboardLayout.js";
import { useUpdateDashboardMutation } from "@gram/client/react-query/updateDashboard.js";
import { invalidateAllWidget } from "@gram/client/react-query/widget.js";
import { invalidateAllWidgets } from "@gram/client/react-query/widgets.js";
import { useQueryClient } from "@tanstack/react-query";
import type { Details } from "./WidgetDialogs";
import { handleError } from "@/lib/errors";

/**
 * Every write the Explore page makes to dashboards, with the lists refreshed
 * after each and a failure reported where the person can see it. Widgets are
 * refreshed too: each says which dashboards it is on, and duplicating a
 * dashboard copies its widgets.
 */
export function useDashboardMutations(): {
  create: (details: Details, then?: (created: Dashboard) => void) => void;
  update: (id: string, details: Details, then?: () => void) => void;
  /** Replace the layout; the grid autosaves, so there is no follow-up. */
  saveLayout: (id: string, placements: PlacementInput[]) => void;
  /** Store the filters the dashboard opens on, for everyone. */
  saveFilters: (
    id: string,
    filters: DashboardFilters,
    then?: () => void,
  ) => void;
  addWidget: (id: string, widgetId: string, then?: () => void) => void;
  removeWidget: (id: string, placementId: string, then?: () => void) => void;
  duplicate: (id: string, then?: (copy: Dashboard) => void) => void;
  /** Make a project dashboard from a Speakeasy-built one, by its slug. */
  duplicateBuiltIn: (slug: string, then?: (copy: Dashboard) => void) => void;
  remove: (id: string, then?: () => void) => void;
  /** Any write is in flight, a layout save included, so dialogs and menus wait. */
  pending: boolean;
  /** A layout save is in flight. */
  saving: boolean;
} {
  const queryClient = useQueryClient();
  const refresh = async () => {
    await Promise.all([
      invalidateAllDashboards(queryClient),
      invalidateAllDashboard(queryClient),
      invalidateAllWidgets(queryClient),
      invalidateAllWidget(queryClient),
    ]);
  };
  const fail = (action: string) => (error: Error) =>
    handleError(error, { title: `Could not ${action} the dashboard` });

  const createMutation = useCreateDashboardMutation({
    onError: fail("create"),
  });
  const updateMutation = useUpdateDashboardMutation({ onError: fail("save") });
  const layoutMutation = useSaveDashboardLayoutMutation({
    onError: fail("save the layout of"),
  });
  const filtersMutation = useSaveDashboardFiltersMutation({
    // The save stays pending until the dashboard is read back, so a Reset
    // meanwhile cannot return the bar to the filters just replaced.
    onSuccess: () => refresh(),
    onError: fail("save the filters of"),
  });
  const addMutation = useAddDashboardWidgetMutation({
    onError: fail("add the widget to"),
  });
  const removeMutation = useRemoveDashboardWidgetMutation({
    onError: fail("remove the widget from"),
  });
  const duplicateMutation = useDuplicateDashboardMutation({
    onError: fail("duplicate"),
  });
  const duplicateBuiltInMutation = useDuplicateBuiltInDashboardMutation({
    onError: fail("duplicate"),
  });
  const deleteMutation = useDeleteDashboardMutation({
    onError: fail("delete"),
  });

  return {
    create: (details, then) =>
      createMutation.mutate(
        { request: { createDashboardRequestBody: details } },
        {
          onSuccess: (created) => {
            then?.(created);
            void refresh();
          },
        },
      ),
    update: (id, details, then) =>
      updateMutation.mutate(
        { request: { updateDashboardRequestBody: { id, ...details } } },
        {
          onSuccess: () => {
            then?.();
            void refresh();
          },
        },
      ),
    saveLayout: (id, placements) =>
      layoutMutation.mutate(
        { request: { saveDashboardLayoutRequestBody: { id, placements } } },
        // A failed save is reported, and the grid snaps back to what is
        // saved once the refetch answers.
        { onSettled: () => void refresh() },
      ),
    saveFilters: (id, filters, then) =>
      filtersMutation.mutate(
        { request: { saveDashboardFiltersRequestBody: { id, filters } } },
        { onSuccess: () => then?.() },
      ),
    addWidget: (id, widgetId, then) =>
      addMutation.mutate(
        { request: { addDashboardWidgetRequestBody: { id, widgetId } } },
        {
          onSuccess: () => {
            then?.();
            void refresh();
          },
        },
      ),
    removeWidget: (id, placementId, then) =>
      removeMutation.mutate(
        {
          request: { removeDashboardWidgetRequestBody: { id, placementId } },
        },
        {
          onSuccess: () => {
            then?.();
            void refresh();
          },
        },
      ),
    duplicate: (id, then) =>
      duplicateMutation.mutate(
        { request: { duplicateDashboardRequestBody: { id } } },
        {
          onSuccess: (copy) => {
            then?.(copy);
            void refresh();
          },
        },
      ),
    duplicateBuiltIn: (slug, then) =>
      duplicateBuiltInMutation.mutate(
        { request: { duplicateBuiltInDashboardRequestBody: { slug } } },
        {
          onSuccess: (copy) => {
            then?.(copy);
            void refresh();
          },
        },
      ),
    remove: (id, then) =>
      deleteMutation.mutate(
        { request: { id } },
        {
          onSuccess: () => {
            then?.();
            void refresh();
          },
        },
      ),
    pending:
      createMutation.isPending ||
      updateMutation.isPending ||
      filtersMutation.isPending ||
      addMutation.isPending ||
      removeMutation.isPending ||
      duplicateMutation.isPending ||
      duplicateBuiltInMutation.isPending ||
      deleteMutation.isPending ||
      layoutMutation.isPending,
    saving: layoutMutation.isPending,
  };
}
