import { useState, useCallback, useRef } from "react";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";

type ConfirmOptions = {
  title: string;
  description: string;
  details?: React.ReactNode;
  confirmLabel?: string;
  destructive?: boolean;
};

type ConfirmFn = (opts: ConfirmOptions) => Promise<boolean>;

// The third item cancels an open confirmation, as the Cancel button does. Use
// it when the view that asked is hidden, so a hidden page cannot keep a
// confirmation open.
export function useConfirmDialog(): [ConfirmFn, React.ReactNode, () => void] {
  const [open, setOpen] = useState(false);
  const [opts, setOpts] = useState<ConfirmOptions>({
    title: "",
    description: "",
  });
  const resolveRef = useRef<((v: boolean) => void) | null>(null);

  const confirm: ConfirmFn = useCallback((options) => {
    // A second call replaces the dialog, so settle the caller it displaced
    // instead of leaving it awaiting a promise nothing will resolve.
    resolveRef.current?.(false);
    setOpts(options);
    setOpen(true);
    return new Promise<boolean>((resolve) => {
      resolveRef.current = resolve;
    });
  }, []);

  const handleClose = useCallback((confirmed: boolean) => {
    setOpen(false);
    resolveRef.current?.(confirmed);
    resolveRef.current = null;
  }, []);

  const cancel = useCallback(() => handleClose(false), [handleClose]);

  const dialog = (
    <Dialog
      open={open}
      onOpenChange={(v) => {
        if (!v) handleClose(false);
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{opts.title}</DialogTitle>
          <DialogDescription>
            <span className="text-muted-foreground text-sm">
              {opts.description}
            </span>
          </DialogDescription>
        </DialogHeader>
        {opts.details}
        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={() => handleClose(false)}>
            Cancel
          </Button>
          <Button
            variant={opts.destructive ? "destructive" : "default"}
            size="sm"
            onClick={() => handleClose(true)}
          >
            {opts.confirmLabel ?? "Confirm"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );

  return [confirm, dialog, cancel];
}
