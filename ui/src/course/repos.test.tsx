import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { Course, CourseSpan, CourseStep } from "../api/types.gen";
import { json, routeFetch } from "../test/routeFetch";
import type { TimelineItem } from "../timeline/fold";
import { CourseLine } from "./CourseLine";
import { current, now, shownSteps, stepOf } from "./model";
import { RefusalCard } from "./RefusalCard";
import { resultOf } from "./results";
import { Stations } from "./Stations";
import { useSay, WaitLine, waitOf } from "./WaitLine";

// A session that worked in trick77/flow (its worktree) and in a clone of
// trick77/ship: gate, merge and release once per repository.
const F = "trick77/flow";
const S = "trick77/ship";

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

// Both merged; flow's release as given, ship's release cut by its CI.
const twoRepos = (flowRelease: CourseStep["state"]): Course => ({
  head: "aaaaaaa1111",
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

const nothing = (item: TimelineItem) => <div key={item.key}>{item.key}</div>;

// View shows the course as the session view does: stations, results, the
// wait line from waitOf, its sends through useSay; the session idle.
function View({ c }: { c: Course }) {
  const at = now(
    { status: "idle", course: c, lastActivityAt: "2026-12-12T09:00:00Z" },
    [],
  );
  const say = useSay("s1", c, true);
  return (
    <Stations
      course={c}
      items={[]}
      renderItem={nothing}
      now={at}
      result={(st) => resultOf(st, { sessionId: "s1", course: c })}
      wait={(st) => {
        const kind = waitOf(st, c, at, { idle: true, sending: false });
        return (
          kind && (
            <WaitLine
              kind={kind}
              sessionId="s1"
              course={c}
              repo={st.step.repo}
              say={say}
            />
          )
        );
      }}
    />
  );
}

const station = (name: string) =>
  screen.getByRole("button", { name: new RegExp(`^${name}: `) });

describe("a course over two repositories", () => {
  it("offers no release once flow is released and ship releases in its CI", () => {
    const c = twoRepos("done");
    expect(current(c)?.id).toBe("deploy");
    const { container } = render(<View c={c} />);
    // No wait line, no release button (the station rows aside).
    expect(container.querySelector(".wl")).toBeNull();
    expect(
      screen.queryByRole("button", { name: /^Release\b[^:]*$/ }),
    ).toBeNull();
    // Grouped under each repository's name.
    expect(
      [...container.querySelectorAll(".st-repo")].map((n) => n.textContent),
    ).toEqual(["flow", "ship"]);
    expect(station("Release ship")).toHaveAccessibleName(
      "Release ship: releasing in CI",
    );
    expect(station("Release ship").closest("li")).toHaveClass("ci");
    // The deploy waits on ship's CI, not on the owner.
    expect(station("Deploy").closest("li")).not.toHaveClass("st-wait");
    expect(
      now(
        { status: "idle", course: c, lastActivityAt: "2026-12-12T09:00:00Z" },
        [],
      ),
    ).toMatchObject({ mode: "machine", why: "ci", step: { id: "deploy" } });
    expect(station("Release flow")).toHaveAccessibleName(
      /^Release flow: v0\.9\.1\s·\srelease command ok$/,
    );
    // Each merge reads its own repository's pull request.
    expect(station("Merge flow")).toHaveAccessibleName(
      "Merge flow: #300 merged",
    );
    expect(station("Merge ship")).toHaveAccessibleName(
      "Merge ship: #130 merged",
    );
  });

  it("offers flow's release, named, while ship releases in its CI", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    const c = twoRepos("pending");
    expect(current(c)).toBe(stepOf(c, "release", F));
    render(<View c={c} />);
    const btn = screen.getByRole("button", { name: "Release flow" });
    expect(screen.getAllByRole("button", { name: /^Release/ })).toHaveLength(3); // the button and the two station rows
    fireEvent.click(btn);
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({ text: "Release flow" });
  });

  it("names the repository on the merge buttons", () => {
    const c: Course = {
      steps: [
        step("units", "done"),
        step("gate", "done", { repo: F, commit: "aaaaaaa1111" }),
        step("merge", "done", { repo: F, pr: 300 }),
        step("release", "done", { repo: F }),
        step("gate", "done", { repo: S, commit: "bbbbbbb2222" }),
        step("merge", "pending", { repo: S }),
        step("release", "pending", { repo: S }),
      ],
      pull: { number: 300, repo: F },
      pulls: [
        { number: 300, repo: F },
        { number: 130, repo: S },
      ],
    };
    expect(current(c)).toBe(stepOf(c, "merge", S));
    render(<View c={c} />);
    expect(
      screen.getByRole("button", { name: "Merge #130, then release ship" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Merge #130 in ship" }),
    ).toBeInTheDocument();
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

  it("names the repository in the sidebar line and keeps a bar per step", () => {
    const c = twoRepos("done");
    c.steps[5] = step("gate", "stale", { repo: S });
    const { container } = render(<CourseLine course={c} />);
    expect(container).toHaveTextContent("Gate ship: stale");
    expect(container.querySelectorAll(".cs-minis i")).toHaveLength(9);
  });

  it("marks the step bars live only for a live session", () => {
    const c = twoRepos("done");
    const archived = render(<CourseLine course={c} />);
    expect(archived.container.querySelector(".cs-minis")).not.toHaveClass(
      "live",
    );
    archived.unmount();
    const { container } = render(<CourseLine course={c} live />);
    expect(container.querySelector(".cs-minis")).toHaveClass("live");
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
    render(<RefusalCard sessionId="s1" course={c} />);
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
    render(<RefusalCard sessionId="s1" course={c} />);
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
    const { container } = render(<View c={c} />);
    expect(container.querySelector(".st-repo")).toBeNull();
    expect(screen.getByRole("button", { name: "Release" })).toBeEnabled();
    expect(station("Release")).toHaveAccessibleName(/^Release: /);
  });
});
