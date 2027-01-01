import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import type { ReactNode } from "react";

import type { AgentCatalog } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { json, routeFetch } from "../test/routeFetch";
import type { FailedDraft } from "./attachments";
import {
  Composer,
  type FailedSend,
  type KeptDraft,
  type SendOutcome,
} from "./Composer";

const en = resources.en;

// An onSend whose parent shows an echo (shown) or not.
const sending = (shown: boolean) =>
  vi.fn(
    (
      _echo: { messageId: string; text: string; ts: string },
      _outcome: Promise<SendOutcome>,
    ) => shown,
  );

// The leading bytes of a PNG: an image file by its bytes.
const PNG_SIG = new Uint8Array([
  0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
]);

// A catalog whose Claude Code takes messages into a running turn or not.
const steerCatalog = (steer: boolean): AgentCatalog => ({
  providers: [
    {
      provider: "claude",
      available: true,
      capabilities: {
        taskStop: true,
        taskStopInTurn: true,
        autoAsks: true,
        planApproval: true,
        steer,
      },
      models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
    },
  ],
  modes: ["auto"],
});

// Failures show in the app's notices: the stack is on the page in every
// test, emptied after it.
beforeEach(() => {
  render(<Notifications />);
});
afterEach(() => {
  act(() => resetNotices());
});

function reply(status: number, body?: unknown): Response {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
  });
}

