import { act, renderHook } from "@testing-library/react";

import { clearReads, forgetReads, lastRead, useReadState } from "./lastRead";

// deferred is a read under the test's control.
function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((ok, no) => {
    resolve = ok;
    reject = no;
  });
  return { promise, resolve, reject };
}
// settled lets the handlers of an answered read run.
const settled = () => act(async () => {});
const bySession = { sessionOf: (key: string) => key.split(" ")[0] };

describe("lastRead", () => {
  it("keeps the reference of an equal answer, not of another", () => {
    const store = lastRead<unknown>();
    const first = { a: [1, { b: "x" }], c: null };
    expect(store.put("k", first)).toBe(first);
    expect(store.put("k", { c: null, a: [1, { b: "x" }] })).toBe(first);
    expect(store.get("k")).toBe(first);
    for (const other of [
      { a: [1, { b: "y" }], c: null },
      { a: [1], c: null },
      { a: [1, { b: "x" }] },
      { a: [1, { b: "x" }], d: null },
      { a: { 0: 1, 1: { b: "x" } }, c: null },
      null,
    ]) {
      store.put("k", first);
      expect(store.put("k", other)).toBe(other);
      expect(store.get("k")).toBe(other);
    }
  });

  it("tells a key's read state", () => {
    const store = lastRead<number>();
    expect(store.state("k")).toBe("reading");
    store.fail("k");
    expect(store.state("k")).toBe("failed");
    expect(store.get("k")).toBeUndefined();
    store.put("k", 0);
    expect(store.state("k")).toBe("answered");
    store.fail("k");
    expect(store.state("k")).toBe("answered");
    expect(store.get("k")).toBe(0);
  });

  it("counts a failed key as read again once a read starts", async () => {
    const store = lastRead<number>();
    const heard = vi.fn();
    store.subscribe(heard);
    store.fail("k");
    store.ticket("k");
    expect(store.state("k")).toBe("reading");
    expect(heard).toHaveBeenCalledTimes(2);
    store.fail("k");
    const again = deferred<number>();
    store.once("k", () => again.promise);
    expect(store.state("k")).toBe("reading");
    again.resolve(1);
    await settled();
    // An answer held stays while the next is read.
    store.ticket("k");
    expect(store.state("k")).toBe("answered");
  });

  it("forgets one key, the answers on their way too", () => {
    const store = lastRead<number>();
    store.put("a", 1);
    store.put("b", 2);
    const known = store.ticket("a");
    store.forget("a");
    expect(store.state("a")).toBe("reading");
    expect(known()).toBe(false);
    expect(store.get("b")).toBe(2);
  });

  it("puts the least recently put out first", () => {
    const store = lastRead<number>({ max: 2 });
    store.put("a", 1);
    store.put("b", 2);
    // Equal, but recent again.
    store.put("a", 1);
    store.put("c", 3);
    expect(store.get("a")).toBe(1);
    expect(store.get("b")).toBeUndefined();
    store.fail("d");
    expect(store.get("a")).toBeUndefined();
    expect(store.state("d")).toBe("failed");
  });

  it("reads once while a read is in flight, again after it", async () => {
    const store = lastRead<number>();
    const first = deferred<number>();
    const read = vi.fn(() => first.promise);
    store.once("k", read);
    store.once("k", read);
    expect(read).toHaveBeenCalledTimes(1);
    first.resolve(1);
    await settled();
    expect(store.get("k")).toBe(1);
    store.once("k", () => Promise.resolve(2));
    await settled();
    expect(store.get("k")).toBe(2);
    store.once("other", () => Promise.reject(new Error("down")));
    await settled();
    expect(store.state("other")).toBe("failed");
  });

  it("drops the answers of reads sent before a forget", async () => {
    const store = lastRead<number>(bySession);
    const early = deferred<number>();
    const failing = deferred<number>();
    const kept = deferred<number>();
    const late = deferred<number>();
    store.put("s1 x", 1);
    const known = store.ticket("s1 x");
    store.once("s1 a", () => early.promise);
    store.once("s1 b", () => failing.promise);
    store.once("s2 a", () => kept.promise);
    expect(known()).toBe(true);
    forgetReads("s1");
    expect(known()).toBe(false);
    expect(store.state("s1 x")).toBe("reading");
    // The forgotten read does not hold up a new one.
    store.once("s1 a", () => late.promise);
    early.resolve(1);
    failing.reject(new Error("down"));
    kept.resolve(2);
    await settled();
    expect(store.state("s1 a")).toBe("reading");
    expect(store.state("s1 b")).toBe("reading");
    expect(store.get("s2 a")).toBe(2);
    late.resolve(3);
    await settled();
    expect(store.get("s1 a")).toBe(3);
  });

  it("forgets no store without sessions, and clears every one", () => {
    const plain = lastRead<number>();
    const sessions = lastRead<number>(bySession);
    plain.put("s1", 1);
    sessions.put("s1", 1);
    forgetReads("s1");
    expect(plain.get("s1")).toBe(1);
    expect(sessions.get("s1")).toBeUndefined();
    const known = plain.ticket("s1");
    clearReads();
    expect(plain.get("s1")).toBeUndefined();
    expect(known()).toBe(false);
  });

  it("takes a read more than max others passed for forgotten", () => {
    const store = lastRead<number>({ max: 1 });
    const known = store.ticket("a");
    const newer = store.ticket("b");
    expect(known()).toBe(false);
    expect(newer()).toBe(true);
  });
});

describe("useReadState", () => {
  it("follows its key", () => {
    const store = lastRead<number>(bySession);
    const { result, rerender } = renderHook(
      ({ id }: { id?: string }) => useReadState(store, id),
      { initialProps: { id: "s1" } as { id?: string } },
    );
    expect(result.current).toBe("reading");
    act(() => store.fail("s1"));
    expect(result.current).toBe("failed");
    act(() => void store.put("s1", 1));
    expect(result.current).toBe("answered");
    act(() => forgetReads("s1"));
    expect(result.current).toBe("reading");
    rerender({ id: undefined });
    expect(result.current).toBe("answered");
  });

  it("waits for its own read after one that failed before the mount", () => {
    const store = lastRead<number>();
    store.fail("k");
    const { result } = renderHook(() => useReadState(store, "k"));
    expect(result.current).toBe("reading");
    act(() => void store.ticket("k"));
    expect(result.current).toBe("reading");
    act(() => store.fail("k"));
    expect(result.current).toBe("failed");
  });

  it("does not render again for an equal answer", () => {
    const store = lastRead<number[]>();
    store.put("k", [1]);
    const heard = vi.fn();
    const stop = store.subscribe(heard);
    store.put("k", [1]);
    expect(heard).not.toHaveBeenCalled();
    store.put("k", [2]);
    expect(heard).toHaveBeenCalledTimes(1);
    stop();
    store.put("k", [3]);
    expect(heard).toHaveBeenCalledTimes(1);
  });
});
