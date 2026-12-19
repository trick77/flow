import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { Course, CourseSpan, CourseStep } from "../api/types.gen";
import i18n from "../i18n";
import { json, routeFetch } from "../test/routeFetch";
import { current, now, shownSteps, stepOf, summary } from "./model";
import { RefusalCard } from "./RefusalCard";
import { useSay, WaitLine, waitOf } from "./WaitLine";

// A session that worked in trick77/flow (its worktree) and in a clone of
// trick77/ship: gate, merge and release once per repository.
const F = "trick77/flow";
const S = "trick77/ship";

function Card({ c }: { c: Course }) {
  const say = useSay("s1", c, true);
  return <RefusalCard sessionId="s1" course={c} say={say} />;
}

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const span = (s: CourseStep["id"], seq: number, repo?: string): CourseSpan => ({
  step: s,
  seq,
  at: "2026-12-12T08:00:00Z",
  end: "2026-12-12T08:01:00Z",
  ...(repo && { repo }),
});

// Both merged; flow's release as given, ship's release cut by its CI; the
// session may deploy.
const twoRepos = (flowRelease: CourseStep["state"]): Course => ({
  head: "aaaaaaa1111",
  deployable: true,
  steps: [
    step("units", "done"),
    step("code_review", "done"),
    step("gate", "done", { repo: F, commit: "aaaaaaa1111" }),
    step("merge", "done", { repo: F, pr: 300 }),
    step("release", flowRelease, { repo: F }),
    step("gate", "done", { repo: S, commit: "bbbbbbb2222" }),
    step("merge", "done", { repo: S, pr: 130 }),
    step("release", "ci", { repo: S }),
    step("deploy", "pending"),
  ],
  spans: [
    span("units", 10),
    span("code_review", 20),
    span("merge", 30, F),
    span("merge", 40, S),
    ...(flowRelease === "done" ? [span("release", 50, F)] : []),
  ],
  pull: { number: 300, mergedAt: "2026-12-12T08:30:00Z", repo: F },
  pulls: [
    { number: 300, mergedAt: "2026-12-12T08:30:00Z", repo: F },
    { number: 130, mergedAt: "2026-12-12T08:40:00Z", repo: S },
  ],
  ...(flowRelease === "done" && {
    release: { at: "2026-12-12T08:50:00Z", version: "v0.9.1", repo: F },
    releases: [{ at: "2026-12-12T08:50:00Z", version: "v0.9.1", repo: F }],
  }),
});

// View shows the course's wait line as the session view does: what it asks
// from waitOf, its sends through useSay; the session idle.
function View({ c }: { c: Course }) {
  const at = now(
    { status: "idle", course: c, lastActivityAt: "2026-12-12T09:00:00Z" },
    [],
  );
  const say = useSay("s1", c, true);
  const wait = waitOf(c, at, undefined, { idle: true, sending: false });
  return wait ? (
    <WaitLine
      kind={wait.kind}
      sessionId="s1"
      course={c}
      repo={wait.repo}
      offer={wait.offer}
      say={say}
    />
  ) : null;
}

// The fact a step's marker shows.
const t = i18n.getFixedT(null, "course");
const fact = (c: Course, id: CourseStep["id"], repo?: string) =>
  summary(t, stepOf(c, id, repo)!, { course: c });

