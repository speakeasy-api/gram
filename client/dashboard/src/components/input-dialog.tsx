import { Stack } from "@/components/ui/Stack";
import { useState } from "react";
import { toast } from "sonner";
import { Button } from "./ui/Button";
import { Dialog } from "./ui/Dialog";
import { Input } from "./ui/Input";
import { Label } from "@/components/ui/Label";
import { ImageUpload } from "./upload";

type InputProps =
  | {
      type?: "text";
      label: string;
      placeholder: string;
      value: string;
      onChange: (value: string) => void;
      validate?: (value: string) => string | boolean;
      onSubmit?: (value: string) => void;
      optional?: boolean;
      disabled?: boolean;
      lines?: number;
      hint?: string | ((value: string) => React.ReactNode);
    }
  | {
      type: "image";
      label: string;
      value: string;
      onChange: (assetId: string) => void;
      onSubmit?: (assetId: string) => void;
      optional?: boolean;
      hint?: string | ((value: string) => React.ReactNode);
    };

export function InputDialog({
  open,
  onOpenChange,
  onSubmit,
  title,
  description,
  inputs,
  submitButtonText = "Submit",
  cancelButtonText = "Cancel",
  submitDisabled = false,
  children,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onSubmit?: () => void | Promise<void>;
  title: string;
  inputs: InputProps[] | InputProps;
  description?: string;
  submitButtonText?: string;
  cancelButtonText?: string;
  /** Holds submit for a reason outside the inputs, such as a section below them. */
  submitDisabled?: boolean;
  /** Shown below the inputs; a function is told while submit is pending. */
  children?: React.ReactNode | ((pending: boolean) => React.ReactNode);
}): JSX.Element {
  const inputsArray = Array.isArray(inputs) ? inputs : [inputs];
  inputsArray.sort((a, b) => (a.optional ? 1 : b.optional ? -1 : 0));
  const [pending, setPending] = useState(false);

  const submit = async () => {
    if (pending || submitDisabled) return;
    inputsArray.forEach((input) => {
      if (!input.optional || input.value !== "") {
        input.onSubmit?.(input.value);
      }
    });
    try {
      setPending(true);
      await onSubmit?.();
      onOpenChange(false);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Something went wrong");
    } finally {
      setPending(false);
    }
  };

  const formValid =
    inputsArray.every((input) => {
      if (input.optional) {
        return true;
      }
      if (input.type === "image") {
        return input.value !== "";
      }
      return input.validate?.(input.value) ?? true;
    }) && inputsArray.some((input) => input.value !== "");

  return (
    <Dialog
      open={open}
      onOpenChange={(v) => {
        if (!pending) onOpenChange(v);
      }}
    >
      <Dialog.Content>
        <Dialog.Header>
          <Dialog.Title>{title}</Dialog.Title>
          {description && (
            <Dialog.Description>{description}</Dialog.Description>
          )}
        </Dialog.Header>
        <Stack gap={6} className="my-4">
          {inputsArray.map((input) => (
            <Stack key={input.label} gap={2}>
              <Label>
                {input.label}
                {input.optional && (
                  <span className="text-muted-foreground">(optional)</span>
                )}
              </Label>
              {input.type !== "image" && (
                <Input
                  placeholder={input.placeholder}
                  value={input.value}
                  onChange={input.onChange}
                  onEnter={() => void submit()}
                  disabled={input.disabled || pending}
                  validate={input.validate}
                  lines={input.lines}
                />
              )}
              {input.type === "image" && (
                <ImageUpload
                  onUpload={(asset) => input.onChange(asset.id)}
                  existingAssetId={input.value}
                />
              )}
              {input.hint && (
                <div className="text-muted-foreground text-sm">
                  {typeof input.hint === "function"
                    ? input.hint(input.value)
                    : input.hint}
                </div>
              )}
            </Stack>
          ))}
          {typeof children === "function" ? children(pending) : children}
        </Stack>
        <Dialog.Footer>
          <Button
            variant="tertiary"
            onClick={() => onOpenChange(false)}
            disabled={pending}
          >
            {cancelButtonText}
          </Button>
          <Button
            onClick={() => void submit()}
            disabled={!formValid || pending || submitDisabled}
          >
            {pending ? "Submitting\u2026" : submitButtonText}
          </Button>
        </Dialog.Footer>
      </Dialog.Content>
    </Dialog>
  );
}
