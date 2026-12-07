import { ApiError, createProject } from "../api";
import type { Project } from "../api/types.gen";
import { createScratch, scratchName } from "./scratch";

vi.mock("../api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api")>()),
  createProject: vi.fn(),
}));

const named = (...names: string[]) => names.map((name) => ({ name }));

describe("scratchName", () => {
  it("is the base name while it is free", () => {
    expect(scratchName([], "Scratch")).toBe("Scratch");
    expect(scratchName(named("flow", "Scratch 2"), "Scratch")).toBe("Scratch");
  });

  it("counts on from 2 once the base is taken, filling gaps", () => {
    expect(scratchName(named("Scratch"), "Scratch")).toBe("Scratch 2");
    expect(scratchName(named("Scratch", "Scratch 3"), "Scratch")).toBe(
      "Scratch 2",
    );
    expect(
      scratchName(named("Scratch 3", "Scratch", "Scratch 2"), "Scratch"),
    ).toBe("Scratch 4");
  });

  it("ignores case", () => {
    expect(scratchName(named("SCRATCH", "scratch 2"), "Scratch")).toBe(
      "Scratch 3",
    );
  });

  it("starts at from", () => {
    expect(scratchName([], "Scratch", 2)).toBe("Scratch 2");
    expect(scratchName(named("Scratch 3"), "Scratch", 3)).toBe("Scratch 4");
  });
});

describe("createScratch", () => {
  const create = vi.mocked(createProject);
  const made = { id: "p9", name: "Scratch" } as Project;
  const conflict = () => new ApiError("conflict", 409, "name", true);
  const tried = () => create.mock.calls.map(([p]) => p.name);

  beforeEach(() => {
    create.mockReset();
  });

  it("makes an empty project under the first free name", async () => {
    create.mockResolvedValue(made);
    await expect(createScratch(named("scratch"), "Scratch")).resolves.toBe(
      made,
    );
    expect(create.mock.calls).toEqual([[{ name: "Scratch 2", repos: [] }]]);
  });

  it("moves on to the next free number when the name was taken", async () => {
    create.mockRejectedValueOnce(conflict()).mockResolvedValue(made);
    await expect(createScratch(named("Scratch 2"), "Scratch")).resolves.toBe(
      made,
    );
    expect(tried()).toEqual(["Scratch", "Scratch 3"]);
  });

  it("throws any other error at once", async () => {
    const other = new ApiError("conflict", 409, "repos", true);
    create.mockRejectedValue(other);
    await expect(createScratch([], "Scratch")).rejects.toBe(other);
    expect(create).toHaveBeenCalledTimes(1);
  });

  it("gives up after five tries", async () => {
    create.mockImplementation(() => Promise.reject(conflict()));
    await expect(createScratch([], "Scratch")).rejects.toMatchObject({
      code: "conflict",
    });
    expect(tried()).toEqual([
      "Scratch",
      "Scratch 2",
      "Scratch 3",
      "Scratch 4",
      "Scratch 5",
    ]);
  });
});
