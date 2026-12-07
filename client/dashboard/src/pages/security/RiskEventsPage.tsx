import { WorkbenchPage } from "@/components/page-templates";
import { useOrganization } from "@/contexts/Auth";
import { orgAdminReadScope } from "@/lib/demo";
import RiskEvents from "./RiskEvents";

export default function RiskEventsPage(): JSX.Element {
  const organization = useOrganization();
  return (
    // The read-only demo views this page with its demo read scope; the
    // suppress actions inside stay on org:admin.
    <WorkbenchPage scope={orgAdminReadScope(organization.slug)}>
      <RiskEvents />
    </WorkbenchPage>
  );
}
