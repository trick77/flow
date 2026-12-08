import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { QueueBar } from "./QueueBar";

const en = resources.en;

describe("QueueBar", () => {
  const fetchMock = vi.fn<typeof fetch>();
  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    act(() => resetNotices());
  });

  const queue = [
    { messageId: "m1", text: "Then open a draft PR" },
    { messageId: "m/2", text: "And tag it" },
  ];

  it("shows a started session's report without buttons", () => {
    render(
      <QueueBar
        sessionId="s1"
        queue={[
          {
            messageId: "r1",
            text: "Reported back: done.",
            origin: "child_report",
            report: { session: "c1", title: "Update loom", outcome: "done" },
          },
        ]}
      />,
    );
    expect(screen.getByText(en.composer.queuedReport)).toBeInTheDocument();
    expect(screen.queryByText(en.composer.queued)).toBeNull();
    expect(screen.getByText("Update loom")).toHaveClass("q-from");
    expect(screen.getByText("Reported back: done.")).toBeInTheDocument();
    expect(screen.queryAllByRole("button")).toHaveLength(0);
  });

  it("keeps both buttons on a message from the parent session", () => {
    render(
      <QueueBar
        sessionId="s1"
        queue={[
          { messageId: "p1", text: "Also bump it", origin: "parent_session" },
        ]}
      />,
    );
    expect(screen.getByText(en.composer.queued)).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: en.composer.sendNow }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: en.composer.remove }),
    ).toBeInTheDocument();
    expect(document.querySelector(".q-from")).toBeNull();
  });

  it("shows a message without buttons while locked", () => {
    const props = {
      sessionId: "s1",
      queue: [
        {
          messageId: "p1",
          text: "Also bump it",
          origin: "parent_session" as const,
        },
      ],
    };
    const { rerender } = render(<QueueBar {...props} />);
    expect(screen.getAllByRole("button")).toHaveLength(2);
    rerender(<QueueBar {...props} locked />);
    expect(screen.getByText("Also bump it")).toBeInTheDocument();
    expect(screen.queryAllByRole("button")).toHaveLength(0);
  });

  it("labels another session's reply, without buttons", () => {
    render(
      <QueueBar
        sessionId="s1"
        queue={[
          {
            messageId: "r1",
            text: "It is merged.",
            origin: "child_report",
            report: {
              session: "o1",
              title: "Remove helpers",
              outcome: "done",
              peer: true,
            },
          },
        ]}
      />,
    );
    expect(screen.getByText(en.composer.queuedReply)).toBeInTheDocument();
    expect(screen.queryByText(en.composer.queuedReport)).toBeNull();
    expect(screen.getByText("Remove helpers")).toHaveClass("q-from");
    expect(screen.queryAllByRole("button")).toHaveLength(0);
  });

  it("says a message is from another session and keeps both buttons", () => {
    render(
      <QueueBar
        sessionId="s1"
        queue={[
          { messageId: "p1", text: "Is it merged?", origin: "peer_session" },
        ]}
      />,
    );
    const from = screen.getByText(en.composer.queuedFromPeer);
    expect(from).toHaveClass("q-from");
    expect(from.nextElementSibling).toHaveTextContent("Is it merged?");
    expect(screen.getByText(en.composer.queued)).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: en.composer.sendNow }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: en.composer.remove }),
    ).toBeInTheDocument();
  });

  it("says a message went into the running turn and keeps both buttons", () => {
    render(
      <QueueBar
        sessionId="s1"
        queue={[
          { messageId: "m1", text: "Use sqlite", steer: true },
          { messageId: "m2", text: "Then tag it" },
        ]}
      />,
    );
    const rows = [...document.querySelectorAll<HTMLElement>(".queued")];
    expect(rows).toHaveLength(2);
    expect(
      within(rows[0]).getByText(en.composer.queuedSteer),
    ).toBeInTheDocument();
    expect(within(rows[1]).getByText(en.composer.queued)).toBeInTheDocument();
    for (const row of rows) {
      for (const name of [en.composer.sendNow, en.composer.remove]) {
        expect(within(row).getByRole("button", { name })).toBeEnabled();
      }
    }
  });

  it("shows nothing for an empty queue", () => {
    const { container } = render(<QueueBar sessionId="s1" queue={[]} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("sends one now and removes another", async () => {
    fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
    render(<QueueBar sessionId="s1" queue={queue} />);
    const rows = screen.getAllByText(en.composer.queued);
    expect(rows).toHaveLength(2);
    const sendNow = screen.getAllByRole("button", {
      name: en.composer.sendNow,
    });
    const remove = screen.getAllByRole("button", { name: en.composer.remove });
    fireEvent.click(sendNow[0]);
    fireEvent.click(remove[1]);
    expect(fetchMock.mock.calls.map((c) => [c[0], c[1]?.method])).toEqual([
      ["/api/sessions/s1/queue/m1/send-now", "POST"],
      ["/api/sessions/s1/queue/m%2F2", "DELETE"],
    ]);
    // Until the stream drops them, their buttons stay off.
    await waitFor(() => expect(sendNow[0]).toBeDisabled());
    expect(remove[1]).toBeDisabled();
  });

  describe("with a running tool", () => {
    const now = Date.parse("2026-12-03T10:00:00Z");
    beforeEach(() => {
      vi.useFakeTimers({ toFake: ["Date"] });
      vi.setSystemTime(now);
    });
    afterEach(() => vi.useRealTimers());
    const ago = (ms: number) => new Date(now - ms).toISOString();

    it("sends at once while the tool is young", () => {
      fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
      render(
        <QueueBar
          sessionId="s1"
          queue={queue.slice(0, 1)}
          toolSince={ago(30_000)}
        />,
      );
      fireEvent.click(
        screen.getByRole("button", { name: en.composer.sendNow }),
      );
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
      expect(fetchMock.mock.calls.map((c) => [c[0], c[1]?.method])).toEqual([
        ["/api/sessions/s1/queue/m1/send-now", "POST"],
      ]);
    });

    it("asks before interrupting a long one", () => {
      fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
      render(
        <QueueBar
          sessionId="s1"
          queue={queue.slice(0, 1)}
          toolSince={ago((4 * 60 + 12) * 1000)}
        />,
      );
      const sendNow = screen.getByRole("button", {
        name: en.composer.sendNow,
      });
      fireEvent.click(sendNow);
      const dialog = screen.getByRole("alertdialog", {
        name: en.composer.interruptConfirmLabel,
      });
      expect(dialog).toHaveAccessibleName("Confirm interrupt");
      expect(dialog).toHaveTextContent("4m 12s");
      expect(fetchMock).not.toHaveBeenCalled();

      fireEvent.click(
        within(dialog).getByRole("button", { name: en.composer.cancel }),
      );
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
      expect(fetchMock).not.toHaveBeenCalled();

      fireEvent.click(sendNow);
      fireEvent.click(
        within(screen.getByRole("alertdialog")).getByRole("button", {
          name: en.composer.interruptAction,
        }),
      );
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
      expect(fetchMock.mock.calls.map((c) => [c[0], c[1]?.method])).toEqual([
        ["/api/sessions/s1/queue/m1/send-now", "POST"],
      ]);
    });

    it("drops the question once the command finished", () => {
      const props = { sessionId: "s1", queue: queue.slice(0, 1) };
      const { rerender } = render(
        <QueueBar {...props} toolSince={ago((4 * 60 + 12) * 1000)} />,
      );
      fireEvent.click(
        screen.getByRole("button", { name: en.composer.sendNow }),
      );
      expect(screen.getByRole("alertdialog")).toBeInTheDocument();
      rerender(<QueueBar {...props} toolSince={undefined} />);
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
      expect(fetchMock).not.toHaveBeenCalled();
    });
  });

  it("counts a queued message's images", () => {
    const img = (id: string) => ({
      id,
      name: `${id}.png`,
      mediaType: "image/png",
      size: 1,
    });
    render(
      <QueueBar
        sessionId="s1"
        queue={[
          { messageId: "m1", text: "one", attachments: [img("a")] },
          { messageId: "m2", text: "two", attachments: [img("b"), img("c")] },
          { messageId: "m3", text: "none", attachments: [] },
          { messageId: "m4", text: "plain" },
        ]}
      />,
    );
    expect(screen.getByText("1 image")).toBeInTheDocument();
    expect(screen.getByText("2 images")).toBeInTheDocument();
    expect(screen.getAllByText(/\bimages?$/)).toHaveLength(2);
  });

  it("says why an action failed and lets it be tried again", async () => {
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ code: "not_implemented" }), {
        status: 501,
      }),
    );
    render(
      <>
        <QueueBar sessionId="s1" queue={queue.slice(0, 1)} />
        <Notifications />
      </>,
    );
    const sendNow = screen.getByRole("button", { name: en.composer.sendNow });
    fireEvent.click(sendNow);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.not_implemented,
    );
    expect(sendNow).toBeEnabled();
  });
});
