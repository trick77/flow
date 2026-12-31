import {
  act,
  cleanup,
  fireEvent,
  render,
  renderHook,
  screen,
  within,
} from "@testing-library/react";

import type {
  Course,
  DeployProjectTarget,
  DeployTargets,
} from "../api/types.gen";
import { resources } from "../i18n/resources";
import { clearReads } from "../shell/lastRead";
import { deployTarget } from "../test/deploys";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import { DeployLines } from "./DeployLine";
import { DeploySummary, DeployTable } from "./DeployTable";
import { deployView, releasedBy } from "./model";
import {
  GIVE_UP_MS,
  POLL_MS,
  REREAD_FAILED_MS,
  REREAD_MS,
  START_TRIES,
  useDeploys,
  useDeploysReadState,
  warmDeploys,
} from "./useDeploys";

const en = resources.en.deploy;

const target = deployTarget;
const upToDate = (over: Partial<DeployProjectTarget["target"]> = {}) =>
  target({ behind: false }, { version: "0.3.92", ...over });

const listed = (...targets: DeployProjectTarget[]) =>
  json(200, { targets, failed: [] });
const LIST = "GET /api/deploy/targets";
const START = "POST /api/projects/p1/deploy";
const RUN = "GET /api/deploy/servers/s1/runs/r1";
const going = () => json(200, { id: "r1", state: "pulling", ended: false });
const over = (state: string, error?: string) =>
  json(200, { id: "r1", state, ended: true, error });

function Page() {
  const deploys = useDeploys("p1");
  return (
    <DeployLines targets={deploys.listed?.targets ?? []} deploys={deploys} />
  );
}

