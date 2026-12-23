import { act, fireEvent, render, screen } from "@testing-library/react";

import type { Course, DeployProjectTarget } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { deployTarget } from "../test/deploys";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import { DeployLines } from "./DeployLine";
import { deployView, releasedBy } from "./model";
import {
  GIVE_UP_MS,
  POLL_MS,
  REREAD_FAILED_MS,
  REREAD_MS,
  START_TRIES,
  useDeploys,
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

  it("keeps the services of a server that could not be asked", async () => {
    const { of } = await show({
      [LIST]: [
        listed(target()),
        json(200, {
          targets: [],
          failed: [
            { server: target().server, targets: [], error: "unreachable" },
          ],
        }),
      ],
    });
    await pass(REREAD_MS);
    expect(of("GET")).toHaveLength(2);
    expect(line()).toHaveTextContent("Released 0.3.92, not deployed");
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

describe("deployView", () => {
  it("lets what runs decide over an old failure", () => {
    const failed = { lastDeploy: { id: "r", state: "failed" } };
    expect(deployView(upToDate(failed), undefined)).toEqual({
      kind: "current",
      lastFailed: true,
    });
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
