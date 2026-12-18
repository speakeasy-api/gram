import type { OrganizationInvitation } from "@gram/client/models/components/organizationinvitation.js";
import { toast } from "sonner";

export function notifyInviteDelivery(
  result: Pick<OrganizationInvitation, "emailDelivery">,
  address: string,
  resend: boolean,
): void {
  if (
    result.emailDelivery === "suppressed" ||
    result.emailDelivery === "disabled"
  ) {
    toast.info(
      `Invitation ${resend ? "recreated" : "created"} for ${address}, but no email was sent. The invitation remains pending.`,
    );
  } else {
    toast.success(`Invite ${resend ? "resent" : "sent"} to ${address}`);
  }
}
