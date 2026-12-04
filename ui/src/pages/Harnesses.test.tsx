import { act, render, screen, within } from "@testing-library/react";

import type { Harness } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { Harnesses } from "./Harnesses";

const en = resources.en.settings;
const errors = resources.en.errors;
const sep = String.fromCharCode(0x2002) + "·" + String.fromCharCode(0x2002);

const checkedAt = "2026-12-04T14:05:00Z";

const claude: Harness = {
  id: "claude",
  name: "Claude Code",
  pinned: "2.1.336",
  latest: "2.1.340",
  checkedAt,
  updateAvailable: true,
  outdatedProjects: ["demo", "mem-a", "realtest"],
  sdkVersion: "0.3.336",
};

const opencode: Harness = {
  id: "opencode",
  name: "OpenCode",
  pinned: "1.4.0",
  latest: "1.4.0",
  checkedAt,
  updateAvailable: false,
  outdatedProjects: [],
};

async function renderList(answer: Response) {
  routeFetch({ "GET /api/harnesses": answer });
  await act(async () => {
    render(<Harnesses />);
  });
}

function row(name: string): HTMLElement {
  return screen.getByText(name).closest(".conn-row") as HTMLElement;
}

describe("Harnesses", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("says it is checking until the list arrives", async () => {
    let answer: (r: Response) => void = () => {};
    vi.stubGlobal(
      "fetch",
      vi.fn(() => new Promise<Response>((resolve) => (answer = resolve))),
    );
    await act(async () => {
      render(<Harnesses />);
    });
    expect(screen.getByRole("status")).toHaveTextContent(en.harnessesLoading);
    await act(async () => {
      answer(json(200, [opencode]));
    });
    expect(screen.queryByText(en.harnessesLoading)).not.toBeInTheDocument();
    expect(row("OpenCode")).toBeInTheDocument();
  });

  it("shows an available update and which sandboxes are outdated", async () => {
    await renderList(json(200, [claude]));
    const r = row("Claude Code");
    const lines = [...r.querySelectorAll(".ds")].map((d) => d.textContent);
    expect(lines).toEqual([
      [
        "Pinned 2.1.336",
        "Agent SDK 0.3.336",
        "checked " + formatDateTime(new Date(checkedAt)),
      ].join(sep),
      "Rebuild: demo, mem-a, realtest",
    ]);
    const pills = within(r).getAllByRole("status");
    expect(pills.map((p) => p.textContent)).toEqual([
      "Update 2.1.340 available",
      "3 sandboxes outdated",
    ]);
    expect(pills[0]).toHaveClass("pill-sun");
    expect(pills[1]).toHaveClass("pill-sun");
    expect(pills[1]).toHaveAttribute("title", "Rebuild: demo, mem-a, realtest");
  });

  it("says one sandbox in the singular", async () => {
    await renderList(json(200, [{ ...claude, outdatedProjects: ["demo"] }]));
    const pill = within(row("Claude Code")).getByText("1 sandbox outdated");
    expect(pill).toHaveAttribute("title", "Rebuild: demo");
    expect(within(row("Claude Code")).getByText("Rebuild: demo")).toHaveClass(
      "ds",
    );
  });

  it("shows an up-to-date harness without an outdated pill", async () => {
    await renderList(json(200, [opencode]));
    const r = row("OpenCode");
    expect([...r.querySelectorAll(".ds")].map((d) => d.textContent)).toEqual([
      ["Pinned 1.4.0", "checked " + formatDateTime(new Date(checkedAt))].join(
        sep,
      ),
    ]);
    const pills = within(r).getAllByRole("status");
    expect(pills).toHaveLength(1);
    expect(pills[0]).toHaveTextContent(en.harnessCurrent);
    expect(pills[0]).toHaveClass("pill-ok");
  });

  it("says when the upstream check failed", async () => {
    const { latest: _l, checkedAt: _c, ...unchecked } = opencode;
    await renderList(json(200, [unchecked]));
    const r = row("OpenCode");
    expect(r.querySelector(".ds")?.textContent).toBe(
      ["Pinned 1.4.0", en.harnessCheckFailed].join(sep),
    );
    const pill = within(r).getByRole("status");
    expect(pill).toHaveTextContent(en.harnessUnknown);
    expect(pill).toHaveClass("pill-mute");
  });

  it("shows why the list failed", async () => {
    await renderList(json(500, { code: "internal" }));
    expect(screen.getByRole("alert")).toHaveTextContent(
      `${en.harnessesLoadFailed} ${errors.internal}`,
    );
  });
});
