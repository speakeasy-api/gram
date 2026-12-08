import type { JSX, ReactNode } from "react";

import {
  IdleRevocationRunContext,
  useIdleRevocationRunState,
} from "./useIdleRevocationRun";
import {
  TargetedRevocationContext,
  useTargetedRevocationState,
} from "./useTargetedRevocation";

export function IdleRevocationRunProvider({
  children,
}: {
  children: ReactNode;
}): JSX.Element {
  const run = useIdleRevocationRunState();
  const targeted = useTargetedRevocationState();
  return (
    <IdleRevocationRunContext value={run}>
      <TargetedRevocationContext value={targeted}>
        {children}
      </TargetedRevocationContext>
    </IdleRevocationRunContext>
  );
}
