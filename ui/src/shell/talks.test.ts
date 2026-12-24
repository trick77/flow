import { clearTalks, forgetTalks, setTalksOf, talksOf } from "./talks";

describe("talks", () => {
  it("holds per session whether it stands on the conversation", () => {
    expect(talksOf("a")).toBe(false);
    setTalksOf("a", true);
    expect(talksOf("a")).toBe(true);
    expect(talksOf("b")).toBe(false);
    setTalksOf("a", false);
    expect(talksOf("a")).toBe(false);
  });

  it("forgets one session, or all", () => {
    for (const id of ["a", "b", "c"]) setTalksOf(id, true);
    forgetTalks("a");
    expect(["a", "b", "c"].map(talksOf)).toEqual([false, true, true]);
    clearTalks();
    expect(["a", "b", "c"].map(talksOf)).toEqual([false, false, false]);
  });
});
