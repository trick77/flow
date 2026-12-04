import { act, renderHook } from "@testing-library/react";

import { installPush, type FakePush } from "../test/fakePush";
import { json, routeFetch } from "../test/routeFetch";
import { usePushSync } from "./usePushSync";

let push: FakePush | undefined;

afterEach(() => {
  push?.uninstall();
  push = undefined;
  vi.unstubAllGlobals();
});

async function run() {
  await act(async () => {
    renderHook(() => usePushSync());
  });
}

describe("usePushSync", () => {
  it("stores the subscription again when the server sends push", async () => {
    push = installPush({ permission: "granted", subscribed: "AQID" });
    const calls = routeFetch({
      "GET /api/push": json(200, { available: true, publicKey: "AQID" }),
      "PUT /api/push/subscription": json(204),
    });
    await run();
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "GET /api/push",
      "PUT /api/push/subscription",
    ]);
  });

  it("does nothing when the server sends none or cannot say", async () => {
    push = installPush({ permission: "granted", subscribed: "AQID" });
    const calls = routeFetch({
      "GET /api/push": [
        json(200, { available: false, publicKey: "" }),
        json(500, { code: "internal" }),
      ],
    });
    await run();
    await run();
    expect(calls).toHaveLength(2);
    expect(push.log).toEqual([]);
  });

  it("asks nothing without permission or without push", async () => {
    const calls = routeFetch({});
    await run();
    push = installPush({ permission: "default" });
    await run();
    expect(calls).toEqual([]);
  });
});
