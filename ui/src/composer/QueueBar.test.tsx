import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import { resources } from "../i18n/resources";
import { QueueBar } from "./QueueBar";

const en = resources.en;

describe("QueueBar", () => {
  const fetchMock = vi.fn<typeof fetch>();
  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });
  afterEach(() => vi.unstubAllGlobals());

  const queue = [
    { messageId: "m1", text: "Then open a draft PR" },
    { messageId: "m/2", text: "And tag it" },
  ];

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

  it("shows a revised spec by its title, sent now but never removed", () => {
    fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
    render(
      <QueueBar
        sessionId="s1"
        queue={[
          {
            messageId: "revision-r1-1",
            text: "",
            origin: "user",
            revision: { title: "Rate limits", version: 4 },
          },
        ]}
      />,
    );
    expect(screen.getByText(en.composer.queuedRevision)).toBeInTheDocument();
    expect(
      screen.getByText(
        `Rate limits · ${en.common.specVersion.replace("{{n}}", "4")}`,
      ),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: en.composer.remove }),
    ).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: en.composer.sendNow }));
    expect(fetchMock.mock.calls.map((c) => [c[0], c[1]?.method])).toEqual([
      ["/api/sessions/s1/queue/revision-r1-1/send-now", "POST"],
    ]);
  });

  // Flow's own line for a plan or question answered late, should one ever
  // wait: the host delivers it, so no buttons.
  it.each(["plan_reply", "question_reply"] as const)(
    "shows a %s line with no buttons",
    (origin) => {
      render(
        <QueueBar
          sessionId="s1"
          queue={[{ messageId: "m-r", text: "The owner answered.", origin }]}
        />,
      );
      expect(screen.getByText("The owner answered.")).toBeInTheDocument();
      expect(
        screen.queryByRole("button", { name: en.composer.sendNow }),
      ).not.toBeInTheDocument();
      expect(
        screen.queryByRole("button", { name: en.composer.remove }),
      ).not.toBeInTheDocument();
    },
  );

  it("asks before interrupting a long-running tool", () => {
    const now = Date.parse("2026-12-03T10:00:00Z");
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(now);
    try {
      fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
      render(
        <QueueBar
          sessionId="s1"
          queue={queue.slice(0, 1)}
          toolSince={new Date(now - (4 * 60 + 12) * 1000).toISOString()}
        />,
      );
      const sendNow = screen.getByRole("button", {
        name: en.composer.sendNow,
      });
      fireEvent.click(sendNow);
      const dialog = screen.getByRole("alertdialog", {
        name: en.composer.interruptConfirmLabel,
      });
      expect(dialog).toHaveTextContent("4m 12s");
      expect(fetchMock).not.toHaveBeenCalled();

      fireEvent.click(
        within(dialog).getByRole("button", {
          name: en.composer.interruptAction,
        }),
      );
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
      expect(fetchMock.mock.calls.map((c) => [c[0], c[1]?.method])).toEqual([
        ["/api/sessions/s1/queue/m1/send-now", "POST"],
      ]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows a queued PDF by name and counts only the images", () => {
    fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
    render(
      <QueueBar
        sessionId="s1"
        queue={[
          {
            messageId: "m1",
            text: "Then look at this",
            attachments: [
              { id: "a", name: "shot.png", mediaType: "image/png", size: 3 },
              {
                id: "p",
                name: "spec.pdf",
                mediaType: "application/pdf",
                size: 4,
              },
            ],
          },
          {
            messageId: "m2",
            text: "And this",
            attachments: [
              {
                id: "q",
                name: "brief.pdf",
                mediaType: "application/pdf",
                size: 5,
              },
            ],
          },
        ]}
      />,
    );
    expect(screen.getByText("spec.pdf")).toBeInTheDocument();
    expect(screen.getByText("brief.pdf")).toBeInTheDocument();
    // One image counted, the PDF-only message has no count of its own.
    expect(
      screen.getAllByText(en.composer.queuedImages_one.replace("{{n}}", "1")),
    ).toHaveLength(1);
    // The session is known: the chip downloads on a click, nothing read yet.
    expect(
      screen.getByRole("button", {
        name: en.timeline.attachmentDownload.replace("{{name}}", "spec.pdf"),
      }),
    ).toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