describe("Composer", () => {
  const fetchMock = vi.fn<typeof fetch>();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("sends on Enter with a fresh client id and clears the box at once", async () => {
    vi.spyOn(crypto, "randomUUID").mockReturnValue(
      "0193a8f2-0000-7000-8000-000000000001",
    );
    let answer: (r: Response) => void = () => {};
    fetchMock.mockReturnValueOnce(new Promise((r) => (answer = r)));
    // The parent shows its echo.
    const onSend = sending(true);
    render(<Composer sessionId="s1" running={false} onSend={onSend} />);
    const box = screen.getByLabelText(en.composer.placeholder);
    const send = screen.getByRole("button", { name: en.composer.send });
    expect(send).toBeDisabled();

    fireEvent.change(box, { target: { value: "  Fix it  " } });
    fireEvent.keyDown(box, { key: "Enter", shiftKey: true });
    expect(fetchMock).not.toHaveBeenCalled();
    // A held Enter (the one that opened the view) sends nothing.
    fireEvent.keyDown(box, { key: "Enter", repeat: true });
    expect(fetchMock).not.toHaveBeenCalled();
    fireEvent.keyDown(box, { key: "Enter" });

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe("/api/sessions/s1/messages");
    expect(JSON.parse(String(init?.body))).toEqual({
      clientId: "0193a8f2-0000-7000-8000-000000000001",
      text: "Fix it",
    });
    // Shown and out of the box before the server answers.
    expect(onSend).toHaveBeenCalledTimes(1);
    expect(onSend.mock.calls[0][0]).toEqual({
      messageId: "0193a8f2-0000-7000-8000-000000000001",
      text: "Fix it",
      ts: expect.any(String),
    });
    expect(Number.isNaN(Date.parse(onSend.mock.calls[0][0].ts))).toBe(false);
    expect(box).toHaveValue("");
    // While it sends, the box is locked and a second Enter does nothing.
    expect(box).toHaveAttribute("readonly");
    expect(send).toBeDisabled();
    fireEvent.keyDown(box, { key: "Enter" });
    expect(fetchMock).toHaveBeenCalledTimes(1);

    answer(reply(202, { messageId: "m", queued: false }));
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
    expect(box).toHaveValue("");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(onSend).toHaveBeenCalledTimes(1);
    // The parent hears the POST's end through the promise it got.
    await expect(
      (onSend.mock.calls[0] as unknown[])[1] as Promise<unknown>,
    ).resolves.toEqual({ ok: true });
  });

  it("leaves an Enter that confirms an input method's candidate alone", () => {
    render(<Composer sessionId="s1" running={false} />);
    const box = screen.getByLabelText(en.composer.placeholder);
    fireEvent.change(box, { target: { value: "東京" } });
    // Safari's: after compositionend, keyCode 229.
    fireEvent.keyDown(box, { key: "Enter", keyCode: 229 });
    expect(fetchMock).not.toHaveBeenCalled();
    expect(box).toHaveValue("東京");
  });

  it("keeps the text in the locked box when the parent shows no echo", async () => {
    let answer: (r: Response) => void = () => {};
    fetchMock.mockReturnValueOnce(new Promise((r) => (answer = r)));
    // A turn runs: the queue bar shows it once the server queued it.
    const onSend = sending(false);
    render(<Composer sessionId="s1" running onSend={onSend} />);
    const box = screen.getByLabelText(en.composer.placeholder);
    fireEvent.change(box, { target: { value: "Also this" } });
    fireEvent.keyDown(box, { key: "Enter" });
    expect(onSend).toHaveBeenCalledTimes(1);
    expect(box).toHaveValue("Also this");
    expect(box).toHaveAttribute("readonly");

    answer(reply(202, { messageId: "m", queued: true }));
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
    expect(box).toHaveValue("");
  });

  it("keeps one client id per draft, so a retry after a lost answer is a duplicate", async () => {
    let n = 0;
    vi.spyOn(crypto, "randomUUID").mockImplementation(
      () =>
        `0193a8f2-0000-7000-8000-00000000000${++n}` as `${string}-${string}-${string}-${string}-${string}`,
    );
    fetchMock.mockRejectedValueOnce(new TypeError("network"));
    fetchMock.mockResolvedValueOnce(
      reply(202, { messageId: "m", queued: false }),
    );
    fetchMock.mockResolvedValueOnce(
      reply(202, { messageId: "m", queued: false }),
    );
    render(<Composer sessionId="s1" running={false} />);
    const box = screen.getByLabelText(en.composer.placeholder);
    const ids = () =>
      fetchMock.mock.calls.map(
        ([, init]) => JSON.parse(String(init?.body)).clientId,
      );

    fireEvent.change(box, { target: { value: "Fix it" } });
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(screen.getByRole("alert")).toBeInTheDocument());
    // The box unlocks after the notice is up; an Enter before is dropped.
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(box).toHaveValue(""));
    expect(ids()).toEqual([ids()[0], ids()[0]]);

    // A new draft is a new message.
    fireEvent.change(box, { target: { value: "Next" } });
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(3));
    expect(ids()[2]).not.toBe(ids()[0]);
  });

  it("shows an API error, puts the text back and retries with the same id", async () => {
    vi.spyOn(crypto, "randomUUID").mockReturnValue(
      "0193a8f2-0000-7000-8000-000000000003",
    );
    fetchMock.mockResolvedValueOnce(reply(409, { code: "session_archived" }));
    fetchMock.mockResolvedValueOnce(
      reply(202, { messageId: "m", queued: false }),
    );
    const onSend = sending(true);
    render(<Composer sessionId="s1" running={false} onSend={onSend} />);
    const box = screen.getByLabelText(en.composer.placeholder);
    fireEvent.change(box, { target: { value: " hello " } });
    fireEvent.click(screen.getByRole("button", { name: en.composer.send }));
    expect(box).toHaveValue("");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.session_archived,
    );
    // The notice renders in its own pass, possibly before the text is back.
    await waitFor(() => expect(box).toHaveValue(" hello "));
    // Back in its own box: the parent keeps nothing for it.
    await expect(
      (onSend.mock.calls[0] as unknown[])[1] as Promise<unknown>,
    ).resolves.toEqual({
      ok: false,
      error: "session_archived",
      returned: true,
    });

    // The send button is enabled again only once the box unlocks.
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
    fireEvent.click(screen.getByRole("button", { name: en.composer.send }));
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
    const ids = fetchMock.mock.calls.map(
      ([, init]) => JSON.parse(String(init?.body)).clientId,
    );
    expect(ids).toEqual([
      "0193a8f2-0000-7000-8000-000000000003",
      "0193a8f2-0000-7000-8000-000000000003",
    ]);
    expect(onSend).toHaveBeenCalledTimes(2);
    expect(onSend.mock.calls[1][0].messageId).toBe(
      "0193a8f2-0000-7000-8000-000000000003",
    );
    await waitFor(() => expect(box).toHaveValue(""));
    // The retry took the old error down and went through: none is left.
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it.each(["before", "after"])(
    "empties the box of a message that landed %s its send failed",
    async (when) => {
      let fail: (r: Response) => void = () => {};
      fetchMock.mockReturnValueOnce(new Promise((r) => (fail = r)));
      const view = (has: boolean) => (
        <Composer
          sessionId="s1"
          running={false}
          onSend={shown}
          landed={(id) => has && id === shown.mock.calls[0]?.[0].messageId}
        />
      );
      const shown = sending(true);
      const { rerender } = render(view(false));
      const box = screen.getByLabelText(en.composer.placeholder);
      fireEvent.change(box, { target: { value: "Fix it" } });
      fireEvent.keyDown(box, { key: "Enter" });
      if (when === "before") rerender(view(true));
      await act(async () => fail(reply(502)));
      await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
      if (when === "after") {
        expect(box).toHaveValue("Fix it");
        expect(screen.getByRole("alert")).toBeInTheDocument();
        rerender(view(true));
      }
      expect(box).toHaveValue("");
      expect(screen.queryByRole("alert")).toBeNull();
      // What is typed next is the owner's.
      fireEvent.change(box, { target: { value: "And that" } });
      expect(box).toHaveValue("And that");
    },
  );

  it("takes a session's send failure down when it shows another session", async () => {
    fetchMock.mockResolvedValueOnce(reply(409, { code: "session_archived" }));
    const onSend = sending(true);
    const { rerender } = render(
      <Composer sessionId="s1" running={false} onSend={onSend} />,
    );
    const box = screen.getByLabelText(en.composer.placeholder);
    fireEvent.change(box, { target: { value: "hello" } });
    fireEvent.click(screen.getByRole("button", { name: en.composer.send }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.session_archived,
    );
    rerender(<Composer sessionId="s2" running={false} onSend={onSend} />);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  // Shift+Tab switches plan and auto, never to plan in a build from a spec.
  it.each([
    [false, true],
    [true, false],
  ])(
    "fromSpec %s: Shift+Tab to plan changes the mode: %s",
    (fromSpec, switches) => {
      fetchMock.mockResolvedValue(
        json(200, { summary: { model: "claude-opus-5-5", mode: "plan" } }),
      );
      render(
        <Composer
          sessionId="s1"
          running={false}
          provider="claude"
          model="claude-opus-5-5"
          mode="auto"
          fromSpec={fromSpec}
          catalog={{ ...steerCatalog(false), modes: ["plan", "auto"] }}
        />,
      );
      const box = screen.getByLabelText(en.composer.placeholder);
      // Not taken: the key does what it always does.
      expect(fireEvent.keyDown(box, { key: "Tab", shiftKey: true })).toBe(
        !switches,
      );
      expect(fetchMock.mock.calls.length > 0).toBe(switches);
    },
  );

  describe("a send that failed while its composer was gone", () => {
    const failed = {
      messageId: "0193a8f2-0000-7000-8000-00000000000a",
      text: "hello",
      error: "session_archived" as const,
    };

    it("is taken into an empty box once, with its error and its id", async () => {
      fetchMock.mockResolvedValueOnce(
        reply(202, { messageId: "m", queued: false }),
      );
      const onTaken = vi.fn();
      const { rerender } = render(
        <Composer
          sessionId="s1"
          running={false}
          failedSend={failed}
          onFailedTaken={onTaken}
        />,
      );
      const box = screen.getByLabelText(en.composer.placeholder);
      expect(box).toHaveValue("hello");
      expect(screen.getByRole("alert")).toHaveTextContent(
        en.errors.session_archived,
      );
      expect(onTaken).toHaveBeenCalledTimes(1);
      expect(onTaken).toHaveBeenCalledWith(failed.messageId);
      // The parent still passing it until it dropped it takes nothing more.
      rerender(
        <Composer
          sessionId="s1"
          running={false}
          failedSend={failed}
          onFailedTaken={onTaken}
        />,
      );
      expect(onTaken).toHaveBeenCalledTimes(1);
      // Sent as it was: the same message, not a new one.
      fireEvent.keyDown(box, { key: "Enter" });
      expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
        clientId: failed.messageId,
        text: "hello",
      });
      await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
    });

    it("is handed to the parent: a command as a command, an answer as its question's", async () => {
      vi.spyOn(crypto, "randomUUID").mockReturnValue(
        "0193a8f2-0000-7000-8000-00000000000b",
      );
      const lost = vi.fn<(l: FailedSend) => void>();
      // failAfterUnmount sends what the box holds and fails it once the
      // composer is gone.
      const failAfterUnmount = async (questionId: string | undefined) => {
        let answer: (r: Response) => void = () => {};
        fetchMock.mockReturnValueOnce(new Promise((r) => (answer = r)));
        const { unmount } = render(
          <Composer
            sessionId="s1"
            running={false}
            questionId={questionId}
            onSendLost={lost}
          />,
        );
        fireEvent.change(
          screen.getByLabelText(
            questionId
              ? en.composer.answerPlaceholder
              : en.composer.placeholder,
          ),
          { target: { value: questionId ? "On the tree" : "!ls -la" } },
        );
        fireEvent.keyDown(screen.getByRole("textbox"), { key: "Enter" });
        unmount();
        await act(async () =>
          answer(reply(503, { code: "sandbox_unavailable" })),
        );
      };
      await failAfterUnmount(undefined);
      await failAfterUnmount("req 1");
      await waitFor(() => expect(lost).toHaveBeenCalledTimes(2));
      const messageId = "0193a8f2-0000-7000-8000-00000000000b";
      const error = "sandbox_unavailable";
      expect(lost.mock.calls.map((c) => c[0])).toEqual([
        { messageId, text: "ls -la", error, shell: true },
        { messageId, text: "On the tree", error, questionId: "req 1" },
      ]);
    });

    it("takes a lost command back in bash mode, sent as a command", async () => {
      fetchMock.mockResolvedValueOnce(
        reply(202, { messageId: "m", queued: false }),
      );
      render(
        <Composer
          sessionId="s1"
          running={false}
          failedSend={{ ...failed, text: "ls -la", shell: true }}
          onFailedTaken={vi.fn()}
        />,
      );
      const box = screen.getByRole("textbox");
      expect(box).toHaveValue("ls -la");
      fireEvent.keyDown(box, { key: "Enter" });
      expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
        clientId: failed.messageId,
        text: "ls -la",
        shell: true,
      });
      await waitFor(() => expect(box).toHaveValue(""));
    });

    it("puts a lost answer back to its own question, never to another", () => {
      const onTaken = vi.fn();
      const view = (questionId: string) => (
        <Composer
          sessionId="s1"
          running
          questionId={questionId}
          failedSend={{ ...failed, questionId: "q1" }}
          onFailedTaken={onTaken}
        />
      );
      const { rerender } = render(view("q2"));
      expect(screen.getByRole("textbox")).toHaveValue("");
      expect(onTaken).not.toHaveBeenCalled();
      rerender(view("q1"));
      expect(screen.getByRole("textbox")).toHaveValue("hello");
      expect(onTaken).toHaveBeenCalledWith(failed.messageId);
    });

    it("waits while the box holds a draft and is taken once it empties", () => {
      const onTaken = vi.fn();
      const { rerender } = render(<Composer sessionId="s1" running={false} />);
      const box = screen.getByLabelText(en.composer.placeholder);
      fireEvent.change(box, { target: { value: "new draft" } });
      const view = () => (
        <Composer
          sessionId="s1"
          running={false}
          failedSend={failed}
          onFailedTaken={onTaken}
        />
      );
      rerender(view());
      expect(box).toHaveValue("new draft");
      expect(onTaken).not.toHaveBeenCalled();
      expect(screen.queryByRole("alert")).toBeNull();
      fireEvent.change(box, { target: { value: "" } });
      expect(box).toHaveValue("hello");
      expect(onTaken).toHaveBeenCalledWith(failed.messageId);
    });
  });

  it("shows a given status", () => {
    const { rerender } = render(<Composer sessionId="s1" running={false} />);
    rerender(
      <Composer
        sessionId="s1"
        running={false}
        status={<span className="comp-status">waiting on: you</span>}
      />,
    );
    expect(screen.getByText("waiting on: you")).toBeInTheDocument();
  });

  it("ignores an empty message", () => {
    render(<Composer sessionId="s1" running={false} />);
    const box = screen.getByLabelText(en.composer.placeholder);
    fireEvent.change(box, { target: { value: "   " } });
    fireEvent.keyDown(box, { key: "Enter" });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  const sentBody = () =>
    JSON.parse(String(fetchMock.mock.calls[0][1]?.body)) as object;
  const button = (name: string) => screen.getByRole("button", { name });
  // A composer of an agent with or without steer, a message in its box.
  const typed = (steer: boolean, running: boolean) => {
    fetchMock.mockImplementation(() =>
      Promise.resolve(reply(202, { messageId: "m", queued: running })),
    );
    render(
      <Composer
        sessionId="s1"
        running={running}
        provider="claude"
        catalog={steerCatalog(steer)}
      />,
    );
    const box = screen.getByLabelText(en.composer.placeholder);
    fireEvent.change(box, { target: { value: "Use sqlite" } });
    return box;
  };

  it.each<[string, string, (box: HTMLElement) => void]>([
    ["Enter", "steer", (box) => fireEvent.keyDown(box, { key: "Enter" })],
    [
      "the send button",
      "steer",
      () => fireEvent.click(button(en.composer.steer)),
    ],
    [
      "Alt+Enter",
      "queue",
      (box) => fireEvent.keyDown(box, { key: "Enter", altKey: true }),
    ],
    [
      "the queue button",
      "queue",
      () => fireEvent.click(button(en.composer.queueInstead)),
    ],
    [
      "Ctrl+Enter",
      "interrupt",
      (box) => fireEvent.keyDown(box, { key: "Enter", ctrlKey: true }),
    ],
    [
      "Cmd+Enter",
      "interrupt",
      (box) => fireEvent.keyDown(box, { key: "Enter", metaKey: true }),
    ],
    [
      "AltGr+Enter",
      "queue",
      (box) =>
        fireEvent.keyDown(box, { key: "Enter", ctrlKey: true, altKey: true }),
    ],
  ])("sends during a turn with %s: %s", async (_, whenBusy, press) => {
    const box = typed(true, true);
    press(box);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(sentBody()).toMatchObject({ text: "Use sqlite", whenBusy });
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
    // Nothing left to send.
    expect(button(en.composer.steer)).toBeDisabled();
    expect(button(en.composer.queueInstead)).toBeDisabled();
    expect(
      screen.queryByRole("button", { name: en.composer.queue }),
    ).toBeNull();
  });

  // The turn a late plan or question answer started is steered into like
  // the owner's own.
  it.each(["plan_reply", "question_reply"] as const)(
    "steers into the turn a late %s started",
    (turnFrom) => {
      fetchMock.mockImplementation(() =>
        Promise.resolve(reply(202, { messageId: "m", queued: false })),
      );
      render(
        <Composer
          sessionId="s1"
          running
          provider="claude"
          catalog={steerCatalog(true)}
          turnFrom={turnFrom}
        />,
      );
      const box = screen.getByLabelText(en.composer.placeholder);
      fireEvent.change(box, { target: { value: "Use sqlite" } });
      expect(button(en.composer.steer)).toBeInTheDocument();
      fireEvent.keyDown(box, { key: "Enter" });
      expect(sentBody()).toMatchObject({
        text: "Use sqlite",
        whenBusy: "steer",
      });
    },
  );

  it("queues while a turn runs and stops the turn", async () => {
    fetchMock.mockResolvedValueOnce(reply(204));
    fetchMock.mockResolvedValueOnce(reply(501, { code: "not_implemented" }));
    render(<Composer sessionId="s1" running />);
    expect(
      screen.getByRole("button", { name: en.composer.queue }),
    ).toBeInTheDocument();
    const stop = screen.getByRole("button", { name: en.composer.stop });
    expect(stop).toHaveTextContent(en.composer.stopLabel);

    fireEvent.click(stop);
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1/interrupt");
    expect(fetchMock.mock.calls[0][1]?.method).toBe("POST");
    expect(fetchMock.mock.calls[0][1]?.body).toBeUndefined();
    await waitFor(() => expect(stop).toBeEnabled());

    fireEvent.click(stop);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.not_implemented,
    );
  });

  describe("Escape", () => {
    const inView = (node: ReactNode) =>
      render(<section className="view">{node}</section>);
    const esc = (el: Element) => fireEvent.keyDown(el, { key: "Escape" });

    it("stops the running turn once and keeps the draft", async () => {
      let answer!: (r: Response) => void;
      fetchMock.mockReturnValueOnce(new Promise((r) => (answer = r)));
      inView(<Composer sessionId="s1" running background />);
      const box = screen.getByLabelText(en.composer.placeholder);
      const stop = screen.getByRole("button", { name: en.composer.stop });
      expect(stop).toHaveAttribute("title", en.composer.stopTitle);
      fireEvent.change(box, { target: { value: "Next" } });
      esc(box);
      // Again while the stop is under way.
      esc(box);
      expect(fetchMock.mock.calls.map((c) => [c[0], c[1]?.body])).toEqual([
        ["/api/sessions/s1/interrupt", undefined],
      ]);
      expect(box).toHaveValue("Next");
      answer(reply(204));
      await waitFor(() => expect(stop).toBeEnabled());
      // Answered, the turn still winding down: a queued message's may follow.
      esc(box);
      expect(fetchMock).toHaveBeenCalledOnce();
      expect(stop).not.toHaveAttribute("title");
    });

    const ctrlEnter = (el: Element) =>
      fireEvent.keyDown(el, { key: "Enter", ctrlKey: true });

    it("does not stop the turn again after Ctrl+Enter, but after a failed one", async () => {
      fetchMock.mockResolvedValueOnce(reply(503, { code: "internal" }));
      fetchMock.mockResolvedValueOnce(reply(204));
      const { unmount } = inView(<Composer sessionId="s1" running />);
      const failed = screen.getByLabelText(en.composer.placeholder);
      fireEvent.change(failed, { target: { value: "Next" } });
      ctrlEnter(failed);
      await waitFor(() => expect(failed).not.toHaveAttribute("readonly"));
      // The first closes the failure's notice.
      esc(failed);
      esc(failed);
      expect(fetchMock.mock.calls.map((c) => c[0])).toEqual([
        "/api/sessions/s1/messages",
        "/api/sessions/s1/interrupt",
      ]);
      unmount();

      fetchMock.mockReset();
      fetchMock.mockResolvedValueOnce(
        reply(202, { messageId: "m", queued: true }),
      );
      inView(<Composer sessionId="s1" running />);
      const box = screen.getByLabelText(en.composer.placeholder);
      fireEvent.change(box, { target: { value: "Next" } });
      ctrlEnter(box);
      await waitFor(() => expect(box).toHaveValue(""));
      esc(box);
      expect(fetchMock).toHaveBeenCalledOnce();
    });

    it("keeps the order of two messages sent with Ctrl+Enter", async () => {
      fetchMock.mockImplementation(() =>
        Promise.resolve(reply(202, { messageId: "m", queued: true })),
      );
      inView(
        <Composer
          sessionId="s1"
          running
          provider="claude"
          catalog={steerCatalog(true)}
        />,
      );
      const box = screen.getByLabelText(en.composer.placeholder);
      for (const value of ["Fix it", "Then commit it"]) {
        fireEvent.change(box, { target: { value } });
        ctrlEnter(box);
        await waitFor(() => expect(box).toHaveValue(""));
        await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
      }
      expect(
        fetchMock.mock.calls.map(
          (c) =>
            (JSON.parse(String(c[1]?.body)) as { whenBusy: string }).whenBusy,
        ),
      ).toEqual(["interrupt", "queue"]);
    });

    it("sends a message the host may have already by its id too", async () => {
      vi.spyOn(crypto, "randomUUID").mockReturnValue(
        "0193a8f2-0000-7000-8000-000000000009",
      );
      fetchMock.mockResolvedValueOnce(reply(503, { code: "internal" }));
      fetchMock.mockResolvedValueOnce(
        reply(202, { messageId: "m", queued: true }),
      );
      fetchMock.mockResolvedValueOnce(reply(204));
      inView(<Composer sessionId="s1" running />);
      const box = screen.getByLabelText(en.composer.placeholder);
      fireEvent.change(box, { target: { value: "Next" } });
      fireEvent.keyDown(box, { key: "Enter" });
      await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
      ctrlEnter(box);
      await waitFor(() => expect(box).toHaveValue(""));
      expect(fetchMock.mock.calls.map((c) => c[0])).toEqual([
        "/api/sessions/s1/messages",
        "/api/sessions/s1/messages",
        "/api/sessions/s1/queue/0193a8f2-0000-7000-8000-000000000009/send-now",
      ]);
    });

    it("leaves a turn Escape stopped alone when Ctrl+Enter fails", async () => {
      fetchMock.mockResolvedValueOnce(reply(204));
      fetchMock.mockResolvedValueOnce(reply(503, { code: "internal" }));
      inView(<Composer sessionId="s1" running />);
      const box = screen.getByLabelText(en.composer.placeholder);
      fireEvent.change(box, { target: { value: "Next" } });
      esc(box);
      ctrlEnter(box);
      await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
      // The first closes the failure's notice.
      esc(box);
      esc(box);
      expect(fetchMock).toHaveBeenCalledTimes(2);
    });

    it("closes the question Ctrl+Enter asks before it kills a long tool", async () => {
      fetchMock.mockImplementation(() =>
        Promise.resolve(reply(202, { messageId: "m", queued: true })),
      );
      const since = new Date(Date.now() - 10 * 60_000).toISOString();
      inView(<Composer sessionId="s1" running toolSince={since} />);
      const box = screen.getByLabelText(en.composer.placeholder);
      const asked = () => screen.queryByRole("alertdialog");
      // Nothing to send: nothing to interrupt for.
      ctrlEnter(box);
      expect(asked()).toBeNull();
      fireEvent.change(box, { target: { value: "Next" } });
      ctrlEnter(box);
      expect(asked()).toBeInTheDocument();
      esc(box);
      expect(asked()).toBeNull();
      // Another draft is another question.
      ctrlEnter(box);
      fireEvent.change(box, { target: { value: "Next one" } });
      expect(asked()).toBeNull();
      expect(box).toHaveValue("Next one");
      expect(fetchMock).not.toHaveBeenCalled();

      ctrlEnter(box);
      ctrlEnter(box);
      expect(asked()).toBeNull();
      expect(fetchMock).toHaveBeenCalledOnce();
      expect(sentBody()).toMatchObject({
        text: "Next one",
        whenBusy: "interrupt",
      });
      await waitFor(() => expect(box).toHaveValue(""));
    });

    it("closes the command list and leaves bash mode first", async () => {
      fetchMock.mockResolvedValue(reply(204));
      const { container } = inView(
        <Composer sessionId="s1" project={{ id: "p1" }} running />,
      );
      const box = container.querySelector("textarea")!;
      fireEvent.change(box, { target: { value: "/" } });
      expect(screen.getByRole("listbox")).toBeInTheDocument();
      esc(box);
      expect(screen.queryByRole("listbox")).toBeNull();
      fireEvent.change(box, { target: { value: "" } });
      fireEvent.change(box, { target: { value: "!" } });
      esc(box);
      expect(container.querySelector(".composer")).not.toHaveClass("bash");
      expect(fetchMock).not.toHaveBeenCalled();
      esc(box);
      expect(fetchMock).toHaveBeenCalledOnce();
      await waitFor(() =>
        expect(
          screen.getByRole("button", { name: en.composer.stop }),
        ).toBeEnabled(),
      );
    });

    it("leaves background work and shell commands to the button", () => {
      inView(
        <Composer sessionId="s1" running={false} background shellRunning />,
      );
      esc(screen.getByLabelText(en.composer.placeholder));
      expect(fetchMock).not.toHaveBeenCalled();
      expect(
        screen.getByRole("button", { name: en.composer.stopBackground }),
      ).not.toHaveAttribute("title");
    });
  });

  it("answers the waiting question instead of sending a message", async () => {
    fetchMock.mockResolvedValueOnce(
      reply(409, { code: "request_not_pending" }),
    );
    fetchMock.mockResolvedValueOnce(reply(204));
    const onSend = vi.fn();
    render(
      <Composer sessionId="s1" running questionId="req 1" onSend={onSend} />,
    );
    const box = screen.getByLabelText(en.composer.answerPlaceholder);
    fireEvent.change(box, { target: { value: " Key on the tree " } });
    fireEvent.click(screen.getByRole("button", { name: en.composer.answer }));
    // A refusal keeps the draft.
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.request_not_pending,
    );
    expect(box).toHaveValue(" Key on the tree ");
    // The notice goes up a step before the box unlocks: an Enter into the
    // locked box is dropped.
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
    // With Ctrl too it is the answer, not an interrupt.
    fireEvent.keyDown(box, { key: "Enter", ctrlKey: true });
    await waitFor(() => expect(box).toHaveValue(""));
    expect(fetchMock.mock.calls.map((c) => c[0])).toEqual([
      "/api/sessions/s1/questions/req%201",
      "/api/sessions/s1/questions/req%201",
    ]);
    expect(JSON.parse(String(fetchMock.mock.calls[1][1]?.body))).toEqual({
      text: "Key on the tree",
    });
    // An answer is no message: nothing to echo.
    expect(onSend).not.toHaveBeenCalled();
  });
});

