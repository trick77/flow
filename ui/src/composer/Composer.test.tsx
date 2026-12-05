import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { mk } from "../test/flowEvents";
import { foldEvents } from "../timeline/fold";
import { emptyStream, reduceStream } from "../timeline/state";
import { Composer, type SendOutcome } from "./Composer";

const en = resources.en;

// An onSend whose parent shows an echo (shown) or not.
const sending = (shown: boolean) =>
  vi.fn(
    (
      _echo: { messageId: string; text: string; ts: string },
      _outcome: Promise<SendOutcome>,
    ) => shown,
  );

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
    expect(box).toHaveValue(" hello ");
    // Back in its own box: the parent keeps nothing for it.
    await expect(
      (onSend.mock.calls[0] as unknown[])[1] as Promise<unknown>,
    ).resolves.toEqual({
      ok: false,
      error: "session_archived",
      returned: true,
    });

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
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  });

  it("says a failure found no box when the composer is gone", async () => {
    let answer: (r: Response) => void = () => {};
    fetchMock.mockReturnValueOnce(new Promise((r) => (answer = r)));
    const onSend = sending(true);
    const { unmount } = render(
      <Composer sessionId="s1" running={false} onSend={onSend} />,
    );
    const box = screen.getByLabelText(en.composer.placeholder);
    fireEvent.change(box, { target: { value: "hello" } });
    fireEvent.keyDown(box, { key: "Enter" });
    unmount();
    answer(reply(409, { code: "session_archived" }));
    await expect(
      (onSend.mock.calls[0] as unknown[])[1] as Promise<unknown>,
    ).resolves.toEqual({
      ok: false,
      error: "session_archived",
      returned: false,
    });
  });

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

    it("is not taken while a question waits or in bash mode", () => {
      const onTaken = vi.fn();
      const { rerender } = render(
        <Composer
          sessionId="s1"
          running
          questionId="q1"
          failedSend={failed}
          onFailedTaken={onTaken}
        />,
      );
      expect(screen.getByLabelText(en.composer.answerPlaceholder)).toHaveValue(
        "",
      );
      rerender(<Composer sessionId="s1" running={false} />);
      fireEvent.change(screen.getByLabelText(en.composer.placeholder), {
        target: { value: "!" },
      });
      rerender(
        <Composer
          sessionId="s1"
          running={false}
          failedSend={failed}
          onFailedTaken={onTaken}
        />,
      );
      expect(
        screen.getByLabelText(en.composer.bashPlaceholder.replace(/\s+/g, " ")),
      ).toHaveValue("");
      expect(onTaken).not.toHaveBeenCalled();
    });
  });

  it("ignores an empty message", () => {
    render(<Composer sessionId="s1" running={false} />);
    const box = screen.getByLabelText(en.composer.placeholder);
    fireEvent.change(box, { target: { value: "   " } });
    fireEvent.keyDown(box, { key: "Enter" });
    expect(fetchMock).not.toHaveBeenCalled();
  });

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

  it("shows the session's agent, model and mode read-only without a catalog", () => {
    render(
      <Composer
        sessionId="s1"
        running={false}
        provider="claude"
        model="claude-opus-5-5"
        mode="accept_edits"
        projectName="riptide"
      />,
    );
    expect(screen.getByText("Runs in riptide")).toBeInTheDocument();
    expect(
      screen.getByRole("img", { name: "Model: Claude Code, claude-opus-5-5" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("img", { name: "Permission mode: Accept edits" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Model/ })).toBeNull();
  });

  it("passes an orchestrated session's role to the pickers", () => {
    render(
      <Composer
        sessionId="s1"
        running={false}
        provider="claude"
        role="orchestrator"
        model="claude-opus-5-5"
        effort="xhigh"
        mode="ask"
        catalog={{
          providers: [
            {
              provider: "claude",
              available: true,
              models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
              efforts: ["low", "high", "xhigh"],
            },
          ],
          modes: ["ask"],
        }}
      />,
    );
    expect(
      screen.getByRole("img", { name: "Model: Claude Code, Orchestrated" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Effort:/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /^Model:/ })).toBeNull();
  });

  it("passes the session's effort to its picker", () => {
    render(
      <Composer
        sessionId="s1"
        running={false}
        provider="claude"
        model="claude-opus-5-5"
        effort="xhigh"
        mode="ask"
        catalog={{
          providers: [
            {
              provider: "claude",
              available: true,
              models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
              efforts: ["low", "high", "xhigh"],
            },
          ],
          modes: ["ask"],
        }}
      />,
    );
    expect(
      screen.getByRole("button", { name: "Effort: Extra high" }),
    ).toBeInTheDocument();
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
    fireEvent.keyDown(box, { key: "Enter" });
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

  it("lists the queue above the box", () => {
    render(
      <Composer
        sessionId="s1"
        running
        queue={[{ messageId: "m1", text: "Then open a draft PR" }]}
      />,
    );
    const group = screen.getByRole("group", { name: en.composer.queueLabel });
    expect(group).toHaveTextContent("Then open a draft PR");
  });

  it("shows the model id without a catalog and skips an unknown mode", () => {
    render(
      <Composer
        sessionId="s1"
        running={false}
        provider="opencode"
        model="qwen"
        mode={"yolo" as never}
      />,
    );
    expect(
      screen.getByRole("img", { name: "Model: OpenCode, qwen" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("img", { name: /Permission mode/ })).toBeNull();
  });

  it("has no stop button while idle", () => {
    render(<Composer sessionId="s1" running={false} />);
    expect(screen.queryByRole("button", { name: en.composer.stop })).toBeNull();
    expect(
      screen.queryByRole("button", { name: en.composer.stopBackground }),
    ).toBeNull();
  });

  it("stops background work while no turn runs, and sends, not queues", () => {
    fetchMock.mockResolvedValueOnce(reply(204));
    render(<Composer sessionId="s1" running={false} background />);
    expect(screen.queryByRole("button", { name: en.composer.stop })).toBeNull();
    expect(
      screen.getByRole("button", { name: en.composer.send }),
    ).toBeInTheDocument();
    const stop = screen.getByRole("button", {
      name: en.composer.stopBackground,
    });
    expect(stop).toHaveTextContent(en.composer.stopLabel);
    fireEvent.click(stop);
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1/interrupt");
    const init = fetchMock.mock.calls[0][1];
    expect(init?.method).toBe("POST");
    expect(init?.body).toBe('{"background":true}');
    expect((init?.headers as Record<string, string>)["Content-Type"]).toBe(
      "application/json",
    );
  });

  it("names the stop button for the turn while one runs and stops the turn", () => {
    fetchMock.mockResolvedValueOnce(reply(204));
    render(<Composer sessionId="s1" running background />);
    const stop = screen.getByRole("button", { name: en.composer.stop });
    expect(
      screen.queryByRole("button", { name: en.composer.stopBackground }),
    ).toBeNull();
    fireEvent.click(stop);
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1/interrupt");
    expect(fetchMock.mock.calls[0][1]?.body).toBeUndefined();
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

  it("switches on for pasted text that starts with '!'", () => {
    render(<Composer sessionId="s1" running={false} />);
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!ls -la" },
    });
    expect(bashBox()).toHaveValue("ls -la");
  });

  it("keeps a '!' in the middle of a message as text", () => {
    render(<Composer sessionId="s1" running={false} />);
    const box = screen.getByLabelText(c.placeholder);
    fireEvent.change(box, { target: { value: "Hi" } });
    fireEvent.change(box, { target: { value: "!Hi" } });
    expect(screen.getByLabelText(c.placeholder)).toHaveValue("!Hi");
  });

  it("leaves on Esc, and on Backspace in an empty box", () => {
    render(<Composer sessionId="s1" running={false} />);
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!pwd" },
    });
    fireEvent.keyDown(bashBox(), { key: "Escape" });
    expect(screen.getByLabelText(c.placeholder)).toHaveValue("pwd");

    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "" },
    });
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!" },
    });
    // Backspace with text left deletes text, it stays in bash mode.
    fireEvent.change(bashBox(), { target: { value: "x" } });
    fireEvent.keyDown(bashBox(), { key: "Backspace" });
    expect(bashBox()).toBeInTheDocument();
    fireEvent.change(bashBox(), { target: { value: "" } });
    fireEvent.keyDown(bashBox(), { key: "Backspace" });
    expect(screen.getByLabelText(c.placeholder)).toHaveValue("");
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
    fireEvent.keyDown(bashBox(), { key: "Enter" });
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

  it("keeps a '!' as text while a question waits", async () => {
    fetchMock.mockResolvedValueOnce(reply(204));
    render(<Composer sessionId="s1" running questionId="q1" />);
    const box = screen.getByLabelText(c.answerPlaceholder);
    fireEvent.change(box, { target: { value: "!yes" } });
    expect(box).toHaveValue("!yes");
    expect(screen.queryByLabelText(bashLabel)).toBeNull();
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(box).toHaveValue(""));
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1/questions/q1");
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      text: "!yes",
    });
  });

  it("stops only the commands with no turn and no background work", () => {
    fetchMock.mockResolvedValue(reply(204));
    render(<Composer sessionId="s1" running={false} shellRunning />);
    expect(screen.queryByRole("button", { name: c.stopBackground })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: c.stopShell }));
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1/interrupt");
    expect(fetchMock.mock.calls[0][1]?.body).toBe('{"shells":true}');
  });

  describe("with the fold's shell flag", () => {
    const shellRunning = (detached: boolean) => {
      const events = [
        mk(
          "tool.started",
          {
            toolId: "sh-1",
            name: "Bash",
            kind: "bash",
            command: detached ? "npm run dev &" : "sleep 60",
            origin: "user",
          },
          { seq: 1 },
        ),
        ...(detached
          ? [
              mk(
                "tool.finished",
                {
                  toolId: "sh-1",
                  status: "ok",
                  result: { exitCode: 0 },
                  detached: true,
                },
                { seq: 2 },
              ),
            ]
          : []),
      ];
      const state = events.reduce(
        (s, event) => reduceStream(s, { type: "event", event }),
        emptyStream,
      );
      return foldEvents(state).shellRunning;
    };
    const stops = () => [c.stop, c.stopShell, c.stopBackground];

    it("offers no stop while only a command's leftovers run", () => {
      render(
        <Composer
          sessionId="s1"
          running={false}
          shellRunning={shellRunning(true)}
        />,
      );
      for (const name of stops()) {
        expect(screen.queryByRole("button", { name })).toBeNull();
      }
      fireEvent.change(screen.getByLabelText(c.placeholder), {
        target: { value: "!" },
      });
      for (const name of stops()) {
        expect(screen.queryByRole("button", { name })).toBeNull();
      }
    });

    it("stops a command still running", () => {
      fetchMock.mockResolvedValue(reply(204));
      render(
        <Composer
          sessionId="s1"
          running={false}
          shellRunning={shellRunning(false)}
        />,
      );
      fireEvent.click(screen.getByRole("button", { name: c.stopShell }));
      expect(fetchMock.mock.calls[0][1]?.body).toBe('{"shells":true}');
    });
  });

  it("stops background work, not the commands, outside bash mode", () => {
    fetchMock.mockResolvedValue(reply(204));
    render(<Composer sessionId="s1" running={false} background shellRunning />);
    expect(screen.queryByRole("button", { name: c.stopShell })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: c.stopBackground }));
    expect(fetchMock.mock.calls[0][1]?.body).toBe('{"background":true}');
  });

  it("stops only the commands in bash mode while background work runs", () => {
    fetchMock.mockResolvedValue(reply(204));
    render(<Composer sessionId="s1" running={false} background shellRunning />);
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!" },
    });
    expect(screen.queryByRole("button", { name: c.stopBackground })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: c.stopShell }));
    expect(fetchMock.mock.calls[0][1]?.body).toBe('{"shells":true}');
  });

  it("stops only the commands in bash mode while a turn runs", () => {
    fetchMock.mockResolvedValue(reply(204));
    render(<Composer sessionId="s1" running shellRunning />);
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!" },
    });
    expect(screen.queryByRole("button", { name: c.stop })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: c.stopShell }));
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1/interrupt");
    expect(fetchMock.mock.calls[0][1]?.body).toBe('{"shells":true}');
  });

  it("stops the turn outside bash mode while one runs", () => {
    fetchMock.mockResolvedValue(reply(204));
    render(<Composer sessionId="s1" running shellRunning />);
    expect(screen.queryByRole("button", { name: c.stopShell })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: c.stop }));
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1/interrupt");
    expect(fetchMock.mock.calls[0][1]?.body).toBeUndefined();
  });

  it("takes a new client id when the mode changes between two sends", async () => {
    let n = 0;
    vi.spyOn(crypto, "randomUUID").mockImplementation(
      () =>
        `0193a8f2-0000-7000-8000-00000000001${++n}` as `${string}-${string}-${string}-${string}-${string}`,
    );
    fetchMock.mockRejectedValueOnce(new TypeError("network"));
    fetchMock.mockResolvedValueOnce(
      reply(202, { messageId: "m", queued: false }),
    );
    render(<Composer sessionId="s1" running={false} />);
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!ls" },
    });
    fireEvent.keyDown(bashBox(), { key: "Enter" });
    await waitFor(() => expect(screen.getByRole("alert")).toBeInTheDocument());
    // The same text, now as a message.
    fireEvent.keyDown(bashBox(), { key: "Escape" });
    const box = screen.getByLabelText(c.placeholder);
    expect(box).toHaveValue("ls");
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(box).toHaveValue(""));
    const bodies = fetchMock.mock.calls.map(([, init]) =>
      JSON.parse(String(init?.body)),
    );
    expect(bodies[0]).toMatchObject({ text: "ls", shell: true });
    expect(bodies[1]).toEqual({ clientId: bodies[1].clientId, text: "ls" });
    expect(bodies[1].clientId).not.toBe(bodies[0].clientId);
  });

  it("leaves bash mode for good when a question comes", () => {
    const { rerender } = render(<Composer sessionId="s1" running />);
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!" },
    });
    expect(bashBox()).toBeInTheDocument();
    rerender(<Composer sessionId="s1" running questionId="q1" />);
    expect(screen.getByLabelText(c.answerPlaceholder)).toBeInTheDocument();
    // Answered: a normal message again, not a shell command.
    rerender(<Composer sessionId="s1" running />);
    expect(screen.getByLabelText(c.placeholder)).toBeInTheDocument();
    expect(screen.queryByLabelText(bashLabel)).toBeNull();
  });
});
