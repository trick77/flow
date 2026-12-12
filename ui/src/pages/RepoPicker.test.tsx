import { act, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";

import type { GitHubRepo } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { json, routeFetch, type FetchCall } from "../test/routeFetch";
import { RepoPicker, SEARCH_DELAY_MS, type ChosenRepo } from "./RepoPicker";

const en = resources.en.projects;
const errors = resources.en.errors;

const repo = (
  fullName: string,
  locked = false,
  description?: string,
): GitHubRepo => ({
  fullName,
  defaultBranch: "main",
  private: locked,
  description,
});

const items = [
  repo("octo/app", true, "The app"),
  repo("octo/site"),
  repo("octo/docs", false, "Docs"),
];

// filtered answers the list as the server would: by owner/name or
// description.
const filtered = (all: GitHubRepo[]) => (c: FetchCall) => {
  const q = (
    new URL(c.url, "http://x").searchParams.get("query") ?? ""
  ).toLowerCase();
  return json(200, {
    items: all.filter(
      (r) =>
        r.fullName.toLowerCase().includes(q) ||
        (r.description ?? "").toLowerCase().includes(q),
    ),
  });
};

function Harness({
  start = [],
  onDisconnected = () => {},
}: {
  start?: ChosenRepo[];
  onDisconnected?: () => void;
}) {
  const [chosen, setChosen] = useState(start);
  return (
    <>
      <span id="lbl">{en.repos}</span>
      <RepoPicker
        chosen={chosen}
        onAdd={(r) => setChosen((c) => [...c, r])}
        onRemove={(f) => setChosen((c) => c.filter((x) => x.fullName !== f))}
        onDisconnected={onDisconnected}
        labelId="lbl"
      />
      <output data-testid="chosen">
        {chosen.map((c) => `${c.fullName}${c.locked ? "*" : ""}`).join(",")}
      </output>
    </>
  );
}

const chosen = () => screen.getByTestId("chosen").textContent;
const search = () => screen.getByRole("combobox", { name: en.repoSearch });
const options = () => screen.queryAllByRole("option");
const wait = (ms: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });

async function openPicker() {
  await act(async () => {
    fireEvent.click(
      screen.getByRole("button", {
        name: /Choose repositories|Add a repository/,
      }),
    );
  });
  await wait(1);
}

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("RepoPicker", () => {
  it("lists with a lock on the ones not public and picks by keyboard", async () => {
    routeFetch({ "GET /api/github/repos": filtered(items) });
    render(<Harness />);
    await openPicker();
    expect(options()).toHaveLength(3);
    expect(screen.getAllByRole("img", { name: en.repoNotPublic })).toHaveLength(
      1,
    );
    const s = search();
    fireEvent.keyDown(s, { key: "Enter" });
    expect(chosen()).toBe("octo/app*");
    fireEvent.keyDown(s, { key: "End" });
    fireEvent.keyDown(s, { key: "Enter" });
    expect(chosen()).toBe("octo/app*,octo/docs");
    fireEvent.keyDown(s, { key: "Backspace" });
    expect(chosen()).toBe("octo/app*");
    fireEvent.keyDown(s, { key: "Escape" });
    expect(screen.queryByRole("listbox")).toBeNull();
  });

  it("filters the list here and adds one by name", async () => {
    const calls = routeFetch({ "GET /api/github/repos": filtered(items) });
    render(<Harness />);
    await openPicker();
    fireEvent.change(search(), { target: { value: "sit" } });
    fireEvent.keyDown(search(), { key: "Enter" });
    expect(chosen()).toBe("octo/site");
    fireEvent.change(search(), {
      target: { value: "https://github.com/cli/cli" },
    });
    fireEvent.click(screen.getByRole("option", { name: "Add cli/cli" }));
    expect(chosen()).toBe("octo/site,cli/cli");
    expect(calls.map((c) => c.url)).toEqual(["/api/github/repos"]);
  });

  it("shows one the server would refuse and does not add it", async () => {
    routeFetch({
      "GET /api/github/repos": json(200, {
        items: [repo("octo/.github"), repo("fork/app"), repo("octo/app")],
      }),
    });
    render(<Harness start={[{ fullName: "octo/app", locked: false }]} />);
    await openPicker();
    const [dot, fork] = options();
    expect(dot).toHaveAttribute("aria-disabled", "true");
    fireEvent.click(dot);
    fireEvent.click(fork);
    expect(chosen()).toBe("octo/app");
  });

  it("searches a capped list on the server", async () => {
    const capped = Array.from({ length: 1000 }, (_, i) =>
      repo(`o/r${String(i).padStart(4, "0")}`),
    );
    const calls = routeFetch({
      "GET /api/github/repos": (c) =>
        c.url.includes("query=")
          ? filtered([...capped, repo("o/far-away")])(c)
          : json(200, { items: capped }),
    });
    render(<Harness />);
    await openPicker();
    fireEvent.change(search(), { target: { value: "far" } });
    await wait(SEARCH_DELAY_MS + 10);
    expect(calls.map((c) => c.url)).toEqual([
      "/api/github/repos",
      "/api/github/repos?query=far",
    ]);
    expect(options().map((o) => o.textContent)).toEqual(["o/far-away"]);
  });

  it("shows a failed list with a retry", async () => {
    routeFetch({
      "GET /api/github/repos": [
        json(502, { code: "upstream" }),
        json(200, { items }),
      ],
    });
    render(<Harness />);
    await openPicker();
    expect(screen.getByRole("alert")).toHaveTextContent(errors.upstream);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: en.repoRetry }));
    });
    await wait(1);
    expect(options()).toHaveLength(3);
  });

  it("hands a lost connection to the form", async () => {
    routeFetch({
      "GET /api/github/repos": json(409, { code: "github_not_connected" }),
    });
    const lost = vi.fn();
    render(<Harness onDisconnected={lost} />);
    await openPicker();
    expect(lost).toHaveBeenCalled();
  });

  it("removes a chip by its button", () => {
    routeFetch({ "GET /api/github/repos": json(200, { items }) });
    render(
      <Harness
        start={[
          { fullName: "a/one", locked: true },
          { fullName: "a/two", locked: false },
        ]}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Remove a/one" }));
    expect(chosen()).toBe("a/two");
  });
});
