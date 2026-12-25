import { clearTalks, forgetTalks, setTalksOf, talksOf } from "./talks";

describe("talks", () => {
  it("forgets one session, or all", () => {
    for (const id of ["a", "b", "c"]) setTalksOf(id, true);
    forgetTalks("a");
    expect(["a", "b", "c"].map(talksOf)).toEqual([false, true, true]);
    clearTalks();
    expect(["a", "b", "c"].map(talksOf)).toEqual([false, false, false]);
  });
});
