import { cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { emptySession, SessionContext } from "@/contexts/Auth";
import { TelemetryStateProvider } from "@/contexts/Telemetry";
import { fakePostHog } from "@/test/fakePostHog";
import {
  markConnectionHealthServed,
  resetConnectionHealthLatch,
  useConnectionHealthFlag,
} from "./flag";

function session(userId: string, organizationId: string) {
  return {
    ...emptySession,
    user: { ...emptySession.user, id: userId },
    organization: { ...emptySession.organization, id: organizationId },
  };
}

function renderFlag(initial = session("user_a", "org_a")) {
  const posthog = fakePostHog();
  let current = initial;
  function Wrapper({ children }: { children: ReactNode }) {
    return (
      <TelemetryStateProvider telemetry={posthog.telemetry}>
        <SessionContext.Provider value={current}>
          {children}
        </SessionContext.Provider>
      </TelemetryStateProvider>
    );
  }
  const hook = renderHook(() => useConnectionHealthFlag(), {
    wrapper: Wrapper,
  });
  return {
    ...posthog,
    result: hook.result,
    switchTo: (next: ReturnType<typeof session>) => {
      current = next;
      hook.rerender();
    },
    mountAnother: () =>
      renderHook(() => useConnectionHealthFlag(), { wrapper: Wrapper }),
  };
}

describe("useConnectionHealthFlag", () => {
  beforeEach(() => resetConnectionHealthLatch());
  afterEach(() => cleanup());

  it("is pending until PostHog answers", () => {
    const flag = renderFlag();
    expect(flag.result.current).toBe("pending");
    flag.answer(true);
    expect(flag.result.current).toBe("on");
  });

  it("follows PostHog until a health read succeeds", () => {
    const flag = renderFlag();
    flag.answer(true);
    flag.answer(false);
    expect(flag.result.current).toBe("off");
    flag.fail();
    expect(flag.result.current).toBe("off");
  });

  it("stays on once a health read succeeded, whatever PostHog says next", () => {
    const flag = renderFlag();
    flag.answer(true);
    markConnectionHealthServed("user_a", "org_a");
    flag.answer(false);
    expect(flag.result.current).toBe("on");
    flag.answer(undefined);
    expect(flag.result.current).toBe("on");
    flag.fail();
    expect(flag.result.current).toBe("on");
    expect(flag.mountAnother().result.current).toBe("on");
  });

  it("reads off when the first answer is off, missing or an error", () => {
    const flag = renderFlag();
    flag.answer(false);
    expect(flag.result.current).toBe("off");
    flag.answer(undefined);
    expect(flag.result.current).toBe("off");
    flag.fail();
    expect(flag.result.current).toBe("off");
  });

  it("does not carry over to another organization or person", () => {
    const flag = renderFlag(session("user_a", "org_a"));
    markConnectionHealthServed("user_a", "org_a");
    flag.answer(false);
    flag.switchTo(session("user_a", "org_b"));
    expect(flag.result.current).toBe("off");
    // An enabled answer meant for org_a does not latch org_b.
    flag.answer(true);
    flag.answer(false);
    expect(flag.result.current).toBe("off");
    flag.switchTo(session("user_b", "org_a"));
    expect(flag.result.current).toBe("off");
    flag.switchTo(session("user_a", "org_a"));
    expect(flag.result.current).toBe("on");
  });

  it("latches nothing without a signed-in person and organization", () => {
    const flag = renderFlag(session("", ""));
    markConnectionHealthServed("", "");
    flag.answer(false);
    expect(flag.result.current).toBe("off");
  });

  it("forgets everything on reset", () => {
    const flag = renderFlag();
    markConnectionHealthServed("user_a", "org_a");
    resetConnectionHealthLatch();
    flag.answer(false);
    expect(flag.result.current).toBe("off");
  });
});
