import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { Signal } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { project } from "../test/schedules";
import { json, routeFetch } from "../test/routeFetch";
import { finding, signal } from "../test/signals";
import { SignalsPage } from "./SignalsPage";

const en = resources.en.signals;

const projects = [project("pa", "alpha"), project("pb", "beta")];

// The rows: one per state the mock shows.
const running: Signal = signal({
  id: "sig-run",
  repo: "trick77/trakk",
  status: "running",
  progress: { planCheckAt: "2026-12-19T13:45:00Z" },
});
const failed: Signal = signal({
  id: "sig-fail",
  repo: "trick77/ship",
  projectName: "beta",
  projectId: "pb",
  status: "failed",
  attention: true,
  error: "Gate red after the bump.",
});
const unmatched: Signal = signal({
  id: "sig-none",
  repo: "trick77/foo",
  projectId: undefined,
  projectName: undefined,
  sessionId: undefined,
  status: "unmatched",
  attention: true,
});
const fixed: Signal = signal({
  id: "sig-fixed",
  repo: "trick77/scener",
  status: "changed",
  progress: {
    planCheckAt: "2026-12-19T11:24:00Z",
    buildingAt: "2026-12-19T11:27:00Z",
    gateAt: "2026-12-19T11:35:00Z",
    deployedAt: "2026-12-19T11:56:00Z",
  },
  summary: "Fixed and deployed v0.7.4.",
});
const nothing: Signal = signal({
  id: "sig-nothing",
  repo: "trick77/radar",
  status: "nothing",
  summary: "Nothing to do: fix already on master.",
});

const all = [running, failed, unmatched, fixed, nothing];

function renderPage(signals: Signal[] = all) {
  const onReload = vi.fn();
  const onOpen = vi.fn();
  const onOpenSession = vi.fn();
  render(
    <SignalsPage
      signals={signals}
      loaded
      error={null}
      projects={projects}
      onReload={onReload}
      onOpen={onOpen}
      onOpenSession={onOpenSession}
    />,
  );
  return { onReload, onOpen, onOpenSession };
}

const row = (repo: string) =>
  screen.getByText(repo, { selector: ".repo" }).closest("li")!;

const tab = (label: string) =>
  screen.getAllByRole("tab").find((b) => b.textContent?.startsWith(label))!;

