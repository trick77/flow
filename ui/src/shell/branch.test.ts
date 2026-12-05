import { shortBranch } from "./branch";

describe("shortBranch", () => {
  it("drops the flow/ prefix of a session branch", () => {
    expect(shortBranch("flow/baue-shipo")).toBe("baue-shipo");
    expect(shortBranch("flow/a/b")).toBe("a/b");
  });

  it("keeps any other branch unchanged", () => {
    expect(shortBranch("main")).toBe("main");
    expect(shortBranch("feature/x")).toBe("feature/x");
    expect(shortBranch("flow/")).toBe("flow/");
    expect(shortBranch("flowx/y")).toBe("flowx/y");
    expect(shortBranch("")).toBe("");
  });
});