describe("a course over two repositories", () => {
  it("offers no release once flow is released and ship releases in its CI", () => {
    const c = twoRepos("done");
    expect(current(c)?.id).toBe("deploy");
    const { container } = render(<View c={c} />);
    // No wait line, no release button.
    expect(container.querySelector(".wl")).toBeNull();
    expect(fact(c, "release", S)).toBe("releasing in CI");
    // The deploy waits on ship's CI, not on the owner.
    expect(
      now(
        { status: "idle", course: c, lastActivityAt: "2026-12-12T09:00:00Z" },
        [],
      ),
    ).toMatchObject({ mode: "machine", why: "ci", step: { id: "deploy" } });
    expect(fact(c, "release", F)).toMatch(/^v0\.9\.1\s·\srelease command ok$/);
    // Each merge reads its own repository's pull request.
    expect(fact(c, "merge", F)).toBe("#300 merged");
    expect(fact(c, "merge", S)).toBe("#130 merged");
  });

  it("offers flow's release, named, while ship releases in its CI", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    const c = twoRepos("pending");
    expect(current(c)).toBe(stepOf(c, "release", F));
    const { container } = render(<View c={c} />);
    // The deploy still to come: the chain goes on to it.
    expect(
      screen.getAllByRole("radio").map((r) => r.getAttribute("aria-label")),
    ).toEqual(["through Release", "through Deploy"]);
    expect(container.querySelector(".wl-sub")).toHaveTextContent(
      "releases flow, deploys",
    );
    fireEvent.click(screen.getByRole("radio", { name: "through Release" }));
    fireEvent.click(screen.getByRole("button", { name: "Go" }));
    await waitFor(() => expect(calls).toHaveLength(1));
    // The head is no whole id here: none goes.
    expect(calls[0].body).toMatchObject({
      text: "Release flow",
      go: { through: "release", repo: F },
    });
    expect(calls[0].body).not.toHaveProperty("go.head");
  });

  it("names the repository in the texts and the word, without a head past the first", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    const shipHead = "b".repeat(40);
    const c: Course = {
      steps: [
        step("units", "done"),
        step("gate", "done", { repo: F, commit: "aaaaaaa1111" }),
        step("merge", "done", { repo: F, pr: 300 }),
        step("release", "done", { repo: F }),
        step("gate", "done", { repo: S, commit: "bbbbbbb2222" }),
        step("merge", "pending", { repo: S, commit: shipHead }),
        step("release", "pending", { repo: S }),
      ],
      pull: { number: 300, repo: F },
      pulls: [
        { number: 300, repo: F },
        { number: 130, repo: S },
      ],
      head: "a".repeat(40),
      deployable: true,
    };
    expect(current(c)).toBe(stepOf(c, "merge", S));
    const { container } = render(<View c={c} />);
    expect(container.querySelector(".wl-sub")).toHaveTextContent(
      "merges #130 in ship, releases ship, deploys",
    );
    fireEvent.click(screen.getByRole("button", { name: "Go" }));
    await waitFor(() => expect(calls).toHaveLength(1));
    // Ship's merge commit goes stale with its next fix commit: no head.
    expect(calls[0].body).toMatchObject({
      text: "Merge #130 in ship, release ship and deploy. Stay in this turn until the deploy is done: wait for the release to finish, then deploy.",
      go: { through: "deploy", repo: S },
    });
    expect(calls[0].body).not.toHaveProperty("go.head");
  });

  it("sends the course's head for the first repository", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    const head = "a".repeat(40);
    const c: Course = {
      steps: [
        step("units", "done"),
        step("gate", "done", { repo: F }),
        step("merge", "pending", { repo: F, commit: "c".repeat(40) }),
        step("release", "pending", { repo: F }),
        step("gate", "done", { repo: S }),
        step("merge", "pending", { repo: S }),
      ],
      pulls: [
        { number: 300, repo: F },
        { number: 130, repo: S },
      ],
      head,
    };
    render(<View c={c} />);
    fireEvent.click(screen.getByRole("radio", { name: "through Merge" }));
    fireEvent.click(screen.getByRole("button", { name: "Go" }));
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({
      text: "Merge #300 in flow",
      go: { through: "merge", repo: F, head },
    });
  });

  it("merges a self-releasing repository and deploys after its CI", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    const c: Course = {
      steps: [
        step("units", "done"),
        step("gate", "done", { repo: F }),
        step("merge", "done", { repo: F, pr: 300 }),
        step("release", "done", { repo: F }),
        step("gate", "done", { repo: S }),
        step("merge", "pending", { repo: S }),
        step("release", "pending", { repo: S, selfRelease: true }),
      ],
      pulls: [
        { number: 300, repo: F },
        { number: 130, repo: S },
      ],
      head: "a".repeat(40),
      deployable: true,
    };
    const { container } = render(<View c={c} />);
    expect(
      screen.getAllByRole("radio").map((r) => r.getAttribute("aria-label")),
    ).toEqual(["through Merge", "through Deploy"]);
    expect(container.querySelector(".wl-sub")).toHaveTextContent(
      "merges #130 in ship, CI releases ship, deploys",
    );
    fireEvent.click(screen.getByRole("button", { name: "Go" }));
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({
      text: "Merge #130 in ship and deploy. Stay in this turn until the deploy is done: wait for ship's release in CI to finish, then deploy.",
      go: { through: "deploy", repo: S },
    });
  });

  it("offers Deploy only from the last repository's merge", () => {
    // Neither merged: flow's merge comes first, ship's still to come.
    const c: Course = {
      steps: [
        step("units", "done"),
        step("gate", "done", { repo: F }),
        step("merge", "pending", { repo: F }),
        step("release", "pending", { repo: F }),
        step("gate", "done", { repo: S }),
        step("merge", "pending", { repo: S }),
        step("release", "pending", { repo: S }),
      ],
      pulls: [
        { number: 300, repo: F },
        { number: 130, repo: S },
      ],
      deployable: true,
    };
    expect(current(c)).toBe(stepOf(c, "merge", F));
    const first = render(<View c={c} />);
    const picks = () =>
      screen.getAllByRole("radio").map((r) => r.getAttribute("aria-label"));
    expect(picks()).toEqual(["through Merge", "through Release"]);
    // The chain opens through what remains of it.
    expect(
      screen.getByRole("radio", { name: "through Release" }),
    ).toHaveAttribute("aria-checked", "true");
    expect(first.container.querySelector(".wl-sub")).toHaveTextContent(
      "merges #300 in flow, releases flow",
    );
    first.unmount();
    // flow merged and released: ship's merge is the last, Deploy comes in.
    const last: Course = {
      ...c,
      steps: c.steps.map((s) =>
        s.repo === F && (s.id === "merge" || s.id === "release")
          ? { ...s, state: "done" }
          : s,
      ),
    };
    expect(current(last)).toBe(stepOf(last, "merge", S));
    render(<View c={last} />);
    expect(picks()).toEqual([
      "through Merge",
      "through Release",
      "through Deploy",
    ]);
  });

  it("sends today's texts through Merge and Release with several repositories", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    const c: Course = {
      steps: [
        step("gate", "done", { repo: F, commit: "a" }),
        step("merge", "done", { repo: F, pr: 300 }),
        step("release", "done", { repo: F }),
        step("gate", "done", { repo: S, commit: "b" }),
        step("merge", "pending", { repo: S }),
        step("release", "pending", { repo: S }),
      ],
      pulls: [
        { number: 300, repo: F },
        { number: 130, repo: S },
      ],
    };
    const { container } = render(<View c={c} />);
    expect(container.querySelector(".wl-sub")).toHaveTextContent(
      "merges #130 in ship, releases ship",
    );
    fireEvent.click(screen.getByRole("radio", { name: "through Merge" }));
    expect(container.querySelector(".wl-sub")).toHaveTextContent(
      "merges #130 in ship · release waits on you again",
    );
    fireEvent.click(screen.getByRole("button", { name: "Go" }));
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({
      text: "Merge #130 in ship",
      go: { through: "merge", repo: S },
    });
  });

  it("asks for the deploy once both releases are out, as now() waits there", () => {
    const c: Course = {
      ...twoRepos("done"),
      steps: twoRepos("done").steps.map((s) =>
        s.id === "release" ? { ...s, state: "done" as const } : s,
      ),
    };
    expect(
      now(
        { status: "idle", course: c, lastActivityAt: "2026-12-12T09:00:00Z" },
        [],
      ),
    ).toMatchObject({ mode: "you", why: "stopped", step: { id: "deploy" } });
    render(<View c={c} />);
    expect(screen.getByRole("button", { name: "Deploy" })).toBeEnabled();
  });

  it("leaves a repository's gate as it is while another's merge is still to come", () => {
    const c: Course = {
      steps: [
        step("gate", "done", { repo: F, commit: "a" }),
        step("merge", "pending", { repo: F }),
        step("release", "pending", { repo: F }),
        step("gate", "done", { repo: S, commit: "b" }),
        step("merge", "pending", { repo: S }),
        step("release", "pending", { repo: S }),
      ],
    };
    expect(shownSteps(c).map((s) => s.state)).toEqual(
      c.steps.map((s) => s.state),
    );
  });

  it("lets ship's refused HEAD through, not flow's", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/course/override": new Response(null, {
        status: 204,
      }),
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    const c: Course = {
      head: "aaaaaaa1111",
      steps: [
        step("code_review", "done", { commit: "aaaaaaa1111" }),
        step("gate", "done", { repo: F, commit: "aaaaaaa1111" }),
        step("merge", "pending", { repo: F }),
        step("release", "pending", { repo: F }),
        step("gate", "missing", { repo: S }),
        step("merge", "refused", { repo: S, commit: "bbbbbbb2222" }),
        step("release", "pending", { repo: S }),
      ],
    };
    render(<Card c={c} />);
    expect(
      screen.getByText("Merge in ship refused: 1 stamp missing for bbbbbbb"),
    ).toBeInTheDocument();
    expect(screen.getByText("Gate: not passed on bbbbbbb")).toBeInTheDocument();
    fireEvent.click(
      screen.getByRole("button", { name: "Merge anyway, once for bbbbbbb" }),
    );
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(calls[0].body).toEqual({ head: "bbbbbbb2222" });
    expect(calls[1].body).toMatchObject({
      text: "I let bbbbbbb in ship through Flow's merge guard. Run the merge again.",
    });
  });

  it("names the repository on a refused merge of ship whose HEAD is not known", () => {
    const c: Course = {
      head: "aaaaaaa1111",
      steps: [
        step("code_review", "done", { commit: "aaaaaaa1111" }),
        step("gate", "done", { repo: F, commit: "aaaaaaa1111" }),
        step("merge", "pending", { repo: F }),
        step("release", "pending", { repo: F }),
        step("gate", "missing", { repo: S }),
        step("merge", "refused", { repo: S }),
        step("release", "pending", { repo: S }),
      ],
    };
    render(<Card c={c} />);
    expect(
      screen.getByText("Merge in ship refused: 1 stamp missing"),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Gate: not passed on ship's HEAD"),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Merge anyway/ })).toBeNull();
  });
});

describe("a course over one repository", () => {
  it("shows no repository and offers the plain release", () => {
    const c: Course = {
      steps: [
        step("gate", "done", { commit: "a" }),
        step("merge", "done", { pr: 20 }),
        step("release", "pending"),
      ],
    };
    render(<View c={c} />);
    expect(screen.getByRole("button", { name: "Release" })).toBeEnabled();
  });
});
