import { Button, type ButtonProps } from "@/components/ui/Button";
import { cn } from "@/lib/utils";
import { Check, Copy, X, type LucideIcon } from "lucide-react";
import { useState } from "react";

type CopyState = "idle" | "copied" | "failed";

export const CopyButton = ({
  text,
  absolute = false,
  size = "md",
  className,
  tooltip,
  onCopy,
  icon: Icon = Copy,
}: {
  text: string;
  size?: ButtonProps["size"];
  absolute?: boolean;
  className?: string;
  tooltip?: string;
  onCopy?: () => void; // Extra callback to do something when the code is copied
  icon?: LucideIcon;
}): JSX.Element => {
  const [copyState, setCopyState] = useState<CopyState>("idle");

  const handleCopy = async (e: React.MouseEvent<HTMLButtonElement>) => {
    e.stopPropagation();
    e.preventDefault();

    // The browser can refuse the write (no permission, insecure context, page
    // not focused). Only report success once it has actually happened.
    let result: CopyState = "copied";
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      result = "failed";
    }
    setCopyState(result);
    setTimeout(
      () => {
        setCopyState("idle");
      },
      result === "copied" ? 1000 : 2000,
    );
    if (result === "copied") {
      onCopy?.();
    }
  };

  const failed = copyState === "failed";
  const label = failed ? "Couldn't copy" : (tooltip ?? "Copy");

  return (
    <Button
      variant={absolute ? "secondary" : "tertiary"}
      size={size ?? "md"}
      onClick={(e) => void handleCopy(e)}
      // Only reword an existing tooltip: adding one needs a TooltipProvider.
      tooltip={tooltip && failed ? label : tooltip}
      aria-label={label}
      className={cn(
        absolute && "absolute top-3 right-3 z-10 shadow-md",
        size === "xs" && "h-6 w-6 p-0",
        className,
      )}
      style={absolute ? { boxShadow: "0 2px 8px rgba(0,0,0,0.08)" } : undefined}
    >
      <Button.LeftIcon>
        {copyState === "copied" ? <Check /> : failed ? <X /> : <Icon />}
      </Button.LeftIcon>
    </Button>
  );
};
