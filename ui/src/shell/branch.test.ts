import { shortBranch } from "./branch";

describe("shortBranch", () => {
  it("drops the flow/ prefix of a session branch only", () => {
    expect(shortBranch("flow/a/b")).toBe("a/b");
    expect(shortBranch("feature/x")).toBe("feature/x");
    expect(shortBranch("flow/")).toBe("flow/");
  });
});
