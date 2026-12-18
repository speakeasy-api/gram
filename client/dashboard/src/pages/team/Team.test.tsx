import { beforeEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { notifyInviteDelivery } from "./inviteDelivery";

vi.mock("sonner", () => ({ toast: { info: vi.fn(), success: vi.fn() } }));

beforeEach(() => vi.clearAllMocks());

describe.each([false, true])(
  "invitation delivery feedback (resend=%s)",
  (resend) => {
    it.each(["suppressed", "disabled"] as const)(
      "does not claim delivery when email is %s",
      (emailDelivery) => {
        notifyInviteDelivery({ emailDelivery }, "invitee@example.com", resend);
        expect(toast.success).not.toHaveBeenCalled();
        expect(toast.info).toHaveBeenCalledWith(
          `Invitation ${resend ? "recreated" : "created"} for invitee@example.com, but no email was sent. The invitation remains pending.`,
        );
      },
    );

    it("confirms a sent email", () => {
      notifyInviteDelivery(
        { emailDelivery: "sent" },
        "invitee@example.com",
        resend,
      );
      expect(toast.info).not.toHaveBeenCalled();
      expect(toast.success).toHaveBeenCalledWith(
        `Invite ${resend ? "resent" : "sent"} to invitee@example.com`,
      );
    });
  },
);
