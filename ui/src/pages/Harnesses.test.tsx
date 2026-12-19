import { act, render, screen } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { Harnesses } from "./Harnesses";

const en = resources.en.settings;
const errors = resources.en.errors;

async function renderList(answer: Response) {
  routeFetch({ "GET /api/harnesses": answer });
  await act(async () => {
    render(<Harnesses />);
  });
}

describe("Harnesses", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("shows an available update and an outdated sandbox", async () => {
    await renderList(
      json(200, [
        {
          id: "claude",
          name: "Claude Code",
          pinned: "2.1.336",
          latest: "2.1.340",
          checkedAt: "2026-12-04T14:05:00Z",
          updateAvailable: true,
          outdated: true,
        },
      ]),
    );
    expect(screen.getByText("Update 2.1.340 available")).toBeInTheDocument();
    expect(screen.getByText(en.harnessOutdated)).toBeInTheDocument();
    expect(screen.queryByText(en.harnessUpdateHint)).not.toBeInTheDocument();
    expect(screen.queryByText(en.harnessRebuild)).not.toBeInTheDocument();
  });

  it("takes the outdated pill down once the sandbox is rebuilt", async () => {
    const claude = {
      id: "claude",
      name: "Claude Code",
      pinned: "2.1.336",
      updateAvailable: false,
    };
    routeFetch({
      "GET /api/harnesses": [
        json(200, [{ ...claude, outdated: true }]),
        json(500, { code: "internal" }),
        json(200, [{ ...claude, outdated: false }]),
      ],
    });
    const { rerender } = render(<Harnesses sandbox={{ state: "warm" }} />);
    await screen.findByText(en.harnessOutdated);
    // A failed read keeps the list shown.
    await act(async () => rerender(<Harnesses sandbox={{ state: "setup" }} />));
    expect(screen.getByText(en.harnessOutdated)).toBeInTheDocument();
    await act(async () => rerender(<Harnesses sandbox={{ state: "warm" }} />));
    expect(screen.queryByText(en.harnessOutdated)).toBeNull();
    expect(screen.getByText("Claude Code")).toBeInTheDocument();
  });

  it("shows why the list failed", async () => {
    await renderList(json(500, { code: "internal" }));
    expect(screen.getByRole("alert")).toHaveTextContent(
      `${en.harnessesLoadFailed} ${errors.internal}`,
    );
  });
});