describe("Composer bash mode", () => {
  const fetchMock = vi.fn<typeof fetch>();
  const c = en.composer;

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  // The label's text as testing-library reads it: whitespace collapsed.
  const bashLabel = c.bashPlaceholder.replace(/\s+/g, " ");
  const bashBox = () => screen.getByLabelText(bashLabel);

  it("switches on at a first '!', which it does not keep", () => {
    const { container } = render(<Composer sessionId="s1" running={false} />);
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!" },
    });
    expect(bashBox()).toHaveValue("");
    expect(container.querySelector(".composer")).toHaveClass("bash");
    expect(container.querySelector(".bash-chip")).toHaveTextContent("!");
    expect(
      screen.getByRole("button", { name: c.runShell }),
    ).toBeInTheDocument();
    // A later '!' is the command's own.
    fireEvent.change(bashBox(), { target: { value: "echo !" } });
    expect(bashBox()).toHaveValue("echo !");
  });

  it("sends the command with shell set and leaves bash mode after", async () => {
    vi.spyOn(crypto, "randomUUID").mockReturnValue(
      "0193a8f2-0000-7000-8000-000000000009",
    );
    fetchMock.mockResolvedValueOnce(reply(409, { code: "session_archived" }));
    fetchMock.mockResolvedValueOnce(
      reply(202, { messageId: "m", queued: false }),
    );
    const onSend = vi.fn();
    render(<Composer sessionId="s1" running onSend={onSend} />);
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!ls -la" },
    });
    // No queue, no turn stop in bash mode.
    expect(screen.queryByRole("button", { name: c.queue })).toBeNull();
    expect(screen.queryByRole("button", { name: c.stop })).toBeNull();
    // A refusal keeps the command in the box, as it was.
    fireEvent.keyDown(bashBox(), { key: "Enter" });
    expect(bashBox()).toHaveValue("ls -la");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.session_archived,
    );
    expect(bashBox()).toHaveValue("ls -la");
    await waitFor(() => expect(bashBox()).not.toHaveAttribute("readonly"));
    // A command never interrupts the turn, whatever the key.
    fireEvent.keyDown(bashBox(), { key: "Enter", ctrlKey: true });
    expect(JSON.parse(String(fetchMock.mock.calls[1][1]?.body))).toEqual({
      clientId: "0193a8f2-0000-7000-8000-000000000009",
      text: "ls -la",
      shell: true,
    });
    await waitFor(() =>
      expect(screen.getByLabelText(c.placeholder)).toHaveValue(""),
    );
    expect(screen.queryByLabelText(bashLabel)).toBeNull();
    // A command is no message: nothing to echo.
    expect(onSend).not.toHaveBeenCalled();
  });
});