const pass = (ms: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
const show = async (routes: Record<string, Answer | Answer[]>) => {
  const calls = routeFetch(routes);
  const view = render(<Page />);
  await pass(0);
  return {
    calls,
    view,
    of: (m: string) => calls.filter((c) => c.method === m),
  };
};
const line = () => screen.getByRole("group");

describe("useDeploys and DeployLine", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("deploys the release on a click and follows it until it runs", async () => {
    const { of } = await show({
      [LIST]: [listed(target()), listed(upToDate())],
      [START]: json(202, { id: "r1", state: "queued", ended: false }),
      [RUN]: [going(), over("done")],
    });
    expect(line()).toHaveTextContent("Running 0.3.91");
    expect(line()).toHaveTextContent("Released 0.3.92, not deployed");
    expect(line()).toHaveTextContent("noergler/app on ark");
    const button = screen.getByRole("button", { name: "Deploy 0.3.92" });
    fireEvent.click(button);
    fireEvent.click(button);
    await pass(0);
    expect(line()).toHaveTextContent("Deploying 0.3.92");
    expect(screen.queryByRole("button")).toBeNull();
    expect(of("POST")).toHaveLength(1);
    expect(of("POST")[0].body).toMatchObject({
      serverId: "s1",
      project: "noergler",
      service: "app",
      version: "v0.3.92",
    });
    await pass(2 * POLL_MS);
    expect(line()).toHaveTextContent("Running 0.3.92");
    expect(line()).toHaveTextContent(en.healthy);
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("offers no second deploy until the targets were read after the first", async () => {
    const { of } = await show({
      [LIST]: [
        listed(target()),
        new Response("", { status: 502 }),
        listed(upToDate()),
      ],
      [START]: json(202, { id: "r1", state: "queued", ended: false }),
      [RUN]: over("done"),
    });
    fireEvent.click(screen.getByRole("button"));
    await pass(POLL_MS);
    expect(of("GET").filter((c) => c.url.includes("targets"))).toHaveLength(2);
    expect(line()).toHaveTextContent("Running 0.3.92");
    expect(screen.queryByRole("button")).toBeNull();
    await pass(REREAD_MS);
    expect(line()).toHaveTextContent("Running 0.3.92");
  });

  it("drops a failure once the release runs, without a health check too", async () => {
    await show({
      [LIST]: [listed(target()), listed(upToDate({ health: undefined }))],
      [START]: json(409, { code: "conflict" }),
    });
    fireEvent.click(screen.getByRole("button"));
    await pass(0);
    expect(line()).toHaveTextContent("Running 0.3.92");
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("goes on through a restart of Flow, sending a lost start with the same id", async () => {
    const { of } = await show({
      [LIST]: [listed(target()), listed(upToDate())],
      [START]: [
        new Response("bad gateway", { status: 502 }),
        json(202, { id: "r1", state: "queued", ended: false }),
      ],
      [RUN]: [
        new Response("bad gateway", { status: 502 }),
        json(502, { code: "upstream" }),
        over("done"),
      ],
    });
    fireEvent.click(screen.getByRole("button"));
    await pass(3 * POLL_MS);
    expect(line()).toHaveTextContent("Deploying 0.3.92");
    await pass(POLL_MS);
    expect(line()).toHaveTextContent("Running 0.3.92");
    const ids = of("POST").map(
      (c) => (c.body as { requestId: string }).requestId,
    );
    expect(ids).toHaveLength(2);
    expect(ids[0]).toBe(ids[1]);
  });

  it("says why a deploy failed, and that the service got healthy after it", async () => {
    await show({
      [LIST]: [
        listed(target()),
        listed(target({}, { lastDeploy: { id: "r1", state: "failed" } })),
        listed(upToDate({ lastDeploy: { id: "r1", state: "failed" } })),
      ],
      [START]: json(202, { id: "r1", state: "queued", ended: false }),
      [RUN]: over("failed", "not healthy in 60 s"),
    });
    fireEvent.click(screen.getByRole("button"));
    await pass(POLL_MS);
    expect(line()).toHaveTextContent("Deploy 0.3.92 failed");
    expect(line()).toHaveTextContent("not healthy in 60 s");
    expect(line()).toHaveTextContent("Now running 0.3.91");
    expect(screen.getByRole("button", { name: en.again })).toBeEnabled();
    await pass(REREAD_FAILED_MS);
    expect(line()).toHaveTextContent("Running 0.3.92");
    expect(line()).toHaveTextContent(en.healthyLater);
  });

  it("says when a start was refused, and gives up on one nobody answers", async () => {
    const { of } = await show({
      [LIST]: listed(target()),
      [START]: [
        json(409, { code: "conflict" }),
        new Response("", { status: 502 }),
      ],
    });
    fireEvent.click(screen.getByRole("button"));
    await pass(0);
    expect(line()).toHaveTextContent(en.busy);
    fireEvent.click(screen.getByRole("button", { name: en.again }));
    await pass(START_TRIES * POLL_MS);
    expect(line()).toHaveTextContent(en.notStarted);
    expect(of("POST")).toHaveLength(1 + START_TRIES);
  });

  it("follows a deploy found running, and drops one its server forgot", async () => {
    const { of } = await show({
      [LIST]: [
        listed(target({}, { lastDeploy: { id: "r1", state: "starting" } })),
        listed(target()),
      ],
      [RUN]: [going(), json(404, { code: "not_found" })],
    });
    expect(line()).toHaveTextContent(en.deployingAny);
    await pass(2 * POLL_MS);
    expect(line()).toHaveTextContent("Released 0.3.92, not deployed");
    expect(of("POST")).toHaveLength(0);
  });

  it("stops following a run no answer tells of", async () => {
    await show({
      [LIST]: listed(target()),
      [START]: json(202, { id: "r1", state: "queued", ended: false }),
      [RUN]: new Response("", { status: 502 }),
    });
    fireEvent.click(screen.getByRole("button"));
    await pass(GIVE_UP_MS + 2 * POLL_MS);
    expect(screen.getByRole("button", { name: "Deploy 0.3.92" })).toBeEnabled();
  });

  it("reads again each minute, not after it is gone", async () => {
    const { of, view } = await show({ [LIST]: listed(target()) });
    await pass(REREAD_MS);
    expect(of("GET")).toHaveLength(2);
    view.unmount();
    await pass(3 * REREAD_MS);
    expect(of("GET")).toHaveLength(2);
  });

  it("offers no button for a target the agent would not deploy", async () => {
    await show({
      [LIST]: listed(
        target({}, { deployable: false, reason: "outside_stacks" }),
      ),
    });
    expect(line()).toHaveTextContent("outside_stacks");
    expect(screen.queryByRole("button")).toBeNull();
  });
});

describe("useDeploys' last targets", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  // mount records the targets listed in every render.
  function mount(projectId: string | undefined = "p1") {
    const seen: (DeployTargets | null)[] = [];
    const view = renderHook(
      ({ id }) => {
        const { listed } = useDeploys(id);
        const read = useDeploysReadState(id);
        seen.push(listed);
        return { listed, read };
      },
      { initialProps: { id: projectId } },
    );
    return { ...view, seen };
  }
  const down = () =>
    json(200, {
      targets: [],
      failed: [{ server: target().server, targets: [], error: "unreachable" }],
    });

  it("show in the next view's first render, which reads again", async () => {
    const calls = routeFetch({
      [LIST]: [listed(target()), listed(target()), listed(upToDate())],
    });
    const first = mount();
    expect(first.seen[0]).toBeNull();
    expect(first.result.current.read).toBe("reading");
    await pass(0);
    expect(first.result.current.read).toBe("answered");
    const held = first.result.current.listed;
    expect(held?.targets).toEqual([target()]);
    first.unmount();

    const next = mount();
    expect(next.seen[0]).toBe(held);
    await pass(0);
    expect(calls).toHaveLength(2);
    expect(next.result.current.listed).toBe(held);
    await pass(REREAD_MS);
    expect(next.result.current.listed?.targets).toEqual([upToDate()]);
  });

  it("reach a view mounted before a read ahead answered", async () => {
    let answer!: (r: Response) => void;
    const fetching = vi
      .fn()
      .mockReturnValueOnce(new Promise<Response>((r) => (answer = r)))
      // The view's own read never answers.
      .mockReturnValue(new Promise<Response>(() => {}));
    vi.stubGlobal("fetch", fetching);
    warmDeploys("p1");
    const { result } = mount();
    expect(fetching).toHaveBeenCalledTimes(2);
    expect(result.current.listed).toBeNull();
    answer(new Response(JSON.stringify({ targets: [target()], failed: [] })));
    await pass(0);
    expect(result.current.listed?.targets).toEqual([target()]);
  });

  it("keep those of a server that could not be asked", async () => {
    routeFetch({ [LIST]: [listed(target()), down()] });
    warmDeploys("p1");
    await pass(0);
    warmDeploys("p1");
    await pass(0);
    const { result, rerender } = mount();
    await pass(0);
    expect(result.current.listed).toMatchObject({ targets: [target()] });
    // Only the project's own.
    rerender({ id: "p2" });
    await pass(0);
    expect(result.current.listed?.targets).toEqual([]);
  });

  it("are failed while none are held", async () => {
    routeFetch({
      [LIST]: [new Response("", { status: 502 }), listed(target())],
    });
    const { result } = mount();
    await pass(0);
    expect(result.current).toEqual({ listed: null, read: "failed" });
    await pass(REREAD_MS);
    expect(result.current.read).toBe("answered");
  });

  // reopen shows the page over targets read ahead; its own read is answered
  // by the test.
  async function reopen(held: DeployProjectTarget) {
    const calls = routeFetch({ [LIST]: listed(held) });
    warmDeploys("p1");
    await pass(0);
    vi.unstubAllGlobals();
    let resolve!: (r: Response) => void;
    const own = new Promise<Response>((r) => (resolve = r));
    const posts = routeFetch({
      [START]: json(202, { id: "r1", state: "queued", ended: false }),
      [RUN]: going(),
    });
    const routed = fetch;
    vi.stubGlobal("fetch", (url: string, init?: RequestInit) =>
      url.includes("targets") ? own : routed(url, init),
    );
    expect(calls).toHaveLength(1);
    render(<Page />);
    const answerWith = async (r: Response) => {
      resolve(r);
      await pass(0);
    };
    return {
      answerWith,
      answer: (...targets: DeployProjectTarget[]) =>
        answerWith(new Response(JSON.stringify({ targets, failed: [] }))),
      starts: () => posts.filter((c) => c.method === "POST"),
    };
  }
  const openRun = () =>
    target({}, { lastDeploy: { id: "r1", state: "pulling" } as never });

  it("start a deploy only once the view's own read says the same", async () => {
    const { answer, starts } = await reopen(target());
    fireEvent.click(screen.getByRole("button", { name: "Deploy 0.3.92" }));
    await pass(0);
    expect(line()).toHaveTextContent("Deploying 0.3.92");
    expect(starts()).toHaveLength(0);
    await answer(target());
    expect(starts()).toHaveLength(1);
    expect(line()).toHaveTextContent("Deploying 0.3.92");
  });

  it("start none that ran or runs since", async () => {
    for (const [now, says] of [
      [upToDate(), "Running 0.3.92"],
      [openRun(), en.deployingAny],
      [target({ release: "v0.3.93" }), "Released 0.3.93, not deployed"],
    ] as const) {
      const { answer, starts } = await reopen(target());
      fireEvent.click(screen.getByRole("button"));
      await answer(now);
      expect(line()).toHaveTextContent(says);
      expect(starts()).toHaveLength(0);
      cleanup();
      clearReads();
      vi.unstubAllGlobals();
    }
  });

  it("say so when the read a click waited for fails", async () => {
    const { answerWith, starts } = await reopen(target());
    fireEvent.click(screen.getByRole("button"));
    await answerWith(new Response("", { status: 502 }));
    expect(line()).toHaveTextContent(en.notStarted);
    expect(screen.getByRole("button", { name: en.again })).toBeEnabled();
    expect(starts()).toHaveLength(0);
  });

  it("show a run they were in as going, until a read tells it is over", async () => {
    const { answer } = await reopen(openRun());
    expect(line()).toHaveTextContent(en.deployingAny);
    expect(screen.queryByRole("button")).toBeNull();
    await answer(upToDate());
    expect(line()).toHaveTextContent("Running 0.3.92");
  });

  it("show no run as going once its server cannot be asked", async () => {
    const { answerWith } = await reopen(openRun());
    expect(line()).toHaveTextContent(en.deployingAny);
    await answerWith(down());
    expect(line()).not.toHaveTextContent(en.deployingAny);
    // The run may still go: no second deploy is offered.
    expect(line()).toHaveTextContent(en.unasked);
    expect(screen.queryByRole("button")).toBeNull();
    // Nor does the next view, before its own read.
    cleanup();
    render(<Page />);
    expect(line()).not.toHaveTextContent(en.deployingAny);
    await pass(0);
  });

  it("are not told to a view that reads none", async () => {
    routeFetch({ [LIST]: listed(openRun()) });
    warmDeploys("p1");
    await pass(0);
    const { result } = renderHook(() => useDeploys("p1", false));
    expect(result.current).toMatchObject({ listed: null, runs: {} });
  });

  it("are forgotten once a deploy starts, those of all projects too", async () => {
    const { of } = await show({
      [LIST]: listed(target()),
      [START]: json(202, { id: "r1", state: "queued", ended: false }),
      [RUN]: going(),
    });
    warmDeploys();
    await pass(0);
    fireEvent.click(screen.getByRole("button"));
    await pass(0);
    expect(of("POST")).toHaveLength(1);
    cleanup();
    for (const id of ["p1", undefined]) {
      const next = mount(id);
      expect(next.seen[0]).toBeNull();
      expect(next.result.current.read).toBe("reading");
    }
  });

  it("are not kept from a read sent before the store was cleared", async () => {
    routeFetch({ [LIST]: listed(target()) });
    const first = mount();
    clearReads();
    await pass(0);
    expect(first.result.current.listed?.targets).toEqual([target()]);
    first.unmount();
    expect(mount().seen[0]).toBeNull();
  });
});

describe("DeployTable", () => {
  const deploys = {
    listed: null,
    own: true,
    failed: false,
    runs: {},
    start: () => {},
  };

  it("tells a service down or unhealthy that is behind its release too", () => {
    const targets = [
      target({}, { state: "exited" }),
      target({}, { service: "web", health: "unhealthy" }),
      target({}, { service: "db", state: "exited", deployable: false }),
    ];
    render(<DeploySummary targets={targets} deploys={deploys} />);
    expect(
      screen.getByText(
        "2 not running, 1 unhealthy, 2 to deploy, 1 cannot be deployed",
      ),
    ).toHaveClass("dep-ink-err");
    expect(screen.getAllByRole("img")[0]).toHaveAccessibleName(
      "noergler/app on ark: Not running. Released 0.3.92, not deployed",
    );
    cleanup();
    render(<DeployTable targets={targets} deploys={deploys} />);
    const [down, unhealthy] = screen.getAllByRole("row").slice(1);
    for (const [row, says] of [
      [down, en.notRunning],
      [unhealthy, "Health: unhealthy"],
    ] as const) {
      expect(within(row).getByRole("img")).toHaveClass("dep-err");
      expect(row).toHaveTextContent("Released 0.3.92, not deployed");
      expect(row).toHaveTextContent(says);
      expect(within(row).getByRole("button")).toBeEnabled();
    }
  });

  it("tells no health from healthy, and an old failure from a new one", () => {
    const targets = [
      upToDate({ health: undefined }),
      upToDate({
        service: "web",
        lastDeploy: { id: "r", state: "failed" },
      }),
    ];
    render(<DeployTable targets={targets} deploys={deploys} />);
    const [none, ok] = screen.getAllByRole("row").slice(1);
    expect(none).toHaveTextContent("No health reported");
    expect(none).not.toHaveTextContent(en.healthy);
    expect(within(none).getByRole("img")).toHaveClass("dep-none");
    expect(within(ok).getByRole("img")).toHaveClass("dep-ok");
    expect(ok).toHaveTextContent(en.healthyLater);
    // The same in a session, where the dot has no name.
    cleanup();
    render(<DeployLines targets={targets} deploys={deploys} />);
    const line = screen.getAllByRole("group")[0];
    expect(line).toHaveTextContent("No health reported");
    expect(line.querySelector(".dep-dot")).toHaveClass("dep-none");
  });
});

describe("deployView", () => {
  it("lets what runs decide over an old failure", () => {
    const failed = { lastDeploy: { id: "r", state: "failed" } };
    expect(
      deployView(upToDate({ ...failed, health: "unhealthy" }), {
        phase: "failed",
      }).kind,
    ).toBe("failed");
    expect(deployView(target({}, failed), undefined)).toEqual({
      kind: "behind",
      lastFailed: true,
    });
  });
});

describe("releasedBy", () => {
  const at = "2026-12-05T10:00:00Z";
  const by = (more: Partial<Course>, repos = ["noergler"]) => ({
    repos,
    course: { steps: [], ...more },
  });
  const t = target();

  it("counts the release the target is behind on", () => {
    expect(releasedBy({ repos: [] }, t)).toBe(false);
    expect(releasedBy(by({}), t)).toBe(false);
    expect(releasedBy(by({ release: { at, version: "0.3.92" } }), t)).toBe(
      true,
    );
    expect(releasedBy(by({ release: { at, version: "0.3.90" } }), t)).toBe(
      false,
    );
    expect(
      releasedBy(by({ release: { at }, deploy: { state: "done", at } }), t),
    ).toBe(false);
    expect(releasedBy(by({ release: { at } }), upToDate())).toBe(false);
  });

  it("tells a release without a version by when it was published", () => {
    expect(releasedBy(by({ release: { at } }), t)).toBe(true);
    // A later one is another session's.
    const later = target({ releasedAt: "2026-12-08T09:00:00Z" });
    expect(releasedBy(by({ release: { at } }), later)).toBe(false);
  });

  it("counts a release only for its own repository", () => {
    const other = by({ release: { at } }, ["web", "noergler"]);
    expect(releasedBy(other, t)).toBe(false);
    const both = by({ releases: [{ at, repo: "o/web" }] });
    expect(releasedBy(both, t)).toBe(false);
    expect(releasedBy(by({ releases: [{ at, repo: "O/noergler" }] }), t)).toBe(
      true,
    );
    expect(
      releasedBy(by({ release: { at } }), target({ repo: undefined })),
    ).toBe(false);
  });
});
