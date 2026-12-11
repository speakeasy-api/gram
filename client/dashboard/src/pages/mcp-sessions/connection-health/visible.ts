import { useConnectionHealthAccess } from "./access";
import { useConnectionHealthFlag } from "./flag";

/**
 * Whether connection health shows here: the flag is on and the viewer reads at
 * least their own connections. "off" for anyone who reads none, as when the
 * flag is off; "pending" until both are known.
 */
export function useConnectionHealthVisible(): "pending" | "on" | "off" {
  const flag = useConnectionHealthFlag();
  const access = useConnectionHealthAccess();
  if (flag === "off" || access === "none") return "off";
  if (flag === "pending" || access === "pending") return "pending";
  return "on";
}
