import { ApiError, createProject } from "../api";
import type { Project } from "../api/types.gen";
import { createScratch, scratchName, unusedScratch } from "./scratch";

vi.mock("../api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api")>()),
  createProject: vi.fn(),
}));

const named = (...names: string[]) => names.map((name) => ({ name }));

describe("scratch", () => {
  it("names by the base, then counts on from 2 filling gaps, ignoring case", () => {
    expect(scratchName([], "scratch")).toBe("scratch");
    expect(scratchName(named("SCRATCH", "scratch 3"), "scratch")).toBe(
      "scratch 2",
    );
  });

  it("picks the first scratch project no session belongs to", () => {
    const p = (id: string, kind?: Project["kind"]) =>
      ({ id, name: id, kind }) as Project;
    const free = p("c", "scratch");
    expect(
      unusedScratch([p("a", "scratch"), p("b"), free], [{ projectId: "a" }]),
    ).toBe(free);
  });

  it("moves on to the next free number when the name was taken", async () => {
    const create = vi.mocked(createProject);
    const made = { id: "p9", name: "scratch", kind: "scratch" } as Project;
    create
      .mockRejectedValueOnce(new ApiError("conflict", 409, "name", true))
      .mockResolvedValue(made);
    await expect(createScratch(named("scratch 2"), "scratch")).resolves.toBe(
      made,
    );
    expect(create.mock.calls).toEqual([
      [{ name: "scratch", repos: [], kind: "scratch" }],
      [{ name: "scratch 3", repos: [], kind: "scratch" }],
    ]);
  });
});