describe("Composer attachments", () => {
  const c = en.composer;
  const fetchMock = vi.fn<typeof fetch>();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
    vi.stubGlobal(
      "createImageBitmap",
      vi.fn(async (f: File) => {
        if (!f.type.startsWith("image/")) throw new Error("no image");
        return { width: 100, height: 80, close: () => {} };
      }),
    );
    let n = 0;
    URL.createObjectURL = vi.fn(
      () => `blob:${++n}`,
    ) as unknown as typeof URL.createObjectURL;
    URL.revokeObjectURL = vi.fn() as unknown as typeof URL.revokeObjectURL;
    let id = 0;
    vi.spyOn(crypto, "randomUUID").mockImplementation(
      () =>
        `0193a8f2-0000-7000-8000-${String(++id).padStart(12, "0")}` as `${string}-${string}-${string}-${string}-${string}`,
    );
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  const png = (name: string) =>
    new File([PNG_SIG], name, { type: "image/png" });
  const picker = (container: HTMLElement) =>
    container.querySelector<HTMLInputElement>('input[type="file"]');
  const pick = (container: HTMLElement, files: File[]) =>
    fireEvent.change(picker(container)!, { target: { files } });
  const thumbs = () =>
    screen.queryAllByRole("img").map((img) => img.getAttribute("alt"));
  const dropOnWindow = (files: File[]) =>
    fireEvent.drop(document.body, {
      dataTransfer: { types: ["Files"], files, dropEffect: "none" },
    });

  it("attaches files dropped outside the composer", async () => {
    render(<Composer sessionId="s1" running={false} />);
    expect(dropOnWindow([png("a.png")])).toBe(false);
    await waitFor(() => expect(thumbs()).toEqual(["a.png"]));
  });

  it("takes no dropped files in bash mode", () => {
    render(<Composer sessionId="s1" running={false} />);
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!" },
    });
    // Not prevented: left to the window's guard.
    expect(dropOnWindow([png("a.png")])).toBe(true);
    // An attached file is decoded at once.
    expect(createImageBitmap).not.toHaveBeenCalled();
    expect(thumbs()).toEqual([]);
  });

  it("uploads the images in order, then sends the message referencing them", async () => {
    const a = png("a.png");
    const b = png("b c.png");
    const stored = (id: string, name: string) => ({
      id,
      name,
      mediaType: "image/png",
      size: 3,
    });
    const { container } = render(<Composer sessionId="s1" running={false} />);
    pick(container, [a, b]);
    await waitFor(() => expect(thumbs()).toHaveLength(2));
    const [idA, idB] = [
      "0193a8f2-0000-7000-8000-000000000001",
      "0193a8f2-0000-7000-8000-000000000002",
    ];
    fetchMock.mockResolvedValueOnce(reply(200, stored(idA, "a.png")));
    fetchMock.mockResolvedValueOnce(reply(200, stored(idB, "b c.png")));
    fetchMock.mockResolvedValueOnce(
      reply(202, { messageId: "m", queued: false }),
    );
    const box = screen.getByLabelText(c.placeholder);
    fireEvent.change(box, { target: { value: "What is this?" } });
    fireEvent.keyDown(box, { key: "Enter" });
    expect(screen.getByRole("button", { name: c.send })).toBeDisabled();

    await waitFor(() => expect(box).toHaveValue(""));
    const calls = fetchMock.mock.calls;
    expect(calls).toHaveLength(3);
    expect(calls[0][0]).toBe(`/api/sessions/s1/attachments/${idA}?name=a.png`);
    expect(calls[0][1]?.method).toBe("PUT");
    expect(calls[0][1]?.body).toBe(a);
    expect(new Headers(calls[0][1]?.headers).get("Content-Type")).toBe(
      "application/octet-stream",
    );
    expect(calls[1][0]).toBe(
      `/api/sessions/s1/attachments/${idB}?name=b%20c.png`,
    );
    expect(calls[1][1]?.body).toBe(b);
    expect(calls[2][0]).toBe("/api/sessions/s1/messages");
    expect(JSON.parse(String(calls[2][1]?.body))).toEqual({
      clientId: "0193a8f2-0000-7000-8000-000000000003",
      text: "What is this?",
      attachments: [stored(idA, "a.png"), stored(idB, "b c.png")],
    });
    expect(thumbs()).toEqual([]);
  });

  // What the upload's time changed: the message then queues.
  const longAgo = new Date(Date.now() - 10 * 60_000).toISOString();
  it.each([
    ["nothing", {}, "interrupt"],
    ["another turn", { usageTurn: { open: true, startedAt: "t2" } }, undefined],
    ["a command grown long", { toolSince: longAgo }, undefined],
    ["a question", { questionId: "q" }, undefined],
  ])(
    "with images, Ctrl+Enter interrupts only the turn it saw: %s",
    async (_, change, whenBusy) => {
      const composer = (props: object) => (
        <Composer
          sessionId="s1"
          running
          usageTurn={{ open: true, startedAt: "t1" }}
          {...props}
        />
      );
      const { container, rerender } = render(composer({}));
      pick(container, [png("a.png")]);
      await waitFor(() => expect(thumbs()).toHaveLength(1));
      let uploaded!: (r: Response) => void;
      fetchMock.mockImplementation((url) =>
        String(url).includes("/attachments/")
          ? new Promise((r) => (uploaded = r))
          : Promise.resolve(reply(202, { messageId: "m", queued: true })),
      );
      const box = container.querySelector("textarea")!;
      fireEvent.change(box, { target: { value: "What is this?" } });
      fireEvent.keyDown(box, { key: "Enter", ctrlKey: true });
      rerender(composer(change));
      uploaded(reply(200, { id: "a" }));
      await waitFor(() => expect(box).toHaveValue(""));
      const sent = fetchMock.mock.calls.find((call) =>
        String(call[0]).endsWith("/messages"),
      );
      const body = JSON.parse(String(sent?.[1]?.body)) as {
        whenBusy?: string;
      };
      expect(body).toMatchObject({ attachments: [{ id: "a" }] });
      expect(body.whenBusy).toBe(whenBusy);
    },
  );

  it("keeps text and images after a failed upload, and sends no message", async () => {
    const { container } = render(<Composer sessionId="s1" running={false} />);
    pick(container, [png("a.png"), png("b.png")]);
    await waitFor(() => expect(thumbs()).toHaveLength(2));
    fetchMock.mockResolvedValueOnce(reply(413, { code: "too_large" }));
    const box = screen.getByLabelText(c.placeholder);
    fireEvent.change(box, { target: { value: "Look" } });
    fireEvent.keyDown(box, { key: "Enter" });
    await screen.findByRole("alert");
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(box).toHaveValue("Look");
    expect(thumbs()).toEqual(["a.png", "b.png"]);
  });

  it("hands text and images on when the send fails after the composer is gone", async () => {
    const lost = vi.fn<(l: FailedSend) => void>();
    let answer: (r: Response) => void = () => {};
    fetchMock.mockReturnValueOnce(new Promise((r) => (answer = r)));
    const first = render(
      <Composer sessionId="s1" running={false} onSendLost={lost} />,
    );
    const a = png("a.png");
    pick(first.container, [a]);
    await waitFor(() => expect(thumbs()).toHaveLength(1));
    const box = screen.getByLabelText(c.placeholder);
    fireEvent.change(box, { target: { value: "Look" } });
    fireEvent.keyDown(box, { key: "Enter" });
    first.unmount();
    await act(async () => answer(reply(503, { code: "sandbox_unavailable" })));
    await waitFor(() => expect(lost).toHaveBeenCalledTimes(1));
    expect(lost.mock.calls[0][0]).toEqual({
      messageId: "0193a8f2-0000-7000-8000-000000000002",
      text: "Look",
      error: "sandbox_unavailable",
      items: [
        {
          id: "0193a8f2-0000-7000-8000-000000000001",
          name: "a.png",
          mediaType: "image/png",
          blob: a,
        },
      ],
    });

    // The session's next composer shows both again.
    render(
      <Composer
        sessionId="s1"
        running={false}
        failedSend={lost.mock.calls[0][0]}
        onFailedTaken={vi.fn()}
      />,
    );
    expect(screen.getByLabelText(c.placeholder)).toHaveValue("Look");
    await waitFor(() => expect(thumbs()).toEqual(["a.png"]));
  });

  it("hands an unsent draft to the session's next composer, the same message still", async () => {
    let kept: KeptDraft | undefined;
    const onKept = (d: KeptDraft | null) => (kept = d ?? undefined);
    const view = (strict = false) =>
      render(
        <Composer
          sessionId="s1"
          running={false}
          kept={kept}
          onKept={onKept}
          // Waits for the kept draft to be sent: the box is not empty.
          failedSend={
            strict
              ? { messageId: "m9", text: "older", error: "internal" }
              : undefined
          }
        />,
        { reactStrictMode: strict },
      );
    const first = view();
    pick(first.container, [png("a.png")]);
    await waitFor(() => expect(thumbs()).toEqual(["a.png"]));
    // Tried once: the upload got through, the message's answer did not.
    const id = "0193a8f2-0000-7000-8000-000000000001";
    const stored = { id, name: "a.png", mediaType: "image/png", size: 3 };
    fetchMock.mockResolvedValueOnce(reply(200, stored));
    fetchMock.mockResolvedValueOnce(reply(502));
    const box = () => screen.getByLabelText(c.placeholder);
    fireEvent.change(box(), { target: { value: "Look" } });
    fireEvent.keyDown(box(), { key: "Enter" });
    await screen.findByRole("alert");
    await waitFor(() => expect(box()).not.toHaveAttribute("readonly"));
    first.unmount();
    expect(kept).toMatchObject({ text: "Look", items: [{ id }] });

    const second = view(true);
    expect(box()).toHaveValue("Look");
    await waitFor(() => expect(thumbs()).toEqual(["a.png"]));
    expect(kept).toBeUndefined();
    fetchMock.mockResolvedValueOnce(reply(200, stored));
    fetchMock.mockReturnValueOnce(new Promise(() => {}));
    fireEvent.keyDown(box(), { key: "Enter" });
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(4));
    const sent = (n: number) => String(fetchMock.mock.calls[n][1]?.body);
    expect(sent(3)).toBe(sent(1));
    // On its way, the send has it: nothing to keep.
    second.unmount();
    expect(kept).toBeUndefined();
  });

  it("retries a failed send with the same attachment and client ids", async () => {
    const { container } = render(<Composer sessionId="s1" running={false} />);
    pick(container, [png("a.png")]);
    await waitFor(() => expect(thumbs()).toHaveLength(1));
    const id = "0193a8f2-0000-7000-8000-000000000001";
    const stored = { id, name: "a.png", mediaType: "image/png", size: 3 };
    fetchMock.mockResolvedValueOnce(reply(200, stored));
    fetchMock.mockResolvedValueOnce(reply(502));
    fetchMock.mockResolvedValueOnce(reply(200, stored));
    fetchMock.mockResolvedValueOnce(
      reply(202, { messageId: "m", queued: false }),
    );
    const box = screen.getByLabelText(c.placeholder);
    fireEvent.change(box, { target: { value: "Look" } });
    fireEvent.keyDown(box, { key: "Enter" });
    await screen.findByRole("alert");
    expect(box).toHaveValue("Look");
    expect(thumbs()).toEqual(["a.png"]);

    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(box).toHaveValue(""));
    const calls = fetchMock.mock.calls;
    expect(calls.map(([url]) => url)).toEqual([
      `/api/sessions/s1/attachments/${id}?name=a.png`,
      "/api/sessions/s1/messages",
      `/api/sessions/s1/attachments/${id}?name=a.png`,
      "/api/sessions/s1/messages",
    ]);
    const clientIds = [calls[1], calls[3]].map(
      ([, init]) => JSON.parse(String(init?.body)).clientId,
    );
    expect(clientIds[0]).toBe(clientIds[1]);
    expect(thumbs()).toEqual([]);
  });

  describe("with a question waiting", () => {
    const id = "0193a8f2-0000-7000-8000-000000000001";
    const stored = { id, name: "a.png", mediaType: "image/png", size: 3 };
    const urls = [
      `/api/sessions/s1/attachments/${id}?name=a.png`,
      "/api/sessions/s1/messages",
      "/api/sessions/s1/questions/q1",
    ];
    const answers = (replied: Response) => {
      fetchMock.mockResolvedValueOnce(reply(200, stored));
      fetchMock.mockResolvedValueOnce(
        reply(202, { messageId: "m", queued: true }),
      );
      fetchMock.mockResolvedValueOnce(replied);
    };
    // answer drops an image, answers with it, and gives the box.
    const answer = async (replied: Response) => {
      render(<Composer sessionId="s1" running questionId="q1" />);
      dropOnWindow([png("a.png")]);
      await waitFor(() => expect(thumbs()).toEqual(["a.png"]));
      answers(replied);
      const box = screen.getByLabelText(c.answerPlaceholder);
      fireEvent.change(box, { target: { value: "Use this" } });
      fireEvent.keyDown(box, { key: "Enter" });
      return box;
    };
    const sent = () => fetchMock.mock.calls.map(([url]) => url);
    const body = (i: number) =>
      JSON.parse(String(fetchMock.mock.calls[i][1]?.body));

    it.each<[string, () => Response]>([
      ["taken", () => reply(204)],
      [
        "the message expired the question",
        () => reply(409, { code: "request_not_pending" }),
      ],
    ])(
      "sends the images as a message, then answers: %s",
      async (_, replied) => {
        const box = await answer(replied());
        await waitFor(() => expect(box).toHaveValue(""));
        expect(sent()).toEqual(urls);
        expect(body(1)).toMatchObject({
          text: "Use this",
          attachments: [stored],
        });
        expect(body(2).text).toMatch(/^\[Flow: .*End your turn now/);
        expect(thumbs()).toEqual([]);
        expect(screen.queryByRole("alert")).toBeNull();
      },
    );

    // Withdrawn, the draft is a new message; still queued, a duplicate.
    it.each<[string, () => Response, boolean]>([
      ["withdrawn", () => reply(204), false],
      ["still queued", () => reply(502), true],
    ])("retries a failed answer, its message %s", async (_, removed, same) => {
      fetchMock.mockResolvedValue(removed());
      const box = await answer(reply(502));
      await screen.findByRole("alert");
      expect(box).toHaveValue("Use this");
      expect(thumbs()).toEqual(["a.png"]);
      const { clientId } = body(1);
      expect(sent()[3]).toBe(`/api/sessions/s1/queue/${clientId}`);
      await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
      answers(reply(204));
      fireEvent.keyDown(box, { key: "Enter" });
      await waitFor(() => expect(box).toHaveValue(""));
      expect(sent()).toHaveLength(7);
      expect(body(5).clientId === clientId).toBe(same);
      expect(sent()[4] === urls[0]).toBe(same);
    });

    it("takes a failed answer whose message already runs as sent", async () => {
      fetchMock.mockResolvedValue(reply(404, { code: "not_found" }));
      const box = await answer(reply(502));
      await waitFor(() => expect(box).toHaveValue(""));
      expect(screen.queryByRole("alert")).toBeNull();
    });

    it("hands a failed answer on under a new id", async () => {
      const lost = vi.fn<(l: FailedSend) => void>();
      let failReply: (r: Response) => void = () => {};
      const view = render(
        <Composer sessionId="s1" running questionId="q1" onSendLost={lost} />,
      );
      dropOnWindow([png("a.png")]);
      await waitFor(() => expect(thumbs()).toEqual(["a.png"]));
      fetchMock.mockResolvedValueOnce(reply(200, stored));
      fetchMock.mockResolvedValueOnce(
        reply(202, { messageId: "m", queued: true }),
      );
      fetchMock.mockReturnValueOnce(new Promise((r) => (failReply = r)));
      fetchMock.mockResolvedValueOnce(reply(204));
      const box = screen.getByLabelText(c.answerPlaceholder);
      fireEvent.change(box, { target: { value: "Use this" } });
      fireEvent.keyDown(box, { key: "Enter" });
      await waitFor(() => expect(sent()).toEqual(urls));
      view.unmount();
      await act(async () => failReply(reply(502)));
      await waitFor(() => expect(lost).toHaveBeenCalledTimes(1));
      const l = lost.mock.calls[0][0];
      expect(l).toMatchObject({ text: "Use this", questionId: "q1" });
      expect(l.messageId).not.toBe(body(1).clientId);
      expect(l.items?.[0].id).not.toBe(id);
    });
  });

  const failed = (): FailedDraft => ({
    clientId: "0193a8f2-0000-7000-8000-0000000000c1",
    text: "What is this?",
    items: [
      {
        id: "0193a8f2-0000-7000-8000-0000000000a1",
        name: "a.png",
        mediaType: "image/png",
        blob: png("a.png"),
      },
      {
        id: "0193a8f2-0000-7000-8000-0000000000a2",
        name: "b.png",
        mediaType: "image/png",
        blob: png("b.png"),
      },
    ],
    error: "sandbox_unavailable",
  });

  it("drops a landed draft with its images, but not while a question waits for it", async () => {
    const kept: KeptDraft = {
      ...failed(),
      bash: false,
      clientShell: false,
    };
    const view = (questionId?: string) => (
      <Composer
        sessionId="s1"
        running
        questionId={questionId}
        kept={kept}
        landed={(id) => id === kept.clientId}
      />
    );
    const { rerender } = render(view("q1"));
    await waitFor(() => expect(thumbs()).toEqual(["a.png", "b.png"]));
    const box = screen.getByLabelText(c.answerPlaceholder);
    expect(box).toHaveValue("What is this?");
    rerender(view());
    expect(box).toHaveValue("");
    expect(thumbs()).toEqual([]);
  });

  it("loads a failed first message once and sends it by hand under its ids", async () => {
    const draft = failed();
    const [ia, ib] = draft.items;
    const taken = vi.fn();
    render(
      <Composer
        sessionId="s1"
        running={false}
        initialDraft={draft}
        onDraftTaken={taken}
      />,
      { reactStrictMode: true },
    );
    const box = screen.getByLabelText(c.placeholder);
    await waitFor(() => expect(box).toHaveValue("What is this?"));
    expect(thumbs()).toEqual(["a.png", "b.png"]);
    expect(screen.getByRole("alert")).toHaveTextContent(
      en.errors.sandbox_unavailable,
    );
    expect(taken).toHaveBeenCalledTimes(1);
    // Nothing is sent by itself.
    expect(fetchMock).not.toHaveBeenCalled();

    const stored = (id: string, name: string) => ({
      id,
      name,
      mediaType: "image/png",
      size: 8,
    });
    fetchMock.mockResolvedValueOnce(reply(200, stored(ia.id, "a.png")));
    fetchMock.mockResolvedValueOnce(reply(200, stored(ib.id, "b.png")));
    fetchMock.mockResolvedValueOnce(
      reply(202, { messageId: "m", queued: false }),
    );
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(box).toHaveValue(""));
    const calls = fetchMock.mock.calls;
    expect(calls.map(([url]) => url)).toEqual([
      `/api/sessions/s1/attachments/${ia.id}?name=a.png`,
      `/api/sessions/s1/attachments/${ib.id}?name=b.png`,
      "/api/sessions/s1/messages",
    ]);
    expect(calls[0][1]?.body).toBe(ia.blob);
    expect(JSON.parse(String(calls[2][1]?.body))).toEqual({
      clientId: draft.clientId,
      text: "What is this?",
      attachments: [stored(ia.id, "a.png"), stored(ib.id, "b.png")],
    });
    expect(thumbs()).toEqual([]);
    // The send took the loaded error down and went through: none is left.
    expect(screen.queryByRole("alert")).toBeNull();
    expect(taken).toHaveBeenCalledTimes(1);
  });
});

