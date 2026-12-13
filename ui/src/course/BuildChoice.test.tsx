import { render, screen } from "@testing-library/react";

import type { SessionSummary } from "../api/types.gen";
import { buildTrail } from "./BuildChoice";

const spec = {
  kind: "spec" as const,
  specApprovedAt: "2026-12-13T10:00:00Z",
  status: "done" as const,
};

const build = (
  id: string,
  status: SessionSummary["status"],
  createdAt: string,
  lastActivityAt = createdAt,
) => ({ id, title: id, status, createdAt, lastActivityAt }) as SessionSummary;

const o = (builds: SessionSummary[] = []) => ({
  name: "Build",
  waitFact: "wait",
  hereFact: "here",
  builtFact: (b: SessionSummary, state: string) => `${state} ${b.title}`,
  choice: <p>choice</p>,
  list: <p>list</p>,
  builds,
});

describe("buildTrail", () => {
  it("waits with the choice while nothing builds the spec", () => {
    const tr = buildTrail(spec, o());
    expect(tr?.state).toBe("wait");
    render(tr?.body);
    expect(screen.getByText("choice")).toBeInTheDocument();
    expect(buildTrail({ ...spec, status: "plan" }, o())).toBeUndefined();
    expect(
      buildTrail({ ...spec, specApprovedAt: undefined }, o()),
    ).toBeUndefined();
  });

  it("runs while a build is under way, that one its fact, the list alone its body", () => {
    const tr = buildTrail(
      spec,
      o([
        build("a", "working", "2026-12-13T11:00:00Z"),
        build("b", "done", "2026-12-13T12:00:00Z"),
      ]),
    );
    expect(tr?.state).toBe("run");
    expect(tr?.fact).toBe("run a");
    expect(tr?.at).toBe("2026-12-13T11:00:00Z");
    render(tr?.body);
    expect(screen.getByText("list")).toBeInTheDocument();
    expect(screen.queryByText("choice")).toBeNull();
  });

  it("runs while a build waits for the owner", () => {
    const tr = buildTrail(
      spec,
      o([build("a", "question", "2026-12-13T11:00:00Z")]),
    );
    expect(tr?.state).toBe("run");
  });

  it("is done once no build is under way, the newest its fact and end, the choice back", () => {
    const tr = buildTrail(
      spec,
      o([
        build("a", "failed", "2026-12-13T11:00:00Z"),
        build("b", "done", "2026-12-13T12:00:00Z", "2026-12-13T14:00:00Z"),
      ]),
    );
    expect(tr?.state).toBe("done");
    expect(tr?.fact).toBe("done b");
    expect(tr?.at).toBe("2026-12-13T14:00:00Z");
    render(tr?.body);
    expect(screen.getByText("list")).toBeInTheDocument();
    expect(screen.getByText("choice")).toBeInTheDocument();
  });

  it("fails with the newest build's failed turn", () => {
    const tr = buildTrail(
      spec,
      o([build("a", "failed", "2026-12-13T11:00:00Z")]),
    );
    expect(tr?.state).toBe("failed");
    expect(tr?.fact).toBe("failed a");
  });

  it("hides behind a plan that waits, builds or not", () => {
    expect(
      buildTrail(
        { ...spec, status: "plan" },
        o([build("a", "working", "2026-12-13T11:00:00Z")]),
      ),
    ).toBeUndefined();
  });

  it("is the continued session's own state", () => {
    const here = { ...spec, specContinuedAt: "2026-12-13T11:00:00Z" };
    expect(buildTrail({ ...here, status: "working" }, o())?.state).toBe("run");
    expect(buildTrail({ ...here, status: "queued" }, o())?.state).toBe("run");
    expect(buildTrail({ ...here, status: "question" }, o())?.state).toBe("run");
    expect(buildTrail({ ...here, status: "failed" }, o())?.state).toBe(
      "failed",
    );
    const done = buildTrail(here, o());
    expect(done?.state).toBe("done");
    expect(done?.fact).toBe("here");
    expect(done?.body).toBeUndefined();
    expect(
      buildTrail({ ...here, status: "idle", backgroundTasks: 1 }, o())?.state,
    ).toBe("run");
  });
});
