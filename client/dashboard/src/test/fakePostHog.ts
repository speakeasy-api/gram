import { act } from "@testing-library/react";
import { nullTelemetry, type Telemetry } from "@/contexts/Telemetry";

type FlagsCallback = Parameters<Telemetry["onFeatureFlags"]>[0];
type FlagOptions = Parameters<Telemetry["isFeatureEnabled"]>[1];

/**
 * PostHog stand-in for `TelemetryStateProvider`: every flag reads the value
 * last passed to `answer`; `fail` reports a failed flag request.
 */
export function fakePostHog(): {
  telemetry: Telemetry;
  answer: (value: boolean | undefined) => void;
  fail: () => void;
} {
  let value: boolean | undefined;
  let emit: FlagsCallback | undefined;
  function isFeatureEnabled(
    flag: string,
    options: FlagOptions & { defaultValue: boolean },
  ): boolean;
  function isFeatureEnabled(
    flag: string,
    options?: FlagOptions,
  ): boolean | undefined;
  function isFeatureEnabled(): boolean | undefined {
    return value;
  }
  return {
    telemetry: {
      ...nullTelemetry,
      isFeatureEnabled,
      onFeatureFlags: (callback) => {
        emit = callback;
        return () => {};
      },
    },
    answer: (next) =>
      act(() => {
        value = next;
        emit?.([], {}, { errorsLoading: false });
      }),
    fail: () =>
      act(() => {
        emit?.([], {}, { errorsLoading: true });
      }),
  };
}
