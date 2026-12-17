import { Alert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { Input } from "@/components/ui/Input";
import { Label } from "@/components/ui/Label";
import {
  Sheet,
  SheetContent,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/Sheet";
import { Stack } from "@/components/ui/Stack";
import { Text } from "@/components/ui/Text";
import { useOrgRoutes } from "@/routes";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { useCreateOrgEncryptionGcpKeyMutation } from "@gram/client/react-query/createOrgEncryptionGcpKey";
import { invalidateAllOrgEncryptionKeys } from "@gram/client/react-query/orgEncryptionKeys";
import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useState } from "react";
import { toast } from "sonner";
import { CredentialSelect } from "../CredentialSelect";
import { providerSlug } from "../providers";

// CreateDataEncryptionKeySheet registers a symmetric key that already exists
// in the customer's Cloud KMS. Speakeasy never creates or holds the key
// material, and registering a key does not start using it.
export function CreateDataEncryptionKeySheet({
  open,
  onOpenChange,
  isCurrentOrganization,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  isCurrentOrganization: () => boolean;
}): JSX.Element {
  const orgRoutes = useOrgRoutes();
  const queryClient = useQueryClient();

  const nameId = useId();
  const resourceNameId = useId();
  const resourceHintId = useId();
  const [name, setName] = useState("");
  const [credentialId, setCredentialId] = useState("");
  const [resourceName, setResourceName] = useState("");

  const createMutation = useCreateOrgEncryptionGcpKeyMutation({
    onSuccess: async (created) => {
      if (!isCurrentOrganization()) return;
      await invalidateAllOrgEncryptionKeys(queryClient);
      if (!isCurrentOrganization()) return;
      toast.success("Data encryption key registered");
      onOpenChange(false);
      orgRoutes.dataEncryption.keyDetail.goTo(
        providerSlug(created.provider),
        created.id,
      );
    },
    onError: (error) => {
      if (!isCurrentOrganization()) return;
      console.error("Create data encryption key failed", error);
    },
  });

  const submitting = createMutation.isPending;
  // A bad request carries the server's explanation of what is wrong with the
  // form, such as a resource name with a version; anything else is generic.
  const submitError = createMutation.error
    ? createMutation.error instanceof GramError &&
      createMutation.error.statusCode === 400 &&
      createMutation.error.message
      ? createMutation.error.message
      : "The key could not be registered. Try again."
    : null;
  const { reset: resetCreateMutation } = createMutation;

  // Reset transient state whenever the sheet is reopened so a prior draft never
  // leaks into a new registration.
  useEffect(() => {
    if (!open) return;
    setName("");
    setCredentialId("");
    setResourceName("");
    resetCreateMutation();
  }, [open, resetCreateMutation]);

  const submittable =
    name.trim().length > 0 &&
    credentialId.length > 0 &&
    resourceName.trim().length > 0;

  const handleSubmit = () => {
    if (!submittable || submitting) return;
    createMutation.mutate({
      security: { sessionHeaderGramSession: "" },
      request: {
        createOrgEncryptionGcpKeyForm: {
          name: name.trim(),
          externalCredentialId: credentialId,
          resourceName: resourceName.trim(),
        },
      },
    });
  };

  return (
    <Sheet
      open={open}
      // A registration in flight would otherwise finish against a sheet the
      // admin has dismissed and reopened for another key.
      onOpenChange={(next) => {
        if (!next && submitting) return;
        onOpenChange(next);
      }}
    >
      <SheetContent
        side="right"
        className="flex w-[560px] flex-col sm:max-w-[560px]"
      >
        <SheetHeader className="px-6 pt-6 pb-0">
          <SheetTitle className="text-lg font-semibold">
            New data encryption key
          </SheetTitle>
        </SheetHeader>

        <div className="flex-1 space-y-6 overflow-y-auto px-6 py-6">
          <Stack gap={4}>
            <Stack gap={2}>
              <Label htmlFor={nameId} className="text-muted-foreground text-xs">
                Name
              </Label>
              <Input
                id={nameId}
                value={name}
                onChange={setName}
                placeholder="Production data key"
              />
            </Stack>

            <CredentialSelect value={credentialId} onChange={setCredentialId} />

            <Stack gap={2}>
              <Label
                htmlFor={resourceNameId}
                className="text-muted-foreground text-xs"
              >
                Resource name
              </Label>
              <Input
                id={resourceNameId}
                aria-describedby={resourceHintId}
                value={resourceName}
                onChange={setResourceName}
                placeholder="projects/p/locations/l/keyRings/r/cryptoKeys/k"
              />
              <Text id={resourceHintId} small muted>
                A Google Cloud KMS key with the Symmetric encrypt/decrypt
                purpose, without a version: Speakeasy always encrypts with the
                key's primary version. The credential's service account needs
                the roles/cloudkms.cryptoKeyEncrypterDecrypter role on it.
              </Text>
            </Stack>
          </Stack>

          {submitError && (
            <Alert variant="error" dismissible={false}>
              {submitError}
            </Alert>
          )}
        </div>

        <SheetFooter className="flex-row items-center justify-end gap-2 border-t px-6 py-4">
          <Button
            variant="secondary"
            disabled={submitting}
            onClick={() => onOpenChange(false)}
          >
            <Button.Text>Cancel</Button.Text>
          </Button>
          <Button
            variant="primary"
            disabled={!submittable || submitting}
            onClick={handleSubmit}
          >
            <Button.Text>
              {submitting ? "Registering…" : "Register"}
            </Button.Text>
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
