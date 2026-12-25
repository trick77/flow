import { render, screen, within } from "@testing-library/react";

import type { Signal } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { project } from "../test/schedules";
import { json, routeFetch } from "../test/routeFetch";
import { detail, finding, signal } from "../test/signals";
import { SignalDetailPage } from "./SignalDetailPage";

const en = resources.en.signals;

const projects = [project("pa", "alpha")];

function renderPage(s: Signal) {
  routeFetch({ [`GET /api/signals/${s.id}`]: json(200, detail(s)) });
  return render(
    <SignalDetailPage
      signalId={s.id}
      signals={[s]}
      loaded
      error={null}
      projects={projects}
      onReload={vi.fn()}
      onList={vi.fn()}
      onOpenSession={vi.fn()}
    />,
  );
}

const bodyRows = () =>
  screen.getAllByRole("row").filter((r) => r.closest("tbody"));

describe("SignalDetailPage", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("shows one row per folded finding with all its images", async () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    const loom = ["loom", "loom-sandbox", "loom-sidecars"].map((img) =>
      finding({
        repo: "trick77/loom",
        image: `ghcr.io/trick77/${img}`,
        vulnId: "CVE-2026-133245",
        level: "now",
        ecosystem: "npm",
        package: "parse5",
        version: "7.3.0",
        fixedIn: "8.1.1",
        running: "0.15.15",
      }),
    );
    renderPage(signal({ id: "sig1", repo: "trick77/loom", findings: loom }));
    await screen.findByText("1 delivery");

    const rows = bodyRows();
    expect(rows).toHaveLength(1);
    const row = rows[0];
    expect(row).toHaveTextContent("ghcr.io/trick77/loom");
    expect(row).toHaveTextContent("ghcr.io/trick77/loom-sandbox");
    expect(row).toHaveTextContent("ghcr.io/trick77/loom-sidecars");
    expect(row).toHaveTextContent("0.15.15");

    const title = screen.getByRole("heading", { level: 1 });
    expect(title).toHaveTextContent("1 finding");
    expect(title).not.toHaveTextContent("1 findings");
    expect(title).not.toHaveTextContent("3 findings");
    expect(
      screen.getByRole("columnheader", { name: en.colAffected }),
    ).toBeInTheDocument();
    expect(errors).not.toHaveBeenCalled();
    errors.mockRestore();
  });

  it("shows an image without a running version and an en dash for a missing image", async () => {
    const rowsIn = [
      finding({
        vulnId: "CVE-1",
        package: "p",
        version: "1.0.0",
        fixedIn: "1.0.1",
        image: "ghcr.io/trick77/loom",
        running: "",
      }),
      finding({
        vulnId: "CVE-2",
        package: "q",
        version: "2.0.0",
        fixedIn: "2.0.1",
        image: "",
        running: "1.2.3",
      }),
    ];
    renderPage(signal({ id: "sig1", findings: rowsIn }));
    await screen.findByText("1 delivery");

    const rows = bodyRows();
    expect(rows).toHaveLength(2);
    const first = within(rows[0]);
    expect(first.getByText("ghcr.io/trick77/loom")).toBeInTheDocument();
    expect(rows[0].querySelector(".run")).toBeNull();
    const second = within(rows[1]);
    expect(second.getByText("–")).toBeInTheDocument();
    expect(second.getByText("1.2.3")).toBeInTheDocument();
  });

  it("explains each vulnerability once, below its rows, as soon as Radar has", async () => {
    const before = signal({
      id: "sig1",
      findings: [
        finding({ vulnId: "CVE-1", package: "p" }),
        finding({ vulnId: "CVE-2", package: "q" }),
        finding({ vulnId: "CVE-1", package: "r" }),
      ],
    });
    const plain = "The parser can be tricked.";
    routeFetch({
      "GET /api/signals/sig1": [
        json(200, detail(before)),
        json(200, detail(before, undefined, [{ vulnId: "CVE-1", plain }])),
      ],
    });
    const page = (s: Signal) => (
      <SignalDetailPage
        signalId="sig1"
        signals={[s]}
        loaded
        error={null}
        projects={projects}
        onReload={vi.fn()}
        onList={vi.fn()}
        onOpenSession={vi.fn()}
      />
    );
    const { rerender } = render(page(before));
    await screen.findByText("1 delivery");
    expect(bodyRows()).toHaveLength(3);

    // The stream's signal.updated replaces the list's entry.
    rerender(page({ ...before }));
    expect(await screen.findByText(plain)).toBeInTheDocument();
    const rows = bodyRows();
    expect(rows).toHaveLength(4);
    ["CVE-1", "CVE-1", plain, "CVE-2"].forEach((text, i) =>
      expect(rows[i]).toHaveTextContent(text),
    );
  });
});
