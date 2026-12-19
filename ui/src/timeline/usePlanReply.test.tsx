import { act, renderHook } from "@testing-library/react";

import { ApiError, replyPlan } from "../api";
import type { PlanItem } from "./fold";
import { usePlanReply } from "./usePlanReply";

vi.mock("../api", async (original) => ({
  ...(await original<typeof import("../api")>()),
  replyPlan: vi.fn(),
}));

const plan = (requestId: string) =>
  ({ type: "plan", key: requestId, request: { requestId } }) as PlanItem;

describe("usePlanReply", () => {
  it("keeps a late refusal away from the next plan", async () => {
    const refuse: (() => void)[] = [];
    vi.mocked(replyPlan).mockImplementation(
      () =>
        new Promise((_, reject) => {
          refuse.push(() => reject(new ApiError("conflict", 409)));
        }),
    );
    const { result, rerender } = renderHook(({ p }) => usePlanReply("s1", p), {
      initialProps: { p: plan("a") },
    });
    act(() => result.current.approve());
    rerender({ p: plan("b") });
    act(() => result.current.approve());
    await act(async () => refuse[0]());
    expect(result.current.error).toBeNull();
    expect(result.current.decided).toBe(true);

    await act(async () => refuse[1]());
    expect(result.current.error).toBe("conflict");
    expect(result.current.decided).toBe(false);
  });
});
