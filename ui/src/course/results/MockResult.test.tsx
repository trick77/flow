import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";

import type { CourseMockFile } from "../../api/types.gen";
import { Notifications, resetNotices } from "../../notify";
import { MockResult } from "./MockResult";

const mocks: CourseMockFile[] = [
  { round: 1, file: "web/mock/a.html", to: "/w/web/mock/a.html", added: 214 },
  {
    round: 2,
    file: "web/mock/a.html",
    to: "/w/web/mock/a.html",
    added: 1041,
    removed: 17,
  },
  { round: 2, file: "/tmp/b.html", added: 3, removed: 0 },
];

afterEach(() => {
  vi.unstubAllGlobals();
  act(() => resetNotices());
});

describe("MockResult", () => {
  it("lists every page per round, the newest round first and the older dimmed", () => {
    const { container } = render(<MockResult sessionId="s1" mocks={mocks} />);
    const lines = [...container.querySelectorAll(".rs-mockl")];
    expect(lines.map((l) => l.querySelector(".rs-rd")?.textContent)).toEqual([
      "Round 2",
      "Round 2",
      "Round 1",
    ]);
    expect(lines[0]).toHaveTextContent("web/mock/a.html");
    expect(lines[0]).toHaveTextContent("+1'041 −17");
    expect(lines[2]).toHaveTextContent("+214 −0");
    expect(lines[0]).not.toHaveClass("old");
    expect(lines[2]).toHaveClass("old");
  });

  it("offers the preview only for a page the session's files preview serves", () => {
    const { container } = render(<MockResult sessionId="s1" mocks={mocks} />);
    const lines = [...container.querySelectorAll(".rs-mockl")];
    expect(lines[0].querySelector("button")).toHaveTextContent("Open preview");
    expect(lines[1].querySelector("button")).toBeNull();
  });

  it("shows no figures for a page still being written", () => {
    const { container } = render(
      <MockResult
        sessionId="s1"
        mocks={[{ round: 1, file: "m.html", open: true }]}
      />,
    );
    expect(container.querySelector(".rs-mockl")).not.toHaveTextContent("+");
  });

  it("marks a finished page with no lines added as done, not running", () => {
    const { container } = render(
      <MockResult
        sessionId="s1"
        mocks={[
          { round: 1, file: "m.html", removed: 4 },
          { round: 1, file: "n.html", open: true },
        ]}
      />,
    );
    const lines = [...container.querySelectorAll(".rs-mockl")];
    expect(lines[0]).toHaveTextContent("+0 −4");
    expect(lines[0].querySelector(".st-run")).toBeNull();
    expect(lines[1].querySelector(".st-run")).not.toBeNull();
  });

  it("renders nothing without mock files", () => {
    const { container } = render(<MockResult sessionId="s1" mocks={[]} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("opens the page in the files preview inside the click", async () => {
    const calls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push(`${init?.method ?? "GET"} ${String(input)}`);
        return new Response(JSON.stringify({ url: "https://t.example/x" }), {
          status: 201,
        });
      }),
    );
    const tab = { opener: {}, location: { href: "" }, close: vi.fn() };
    const open = vi.fn(() => tab);
    vi.stubGlobal("open", open);
    render(<MockResult sessionId="s1" mocks={mocks.slice(0, 1)} />);
    fireEvent.click(screen.getByRole("button", { name: "Open preview" }));
    expect(open).toHaveBeenCalledWith("", "_blank");
    await waitFor(() => expect(tab.location.href).toBe("https://t.example/x"));
    expect(calls).toContain(
      "POST /api/sessions/s1/previews/0/ticket?to=%2Fw%2Fweb%2Fmock%2Fa.html",
    );
  });

  it("says so when the browser blocks the tab", async () => {
    vi.stubGlobal(
      "open",
      vi.fn(() => null),
    );
    render(
      <>
        <Notifications />
        <MockResult sessionId="s1" mocks={mocks.slice(0, 1)} />
      </>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Open preview" }));
    expect(
      await screen.findByText(/The browser blocked the new tab/),
    ).toBeInTheDocument();
  });
});