describe("SignalsPage", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("counts the tabs and filters the rows by them", () => {
    renderPage();
    // Open: the one running and the two that count on the owner.
    expect(tab(en.tabOpen)).toHaveTextContent(en.tabOpen);
    expect(tab(en.tabOpen)).toHaveTextContent("3");
    expect(tab(en.tabDone)).toHaveTextContent("2");
    expect(tab(en.tabAll)).toHaveTextContent("5");
    const list = screen.getByRole("list", { name: en.title });
    expect(within(list).getAllByRole("listitem")).toHaveLength(3);

    fireEvent.click(tab(en.tabDone));
    expect(
      within(screen.getByRole("list", { name: en.title }))
        .getAllByRole("listitem")
        .map((li) => li.textContent),
    ).toEqual([
      expect.stringContaining("trick77/scener"),
      expect.stringContaining("trick77/radar"),
    ]);
    fireEvent.click(tab(en.tabAll));
    expect(
      within(screen.getByRole("list", { name: en.title })).getAllByRole(
        "listitem",
      ),
    ).toHaveLength(5);
  });

  it("shows a row per state as the mock does", () => {
    renderPage();
    fireEvent.click(tab(en.tabAll));
    // Running: the pill is the step the run is at, its session one click away.
    const run = row("trick77/trakk");
    expect(
      within(run).getByText(en.stepBuild, { selector: ".sig-pill" }),
    ).toBeInTheDocument();
    expect(
      within(run).getByRole("button", { name: en.openSession }),
    ).toBeInTheDocument();
    expect(within(run).queryByText(en.acknowledge)).toBeNull();

    // Failed: its error and Acknowledge.
    const bad = row("trick77/ship");
    expect(
      within(bad).getByText(en.statusFailed, { selector: ".sig-pill" }),
    ).toBeInTheDocument();
    expect(bad.querySelector(".sig-note")).toHaveTextContent(
      "Gate red after the bump.",
    );
    expect(
      within(bad).getByRole("button", { name: en.acknowledge }),
    ).toBeInTheDocument();

    // No project holds the repository: no session was started.
    const none = row("trick77/foo");
    expect(none.querySelector(".sig-head")).toHaveTextContent(en.noProject);
    expect(
      within(none).getByText(en.statusNoProject, { selector: ".sig-pill" }),
    ).toBeInTheDocument();
    expect(
      within(none).queryByRole("button", { name: en.openSession }),
    ).toBeNull();

    // Fixed and deployed, and one with nothing to do: over, no Acknowledge.
    const done = row("trick77/scener");
    expect(
      within(done).getByText(en.statusFixed, { selector: ".sig-pill" }),
    ).toBeInTheDocument();
    expect(within(done).queryByText(en.acknowledge)).toBeNull();
    expect(
      within(row("trick77/radar")).getByText(en.statusNothing, {
        selector: ".sig-pill",
      }),
    ).toBeInTheDocument();
  });

  it("turns a running signal's pill gold while its session waits", () => {
    renderPage([
      running,
      { ...running, id: "sig-wait", repo: "trick77/loom", waiting: true },
    ]);
    const pill = (repo: string) =>
      within(row(repo)).getByText(en.stepBuild, { selector: ".sig-pill" });
    expect(pill("trick77/trakk")).toHaveClass("pill-run");
    expect(pill("trick77/loom")).toHaveClass("pill-sun");
  });

  it("shows the lead finding and how many more there are", () => {
    renderPage([
      signal({
        findings: [
          {
            repo: "trick77/trakk",
            image: "ghcr.io/trick77/trakk",
            productId: "pr1",
            vulnId: "GO-2026-4123",
            level: "now",
            triggers: [],
            ecosystem: "Go",
            package: "golang.org/x/net",
            version: "0.30.0",
            fixedIn: "0.31.0",
            running: "0.7.3",
            url: "https://radar.example/vulns/GO-2026-4123",
          },
          {
            repo: "trick77/trakk",
            image: "ghcr.io/trick77/trakk",
            productId: "pr1",
            vulnId: "CVE-2026-1234",
            level: "soon",
            triggers: [],
            ecosystem: "npm",
            package: "vite",
            version: "6.0.3",
            fixedIn: "6.0.9",
            running: "0.7.3",
            url: "https://radar.example/vulns/CVE-2026-1234",
          },
        ],
      }),
    ]);
    const find = row("trick77/trakk").querySelector(".sig-find")!;
    expect(find.querySelector(".lvl")).toHaveTextContent(en.levelNow);
    expect(find.querySelector(".txt")).toHaveTextContent(
      "GO-2026-4123 · golang.org/x/net 0.30.0 → 0.31.0",
    );
    expect(find.querySelector(".imgs")).toBeNull();
    expect(find.querySelector(".more")).toHaveTextContent("+1 more");
  });

  it("folds findings fixed the same way over their images", () => {
    const loom = finding({
      repo: "trick77/loom",
      vulnId: "CVE-2026-133245",
      level: "now",
      ecosystem: "npm",
      package: "parse5",
      version: "7.3.0",
      fixedIn: "8.1.1",
      running: "0.15.15",
    });
    renderPage([
      signal({
        repo: "trick77/loom",
        findings: [
          { ...loom, image: "ghcr.io/trick77/loom" },
          { ...loom, image: "ghcr.io/trick77/loom-sandbox" },
          { ...loom, image: "ghcr.io/trick77/loom-sidecars" },
        ],
      }),
    ]);
    const find = row("trick77/loom").querySelector(".sig-find")!;
    expect(find.querySelector(".imgs")).toHaveTextContent("3 images");
    expect(find.querySelector(".txt")).not.toHaveTextContent("images");
    expect(find.querySelector(".more")).toBeNull();
  });

  it("opens the signal clicked", () => {
    const { onOpen } = renderPage();
    fireEvent.click(tab(en.tabAll));
    fireEvent.click(row("trick77/scener").querySelector(".sig-main")!);
    expect(onOpen).toHaveBeenCalledWith("sig-fixed");
  });

  it("acknowledges a signal and reloads the list", async () => {
    const calls = routeFetch({
      "POST /api/signals/sig-fail/acknowledge": json(204),
    });
    const { onReload } = renderPage();
    fireEvent.click(
      within(row("trick77/ship")).getByRole("button", {
        name: en.acknowledge,
      }),
    );
    await waitFor(() => expect(onReload).toHaveBeenCalled());
    expect(calls.map((c) => c.url)).toEqual([
      "/api/signals/sig-fail/acknowledge",
    ]);
  });

  it("says why a signal was not acknowledged", async () => {
    routeFetch({
      "POST /api/signals/sig-fail/acknowledge": json(503, {
        code: "sandbox_unavailable",
      }),
    });
    renderPage();
    fireEvent.click(
      within(row("trick77/ship")).getByRole("button", {
        name: en.acknowledge,
      }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      `${en.ackFailed} ${resources.en.errors.sandbox_unavailable}`,
    );
  });

  it("says what an empty list means", () => {
    renderPage([]);
    expect(screen.getByText(en.empty)).toBeInTheDocument();
  });

  it("says when the list could not be loaded", () => {
    render(
      <SignalsPage
        signals={[]}
        loaded={false}
        error="sandbox_unavailable"
        projects={projects}
        onReload={vi.fn()}
        onOpen={vi.fn()}
        onOpenSession={vi.fn()}
      />,
    );
    expect(screen.getByRole("alert")).toHaveTextContent(
      `${en.loadFailed} ${resources.en.errors.sandbox_unavailable}`,
    );
  });
});