describe("Composer ideas", () => {
  const c = en.composer;
  const project = { id: "p1", name: "riptide" };
  const kept = {
    id: "i1",
    projectId: "p1",
    text: "Admin UI",
    createdAt: "2026-12-10T10:00:00Z",
  };
  const ideasRoute = "POST /api/projects/p1/ideas";
  const box = () => screen.getByLabelText(c.placeholder);
  const type = (value: string) =>
    fireEvent.change(box(), { target: { value } });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("keeps a text that begins with /idea for the project and sends no message", async () => {
    const calls = routeFetch({ [ideasRoute]: json(201, kept) });
    const onSend = sending(true);
    const { container } = render(
      <Composer
        sessionId="s1"
        project={project}
        running={false}
        onSend={onSend}
      />,
    );
    type("/idea  Admin UI ");
    expect(container.querySelector(".composer")).toHaveClass("idea");
    expect(
      screen.getByText(c.ideaFor.replace("{{project}}", "riptide")),
    ).toBeInTheDocument();
    expect(screen.getByText(c.ideaStays)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: c.ideaSave }));

    const saved = await screen.findByRole("status");
    expect(saved).toHaveTextContent(
      c.ideaSaved.replace("{{project}}", "riptide"),
    );
    expect(saved).toHaveTextContent("10.12.2026");
    expect(calls).toEqual([
      {
        method: "POST",
        url: "/api/projects/p1/ideas",
        body: { text: "Admin UI" },
      },
    ]);
    expect(onSend).not.toHaveBeenCalled();
    expect(box()).toHaveValue("");
    expect(container.querySelector(".composer")).not.toHaveClass("idea");

    // The next text takes the line down.
    type("x");
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("keeps the text and tells the failure when the idea is refused", async () => {
    const calls = routeFetch({
      [ideasRoute]: [json(500, { code: "internal" }), json(201, kept)],
      // Another idea, and the same one done before: neither is this one.
      "GET /api/projects/p1/ideas": json(200, [
        { ...kept, id: "i2", text: "Admin UI for downloads" },
        { ...kept, id: "i3", doneAt: "2026-12-11T10:00:00Z" },
      ]),
    });
    render(<Composer sessionId="s1" project={project} running={false} />);
    type("/idea Admin UI");
    fireEvent.keyDown(box(), { key: "Enter" });
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.internal,
    );
    await waitFor(() => expect(box()).not.toHaveAttribute("readonly"));
    expect(box()).toHaveValue("/idea Admin UI");
    expect(screen.queryByRole("status")).not.toBeInTheDocument();

    // The retry keeps it and takes the failure down.
    fireEvent.keyDown(box(), { key: "Enter" });
    await screen.findByRole("status");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(calls.map((x) => x.method)).toEqual(["POST", "GET", "POST"]);
    expect(box()).toHaveValue("");
  });

  it("does not keep an idea twice whose answer was lost", async () => {
    const calls = routeFetch({
      [ideasRoute]: json(502),
      "GET /api/projects/p1/ideas": json(200, [kept]),
    });
    render(<Composer sessionId="s1" project={project} running={false} />);
    type("/idea Admin UI");
    fireEvent.keyDown(box(), { key: "Enter" });
    await screen.findByRole("alert");
    await waitFor(() => expect(box()).not.toHaveAttribute("readonly"));
    fireEvent.keyDown(box(), { key: "Enter" });
    expect(await screen.findByRole("status")).toHaveTextContent("10.12.2026");
    expect(calls.map((x) => x.method)).toEqual(["POST", "GET"]);
    expect(box()).toHaveValue("");
  });
});
