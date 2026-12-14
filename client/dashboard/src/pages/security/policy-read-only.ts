import type { Check } from "@/lib/authz.gen";
import { createContext } from "react";

/** The reason a viewer can read a policy but cannot change it.
 *  Null means the editor is editable. Step navigation stays live either way. */
export const PolicyReadOnlyContext = createContext<Check | "support" | null>(
  null,
);
