import { cn } from "@/lib/utils";
import { usePrefersReducedMotion } from "@/elements/hooks/usePrefersReducedMotion";
import { Loader2 } from "lucide-react";
import { useEffect, useState } from "react";

/**
 * The inline loading indicator for buttons, icons and small fields. Full
 * pages use `SplashScreen` and sections use skeletons.
 *
 * Pass `label` when the spinner is the only sign of what is happening, so
 * screen readers announce it; otherwise it is hidden from them.
 */
export function Spinner({
  className,
  label,
}: {
  className?: string;
  label?: string;
}): JSX.Element {
  return (
    <Loader2
      className={cn("mr-2 h-4 w-4 animate-spin", className)}
      role={label ? "status" : undefined}
      aria-label={label}
      aria-hidden={label ? undefined : true}
    />
  );
}

const RAINBOW_GRADIENT =
  "conic-gradient(from 0deg, #320f1e, #c83228, #fb873f, #d2dc91, #5a8250, #002314, #00143c, #2873d7, #9bc3ff, #320f1e)";

export function RainbowSpinner({
  className,
}: {
  className?: string;
}): JSX.Element {
  return (
    <span
      aria-hidden="true"
      className={cn(
        "inline-block shrink-0 animate-spin rounded-full motion-reduce:animate-none",
        className,
      )}
      style={{
        background: RAINBOW_GRADIENT,
        mask: "linear-gradient(#fff 0 0) content-box, linear-gradient(#fff 0 0)",
        maskComposite: "exclude",
        padding: 2.5,
        WebkitMask:
          "linear-gradient(#fff 0 0) content-box, linear-gradient(#fff 0 0)",
        WebkitMaskComposite: "xor",
      }}
    />
  );
}

const BRAILLE_FRAMES = ["⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"];
const BRAILLE_FRAME_MS = 80;

/**
 * The command-line dot spinner, for terminal-styled surfaces. It takes the
 * surrounding text's color and size, and rests on "⠿" under reduced motion.
 * Frames advance in JS, not CSS, so it needs no rules from a surface's skin.
 *
 * Deliberately not a star: "✻" and its relatives read as Claude's mark.
 */
export function BrailleSpinner({
  className,
}: {
  className?: string;
}): JSX.Element {
  const reducedMotion = usePrefersReducedMotion();
  const [frame, setFrame] = useState(0);
  useEffect(() => {
    if (reducedMotion) return;
    const id = setInterval(
      () => setFrame((i) => (i + 1) % BRAILLE_FRAMES.length),
      BRAILLE_FRAME_MS,
    );
    return () => clearInterval(id);
  }, [reducedMotion]);
  return (
    <span aria-hidden="true" className={cn("shrink-0 font-mono", className)}>
      {reducedMotion ? "⠿" : BRAILLE_FRAMES[frame]}
    </span>
  );
}
