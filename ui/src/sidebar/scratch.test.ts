import { ApiError, createProject } from "../api";
import type { Project } from "../api/types.gen";
import {
  createScratch,
  isScratch,
  scratchName,
  unusedScratch,
} from "./scratch";

vi.mock("../api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api")>()),
  createProject: vi.fn(),
}));

const named = (...names: string[]) => names.map((name) => ({ name }));

describe("scratchName", () => {
  it("is the base name while it is free", () => {
    expect(scratchName([], "scratch")).toBe("scratch");
    expect(scratchName(named("flow", "scratch 2"), "scratch")).toBe("scratch");
  });

  it("counts on from 2 once the base is taken, filling gaps", () => {
    expect(scratchName(named("scratch"), "scratch")).toBe("scratch 2");
    expect(scratchName(named("scratch", "scratch 3"), "scratch")).toBe(
      "scratch 2",
    );
    expect(
      scratchName(named("scratch 3", "scratch", "scratch 2"), "scratch"),
    ).toBe("scratch 4");
  });

  it("ignores case", () => {
    expect(scratchName(named("SCRATCH", "Scratch 2"), "scratch")).toBe(
      "scratch 3",
    );
  });

  it("starts at from", () => {
    expect(scratchName([], "scratch", 2)).toBe("scratch 2");
    expect(scratchName(named("scratch 3"), "scratch", 3)).toBe("scratch 4");
  });
});

describe("isScratch", () => {
  it("tells a scratch project by its kind", () => {
    expect(isScratch({ kind: "scratch" })).toBe(true);
    expect(isScratch({ kind: "standard" })).toBe(false);
  });

  it("reads an absent kind as standard", () => {
    expect(isScratch({})).toBe(false);
  });
});

describe("unusedScratch", () => {
  const p = (id: string, kind?: Project["kind"]) =>
    ({ id, name: id, kind }) as Project;
  const on = (...ids: string[]) => ids.map((projectId) => ({ projectId }));

  it("picks the scratch project no session belongs to", () => {
    const free = p("b", "scratch");
    expect(unusedScratch([p("a"), free], on("a"))).toBe(free);
  });

  it("skips a scratch project with a session", () => {
    const free = p("c", "scratch");
    expect(unusedScratch([p("a", "scratch"), free], on("a"))).toBe(free);
  });

  it("skips standard projects without sessions", () => {
    expect(unusedScratch([p("a"), p("b", "standard")], [])).toBeUndefined();
  });

  it("takes the first in list order", () => {
    const first = p("a", "scratch");
    expect(unusedScratch([first, p("b", "scratch")], [])).toBe(first);
  });

  it("is undefined without one", () => {
    expect(unusedScratch([], [])).toBeUndefined();
    expect(unusedScratch([p("a", "scratch")], on("a"))).toBeUndefined();
  });
});

describe("createScratch", () => {
  const create = vi.mocked(createProject);
  const made = { id: "p9", name: "scratch", kind: "scratch" } as Project;
  const conflict = () => new ApiError("conflict", 409, "name", true);
  const tried = () => create.mock.calls.map(([p]) => p.name);

  beforeEach(() => {
    create.mockReset();
  });

  it("makes an empty scratch project under the first free name", async () => {
    create.mockResolvedValue(made);
    await expect(createScratch(named("Scratch"), "scratch")).resolves.toBe(
      made,
    );
    expect(create.mock.calls).toEqual([
      [{ name: "scratch 2", repos: [], kind: "scratch" }],
    ]);
  });

  it("moves on to the next free number when the name was taken", async () => {
    create.mockRejectedValueOnce(conflict()).mockResolvedValue(made);
    await expect(createScratch(named("scratch 2"), "scratch")).resolves.toBe(
      made,
    );
    expect(create.mock.calls).toEqual([
      [{ name: "scratch", repos: [], kind: "scratch" }],
      [{ name: "scratch 3", repos: [], kind: "scratch" }],
    ]);
  });

  it("throws any other error at once", async () => {
    const other = new ApiError("conflict", 409, "repos", true);
    create.mockRejectedValue(other);
    await expect(createScratch([], "scratch")).rejects.toBe(other);
    expect(create).toHaveBeenCalledTimes(1);
  });

  it("gives up after five tries", async () => {
    create.mockImplementation(() => Promise.reject(conflict()));
    await expect(createScratch([], "scratch")).rejects.toMatchObject({
      code: "conflict",
    });
    expect(tried()).toEqual([
      "scratch",
      "scratch 2",
      "scratch 3",
      "scratch 4",
      "scratch 5",
    ]);
  });
});
