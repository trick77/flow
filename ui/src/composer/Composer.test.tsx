import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { AgentCatalog } from "../api/types.gen";
import { formatCompact } from "../i18n/format";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { mk } from "../test/flowEvents";
import { json, routeFetch } from "../test/routeFetch";
import { foldEvents } from "../timeline/fold";
import { emptyStream, reduceStream } from "../timeline/state";
import type { FailedDraft } from "./attachments";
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

  it.each([
    ["the agent cannot take it into a turn", false, true, en.composer.queue],
    ["no turn runs", true, false, en.composer.send],
  ])("sends plainly when %s", async (_, steer, running, name) => {
    const box = typed(steer, running);
    expect(button(name)).toBeEnabled();
    expect(
      screen.queryByRole("button", { name: en.composer.queueInstead }),
    ).toBeNull();
    fireEvent.keyDown(box, { key: "Enter", altKey: true });
    expect(sentBody()).not.toHaveProperty("whenBusy");
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
  });

  it.each<[string, Partial<Parameters<typeof Composer>[0]>]>([
    ["waits for a permission", { waiting: true }],
    ["is the agent's own", { turnOpen: true, turnOrigin: "provider" }],
    [
      "is a report's",
      { turnOpen: true, turnOrigin: "user", turnFrom: "child_report" },
    ],
    [
      "is the parent's",
      { turnOpen: true, turnOrigin: "user", turnFrom: "parent_session" },
    ],
    [
      "is a peer's",
      { turnOpen: true, turnOrigin: "user", turnFrom: "peer_session" },
    ],
  ])("queues while the turn %s", async (_, props) => {
    fetchMock.mockResolvedValue(reply(202, { messageId: "m", queued: true }));
    render(
      <Composer
        sessionId="s1"
        running
        provider="claude"
        catalog={steerCatalog(true)}
        {...props}
      />,
    );
    const box = screen.getByLabelText(en.composer.placeholder);
    fireEvent.change(box, { target: { value: "Use sqlite" } });
    expect(
      screen.queryByRole("button", { name: en.composer.steer }),
    ).toBeNull();
    expect(button(en.composer.queue)).toBeEnabled();
    fireEvent.keyDown(box, { key: "Enter" });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(sentBody()).not.toHaveProperty("whenBusy");
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
  });

  it.each<[string, Partial<Parameters<typeof Composer>[0]>]>([
    ["the owner's", { turnFrom: "user" }],
    ["unknown", {}],
  ])("steers when the turn's message is %s", async (_, props) => {
    fetchMock.mockResolvedValue(reply(202, { messageId: "m", queued: true }));
    render(
      <Composer
        sessionId="s1"
        running
        provider="claude"
        catalog={steerCatalog(true)}
        turnOpen
        turnOrigin="user"
        {...props}
      />,
    );
    const box = screen.getByLabelText(en.composer.placeholder);
    fireEvent.change(box, { target: { value: "Use sqlite" } });
    expect(button(en.composer.steer)).toBeEnabled();
    fireEvent.keyDown(box, { key: "Enter" });
    expect(sentBody()).toMatchObject({ whenBusy: "steer" });
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
  });

  it("hands no shell command into the turn", async () => {
    const box = typed(true, true);
    fireEvent.change(box, { target: { value: "" } });
    fireEvent.change(box, { target: { value: "!ls" } });
    expect(
      screen.queryByRole("button", { name: en.composer.queueInstead }),
    ).toBeNull();
    fireEvent.click(button(en.composer.runShell));
    expect(sentBody()).toMatchObject({ text: "ls", shell: true });
    expect(sentBody()).not.toHaveProperty("whenBusy");
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
  });

  it("hands no answer to a question into the turn", () => {
    render(
      <Composer
        sessionId="s1"
        running
        questionId="q1"
        provider="claude"
        catalog={steerCatalog(true)}
      />,
    );
    expect(button(en.composer.answer)).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: en.composer.queueInstead }),
    ).toBeNull();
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
      />,
    );
    expect(
      screen.getByRole("img", { name: "Model: Claude Code, claude-opus-5-5" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("img", { name: "Permission mode: Accept edits" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Model/ })).toBeNull();
  });

  it("passes an orchestrated session's role and composition to the pickers", () => {
    render(
      <Composer
        sessionId="s1"
        running={false}
        provider="claude"
        role="orchestrator"
        composition="orchestrated-opencode"
        model="claude-opus-5-5"
        effort="xhigh"
        mode="auto"
        catalog={{
          providers: [
            {
              provider: "claude",
              available: true,
              capabilities: {
                taskStop: true,
                taskStopInTurn: true,
                autoAsks: true,
                planApproval: true,
                steer: true,
              },
              models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
              efforts: ["low", "high", "xhigh"],
            },
          ],
          modes: ["auto"],
        }}
      />,
    );
    expect(
      screen.getByRole("img", {
        name: `Model: Claude Code, ${en.common.agentOrchestrated}`,
      }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /effort/i })).toBeNull();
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
        mode="auto"
        catalog={{
          providers: [
            {
              provider: "claude",
              available: true,
              capabilities: {
                taskStop: true,
                taskStopInTurn: true,
                autoAsks: true,
                planApproval: true,
                steer: true,
              },
              models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
              efforts: ["low", "high", "xhigh"],
            },
          ],
          modes: ["auto"],
        }}
      />,
    );
    expect(
      screen.getByRole("button", {
        name: "Model: Claude Code, Opus 5.5, effort: Extra high",
      }),
    ).toHaveTextContent("Opus 5.5Extra high");
  });

  it("puts the pickers in a row under the box, out of its bar", () => {
    const { container } = render(
      <Composer
        sessionId="s1"
        running={false}
        provider="claude"
        model="claude-opus-5-5"
        mode="auto"
        catalog={{
          providers: [
            {
              provider: "claude",
              available: true,
              capabilities: {
                taskStop: true,
                taskStopInTurn: true,
                autoAsks: true,
                planApproval: true,
                steer: true,
              },
              models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
              efforts: ["high"],
            },
          ],
          modes: ["auto", "plan"],
        }}
      />,
    );
    const form = container.querySelector("form.composer");
    const under = container.querySelector(".comp-under");
    expect(form?.nextElementSibling).toBe(under);
    for (const name of [/^Model:/, /^Permission mode:/]) {
      const button = screen.getByRole("button", { name });
      expect(button.closest(".comp-under")).toBe(under);
      expect(button.closest(".comp-bar")).toBeNull();
    }
    expect(
      screen.getByPlaceholderText("Describe a task or ask a question"),
    ).toBeInTheDocument();
  });

  it("switches plan and auto on Shift+Tab", async () => {
    const summary = (mode: string) => ({
      summary: { id: "s1", model: "claude-opus-5-5", mode },
    });
    fetchMock.mockResolvedValueOnce(reply(200, summary("auto")));
    const onUpdated = vi.fn();
    const catalog = {
      providers: [
        {
          provider: "claude" as const,
          available: true,
          capabilities: {
            taskStop: true,
            taskStopInTurn: true,
            autoAsks: true,
            planApproval: true,
            steer: true,
          },
          models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
        },
      ],
      modes: ["plan" as const, "accept_edits" as const, "auto" as const],
    };
    const { rerender } = render(
      <Composer
        sessionId="s1"
        running={false}
        provider="claude"
        model="claude-opus-5-5"
        mode="plan"
        catalog={catalog}
        onUpdated={onUpdated}
      />,
    );
    const box = screen.getByPlaceholderText(
      "Describe a task or ask a question",
    );
    const shiftTab = () =>
      fireEvent.keyDown(box, { key: "Tab", shiftKey: true });
    // Taken: the focus does not move back.
    expect(shiftTab()).toBe(false);
    expect(
      screen.getByRole("button", { name: "Permission mode: Auto" }),
    ).toBeInTheDocument();
    // A second press while the first is under way: dropped, still taken.
    expect(shiftTab()).toBe(false);
    await waitFor(() =>
      expect(onUpdated).toHaveBeenCalledWith({ mode: "auto" }),
    );
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1");
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      mode: "auto",
    });
    // Above the cap there is nothing to switch to: the key moves the focus.
    rerender(
      <Composer
        sessionId="s1"
        running={false}
        provider="claude"
        model="claude-opus-5-5"
        mode="plan"
        modeCap="accept_edits"
        catalog={catalog}
        onUpdated={onUpdated}
      />,
    );
    expect(shiftTab()).toBe(true);
    // Plain Tab is no switch either.
    expect(fireEvent.keyDown(box, { key: "Tab" })).toBe(true);
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("renders no picker row without a session's settings", () => {
    const { container } = render(<Composer sessionId="s1" running={false} />);
    expect(container.querySelector(".comp-under")).toBeNull();
  });

  it.each([
    ["a message", undefined, en.composer.placeholder],
    ["an answer", "q1", en.composer.answerPlaceholder],
  ])("tells the parent of %s that leaves the box", async (_, q, label) => {
    fetchMock.mockResolvedValue(reply(202, { messageId: "m", queued: false }));
    const onSending = vi.fn();
    render(
      <Composer
        sessionId="s1"
        running={false}
        questionId={q}
        onSending={onSending}
      />,
    );
    const box = screen.getByLabelText(label);
    // An empty box sends nothing.
    fireEvent.keyDown(box, { key: "Enter" });
    expect(onSending).not.toHaveBeenCalled();
    fireEvent.change(box, { target: { value: "Go on" } });
    fireEvent.keyDown(box, { key: "Enter" });
    expect(onSending).toHaveBeenCalledTimes(1);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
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
    await waitFor(() => expect(bashBox()).not.toHaveAttribute("readonly"));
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
    await waitFor(() => expect(bashBox()).not.toHaveAttribute("readonly"));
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

describe("Composer attachments", () => {
  const c = en.composer;
  const fetchMock = vi.fn<typeof fetch>();
  let urls: ReturnType<typeof vi.fn>;
  let revoke: ReturnType<typeof vi.fn>;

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
    urls = vi.fn(() => `blob:${++n}`);
    revoke = vi.fn();
    URL.createObjectURL = urls as unknown as typeof URL.createObjectURL;
    URL.revokeObjectURL = revoke as unknown as typeof URL.revokeObjectURL;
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
  const removeName = (name: string) => c.attachRemove.replace("{{name}}", name);
  const files = (list: File[], types = ["Files"]) => ({
    dataTransfer: { types, files: list, dropEffect: "none" },
  });

  it("adds picked, dropped and pasted images as thumbnails", async () => {
    const { container } = render(<Composer sessionId="s1" running={false} />);
    const button = screen.getByRole("button", { name: c.actions });
    expect(button).toHaveAttribute("type", "button");
    expect(picker(container)).toHaveAttribute(
      "accept",
      "image/png,image/jpeg,image/gif,image/webp",
    );
    // The menu's item opens the file dialog and closes the menu.
    const click = vi
      .spyOn(HTMLInputElement.prototype, "click")
      .mockImplementation(() => {});
    fireEvent.click(button);
    fireEvent.click(screen.getByRole("menuitem", { name: c.attach }));
    expect(click).toHaveBeenCalledTimes(1);
    expect(click.mock.contexts[0]).toBe(picker(container));
    expect(screen.queryByRole("menu")).toBeNull();
    click.mockRestore();

    pick(container, [png("a.png"), png("b.png")]);
    await waitFor(() => expect(thumbs()).toEqual(["a.png", "b.png"]));
    expect(picker(container)).toHaveValue("");

    const form = container.querySelector("form")!;
    fireEvent.dragEnter(form, files([png("c.png")]));
    expect(screen.getByText(c.attachDrop)).toBeInTheDocument();
    // A child's enter and leave keep the overlay.
    const box = screen.getByLabelText(c.placeholder);
    fireEvent.dragEnter(box, files([png("c.png")]));
    fireEvent.dragLeave(box, files([png("c.png")]));
    expect(screen.getByText(c.attachDrop)).toBeInTheDocument();
    fireEvent.drop(form, files([png("c.png")]));
    expect(screen.queryByText(c.attachDrop)).toBeNull();
    await waitFor(() => expect(thumbs()).toEqual(["a.png", "b.png", "c.png"]));

    const pasted = fireEvent.paste(box, {
      clipboardData: {
        files: [new File([PNG_SIG], "", { type: "image/png" })],
      },
    });
    expect(pasted).toBe(false);
    await waitFor(() => expect(thumbs()).toHaveLength(4));
    expect(thumbs()[3]).toBe("image.png");
  });

  it("attaches an image dropped on the picker row", async () => {
    const { container } = render(
      <Composer
        sessionId="s1"
        running={false}
        provider="claude"
        model="claude-opus-5-5"
        mode="auto"
      />,
    );
    const row = container.querySelector(".comp-under")!;
    fireEvent.dragEnter(row, files([png("a.png")]));
    expect(screen.getByText(c.attachDrop)).toBeInTheDocument();
    fireEvent.drop(row, files([png("a.png")]));
    expect(screen.queryByText(c.attachDrop)).toBeNull();
    // The read-only pickers are images too: only the strip's count.
    const strip = () =>
      Array.from(container.querySelectorAll(".att-strip img")).map((img) =>
        img.getAttribute("alt"),
      );
    await waitFor(() => expect(strip()).toEqual(["a.png"]));
  });

  it("leaves a text paste and a drag without files alone", () => {
    const { container } = render(<Composer sessionId="s1" running={false} />);
    const box = screen.getByLabelText(c.placeholder);
    expect(
      fireEvent.paste(box, {
        clipboardData: { files: [], getData: () => "hi" },
      }),
    ).toBe(true);
    const form = container.querySelector("form")!;
    fireEvent.dragEnter(form, files([], ["text/plain"]));
    expect(screen.queryByText(c.attachDrop)).toBeNull();
  });

  it("refuses the 11th image", async () => {
    const { container } = render(<Composer sessionId="s1" running={false} />);
    pick(
      container,
      Array.from({ length: 11 }, (_, i) => png(`${i}.png`)),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(c.attachTooMany);
    expect(thumbs()).toHaveLength(10);
    // A remove changes the images: the refusal goes, none is told again.
    fireEvent.click(screen.getByRole("button", { name: removeName("0.png") }));
    expect(thumbs()).toHaveLength(9);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("keeps a message with an image out of onSend: locked box, upload first", async () => {
    const onSend = sending(true);
    const { container } = render(
      <Composer sessionId="s1" running={false} onSend={onSend} />,
    );
    pick(container, [png("a.png")]);
    await waitFor(() => expect(thumbs()).toEqual(["a.png"]));
    const id = "0193a8f2-0000-7000-8000-000000000001";
    let stored: (r: Response) => void = () => {};
    fetchMock.mockReturnValueOnce(new Promise((r) => (stored = r)));
    fetchMock.mockResolvedValueOnce(
      reply(202, { messageId: "m", queued: false }),
    );
    const box = screen.getByLabelText(c.placeholder);
    fireEvent.change(box, { target: { value: "Look" } });
    fireEvent.keyDown(box, { key: "Enter" });

    // Not shown at once: the text and image stay in the locked box while
    // the upload runs, and nothing is posted before it.
    expect(onSend).not.toHaveBeenCalled();
    expect(box).toHaveValue("Look");
    expect(box).toHaveAttribute("readonly");
    expect(thumbs()).toEqual(["a.png"]);
    expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([
      `/api/sessions/s1/attachments/${id}?name=a.png`,
    ]);

    stored(reply(200, { id, name: "a.png", mediaType: "image/png", size: 8 }));
    await waitFor(() => expect(box).toHaveValue(""));
    expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([
      `/api/sessions/s1/attachments/${id}?name=a.png`,
      "/api/sessions/s1/messages",
    ]);
    expect(JSON.parse(String(fetchMock.mock.calls[1][1]?.body))).toEqual({
      clientId: "0193a8f2-0000-7000-8000-000000000002",
      text: "Look",
      attachments: [{ id, name: "a.png", mediaType: "image/png", size: 8 }],
    });
    expect(thumbs()).toEqual([]);
    expect(onSend).not.toHaveBeenCalled();
  });

  it("loads a failed first draft over a returned text, which waits", async () => {
    const returned = {
      messageId: "0193a8f2-0000-7000-8000-0000000000f1",
      text: "returned text",
      error: "sandbox_unavailable" as const,
    };
    const onFailedTaken = vi.fn();
    const onDraftTaken = vi.fn();
    const props = {
      sessionId: "s1",
      running: false,
      failedSend: returned,
      onFailedTaken,
      onDraftTaken,
    };
    const { rerender } = render(<Composer {...props} firstPending />);
    const box = screen.getByLabelText(c.placeholder);
    // The first message is still being sent: the box stays empty.
    expect(box).toHaveValue("");
    expect(onFailedTaken).not.toHaveBeenCalled();

    const draft: FailedDraft = {
      clientId: "0193a8f2-0000-7000-8000-0000000000c1",
      text: "first message",
      items: [
        {
          id: "0193a8f2-0000-7000-8000-0000000000a1",
          name: "a.png",
          blob: png("a.png"),
        },
      ],
      error: "sandbox_unavailable",
    };
    rerender(<Composer {...props} initialDraft={draft} />);
    await waitFor(() => expect(box).toHaveValue("first message"));
    expect(thumbs()).toEqual(["a.png"]);
    expect(onDraftTaken).toHaveBeenCalledTimes(1);
    // The app clears the draft once taken; the returned text still waits:
    // the box is not empty.
    rerender(<Composer {...props} />);
    expect(box).toHaveValue("first message");
    expect(onFailedTaken).not.toHaveBeenCalled();
  });

  it("sends a plain message the early way with the actions button there", async () => {
    let answer: (r: Response) => void = () => {};
    fetchMock.mockReturnValueOnce(new Promise((r) => (answer = r)));
    const onSend = sending(true);
    render(<Composer sessionId="s1" running={false} onSend={onSend} />);
    expect(screen.getByRole("button", { name: c.actions })).toBeEnabled();
    const box = screen.getByLabelText(c.placeholder);
    fireEvent.change(box, { target: { value: "Fix it" } });
    fireEvent.keyDown(box, { key: "Enter" });

    expect(onSend).toHaveBeenCalledTimes(1);
    expect(box).toHaveValue("");
    expect(box).toHaveAttribute("readonly");
    expect(screen.getByRole("button", { name: c.actions })).toBeDisabled();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      clientId: "0193a8f2-0000-7000-8000-000000000001",
      text: "Fix it",
    });
    answer(reply(202, { messageId: "m", queued: false }));
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
    expect(screen.getByRole("button", { name: c.actions })).toBeEnabled();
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

  it("revokes a removed image's URL and all on unmount", async () => {
    const { container, unmount } = render(
      <Composer sessionId="s1" running={false} />,
    );
    pick(container, [png("a.png"), png("b.png")]);
    await waitFor(() => expect(thumbs()).toHaveLength(2));
    fireEvent.click(screen.getByRole("button", { name: removeName("a.png") }));
    expect(revoke).toHaveBeenCalledWith("blob:1");
    expect(thumbs()).toEqual(["b.png"]);
    unmount();
    expect(revoke).toHaveBeenCalledWith("blob:2");
  });

  it("takes no images in bash mode or for a question", () => {
    const { container, rerender } = render(
      <Composer sessionId="s1" running={false} questionId="q1" />,
    );
    expect(screen.queryByRole("button", { name: c.actions })).toBeNull();
    const form = container.querySelector("form")!;
    fireEvent.dragEnter(form, files([png("a.png")]));
    expect(screen.queryByText(c.attachDrop)).toBeNull();
    expect(
      fireEvent.paste(screen.getByLabelText(c.answerPlaceholder), {
        clipboardData: { files: [png("a.png")] },
      }),
    ).toBe(true);

    rerender(<Composer sessionId="s1" running={false} />);
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!" },
    });
    expect(screen.queryByRole("button", { name: c.actions })).toBeNull();
    fireEvent.drop(form, files([png("a.png")]));
    expect(thumbs()).toEqual([]);
    expect(urls).not.toHaveBeenCalled();
  });

  const failed = (): FailedDraft => ({
    clientId: "0193a8f2-0000-7000-8000-0000000000c1",
    text: "What is this?",
    items: [
      {
        id: "0193a8f2-0000-7000-8000-0000000000a1",
        name: "a.png",
        blob: png("a.png"),
      },
      {
        id: "0193a8f2-0000-7000-8000-0000000000a2",
        name: "b.png",
        blob: png("b.png"),
      },
    ],
    error: "sandbox_unavailable",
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

  it("loads a failed first message that arrives while it shows", async () => {
    const taken = vi.fn();
    const { rerender } = render(
      <Composer sessionId="s1" running={false} onDraftTaken={taken} />,
    );
    const box = screen.getByLabelText(c.placeholder);
    fireEvent.change(box, { target: { value: "typed meanwhile" } });
    const draft = failed();
    rerender(
      <Composer
        sessionId="s1"
        running={false}
        initialDraft={draft}
        onDraftTaken={taken}
      />,
    );
    await waitFor(() => expect(box).toHaveValue("What is this?"));
    expect(thumbs()).toEqual(["a.png", "b.png"]);
    expect(screen.getByRole("alert")).toHaveTextContent(
      en.errors.sandbox_unavailable,
    );
    // The same draft again (the app not yet cleared) loads nothing anew.
    rerender(
      <Composer
        sessionId="s1"
        running={false}
        initialDraft={draft}
        onDraftTaken={taken}
      />,
    );
    expect(taken).toHaveBeenCalledTimes(1);
    expect(thumbs()).toEqual(["a.png", "b.png"]);
  });

  it("gives the images fresh ids once a failed draft is edited", async () => {
    const { container } = render(<Composer sessionId="s1" running={false} />);
    pick(container, [png("a.png")]);
    await waitFor(() => expect(thumbs()).toHaveLength(1));
    const first = "0193a8f2-0000-7000-8000-000000000001";
    const stored = (id: string) => ({
      id,
      name: "a.png",
      mediaType: "image/png",
      size: 8,
    });
    fetchMock.mockResolvedValueOnce(reply(200, stored(first)));
    fetchMock.mockResolvedValueOnce(reply(502));
    const box = screen.getByLabelText(c.placeholder);
    fireEvent.change(box, { target: { value: "Look" } });
    fireEvent.keyDown(box, { key: "Enter" });
    await screen.findByRole("alert");
    await waitFor(() => expect(box).not.toHaveAttribute("readonly"));

    // Edited: another message, with ids of its own.
    fireEvent.change(box, { target: { value: "Look here" } });
    fetchMock.mockImplementation(async (input) =>
      String(input).includes("/attachments/")
        ? reply(200, stored(String(input).split("/")[5].split("?")[0]))
        : reply(202, { messageId: "m", queued: false }),
    );
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(box).toHaveValue(""));
    const calls = fetchMock.mock.calls;
    const puts = calls.filter(([, init]) => init?.method === "PUT");
    expect(puts).toHaveLength(2);
    expect(puts[0][0]).toBe(`/api/sessions/s1/attachments/${first}?name=a.png`);
    expect(puts[1][0]).not.toContain(first);
    const posts = calls.filter(([url]) => url === "/api/sessions/s1/messages");
    const [one, two] = posts.map(([, init]) => JSON.parse(String(init?.body)));
    expect(one.clientId).not.toBe(two.clientId);
    expect(two.attachments[0].id).not.toBe(first);
  });

  it("takes nothing while the first message is still being sent", () => {
    const { container, rerender } = render(
      <Composer sessionId="s1" running={false} firstPending />,
    );
    const box = screen.getByLabelText(c.placeholder);
    expect(box).toHaveAttribute("readonly");
    expect(screen.getByRole("status")).toHaveTextContent(c.firstSending);
    expect(screen.getByRole("button", { name: c.actions })).toBeDisabled();
    expect(screen.getByRole("button", { name: c.send })).toBeDisabled();
    const form = container.querySelector("form")!;
    fireEvent.dragEnter(form, files([png("a.png")]));
    expect(screen.queryByText(c.attachDrop)).toBeNull();
    fireEvent.drop(form, files([png("a.png")]));
    expect(
      fireEvent.paste(box, { clipboardData: { files: [png("b.png")] } }),
    ).toBe(true);
    fireEvent.keyDown(box, { key: "Enter" });
    expect(fetchMock).not.toHaveBeenCalled();
    expect(urls).not.toHaveBeenCalled();

    rerender(<Composer sessionId="s1" running={false} />);
    expect(box).not.toHaveAttribute("readonly");
    expect(screen.queryByText(c.firstSending)).toBeNull();
  });

  it("attaches a file copied in a file manager, its name as the only text", async () => {
    render(<Composer sessionId="s1" running={false} />);
    const box = screen.getByLabelText(c.placeholder);
    const pasted = fireEvent.paste(box, {
      clipboardData: {
        types: ["text/plain", "Files"],
        files: [png("shot.png")],
        getData: () => "shot.png",
      },
    });
    expect(pasted).toBe(false);
    await waitFor(() => expect(thumbs()).toEqual(["shot.png"]));
    expect(box).toHaveValue("");
  });

  it("pastes text when the clipboard carries text and HTML next to a picture", () => {
    render(<Composer sessionId="s1" running={false} />);
    const box = screen.getByLabelText(c.placeholder);
    const pasted = fireEvent.paste(box, {
      clipboardData: {
        types: ["text/plain", "text/html", "Files"],
        files: [png("")],
        getData: () => "A1\tB1",
      },
    });
    expect(pasted).toBe(true);
    expect(urls).not.toHaveBeenCalled();
    expect(thumbs()).toEqual([]);
  });

  it("attaches a copied image that comes with HTML but no text", async () => {
    render(<Composer sessionId="s1" running={false} />);
    const box = screen.getByLabelText(c.placeholder);
    const pasted = fireEvent.paste(box, {
      clipboardData: {
        types: ["text/html", "Files"],
        files: [png("")],
      },
    });
    expect(pasted).toBe(false);
    await waitFor(() => expect(thumbs()).toEqual(["image.png"]));
  });

  it("queues a message with images while a turn runs", async () => {
    fetchMock.mockImplementation(() =>
      Promise.resolve(reply(202, { messageId: "m", queued: true })),
    );
    const { container } = render(
      <Composer
        sessionId="s1"
        running
        provider="claude"
        catalog={steerCatalog(true)}
      />,
    );
    expect(screen.getByRole("button", { name: c.steer })).toBeInTheDocument();
    pick(container, [png("a.png")]);
    await waitFor(() => expect(thumbs()).toHaveLength(1));
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "Look" },
    });
    expect(screen.queryByRole("button", { name: c.queueInstead })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: c.queue }));
    await waitFor(() => expect(thumbs()).toHaveLength(0));
    const post = fetchMock.mock.calls.find(
      ([url]) => url === "/api/sessions/s1/messages",
    );
    const body = JSON.parse(String(post?.[1]?.body)) as object;
    expect(body).toHaveProperty("attachments");
    expect(body).not.toHaveProperty("whenBusy");
  });

  it("blocks the send while images wait and bash mode is on", async () => {
    const { container } = render(<Composer sessionId="s1" running={false} />);
    pick(container, [png("a.png")]);
    await waitFor(() => expect(thumbs()).toHaveLength(1));
    const box = screen.getByLabelText(c.placeholder);
    fireEvent.change(box, { target: { value: "!" } });
    const bashBox = screen.getByLabelText(
      c.bashPlaceholder.replace(/\s+/g, " "),
    );
    fireEvent.change(bashBox, { target: { value: "ls" } });
    expect(screen.getByText(c.attachStranded)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: c.runShell })).toBeDisabled();
    fireEvent.keyDown(bashBox, { key: "Enter" });
    expect(fetchMock).not.toHaveBeenCalled();

    // Removing them lets the command run.
    fireEvent.click(screen.getByRole("button", { name: removeName("a.png") }));
    expect(screen.queryByText(c.attachStranded)).toBeNull();
    expect(screen.getByRole("button", { name: c.runShell })).toBeEnabled();
  });
});

describe("Composer cost popover", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("reads again at the end of the log's turn, turnOpen aside", async () => {
    const fetchMock = vi.fn<typeof fetch>(async () =>
      reply(500, { code: "internal" }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const ui = (open: boolean) => (
      <Composer sessionId="s1" running turnOpen usageTurn={{ open }} />
    );
    const { rerender } = render(ui(true));
    fireEvent.click(
      screen.getByRole("button", { name: en.composer.usageOpen }),
    );
    await screen.findByRole("alert");
    const reads = () =>
      fetchMock.mock.calls.filter(([url]) => String(url).endsWith("/usage"));
    expect(reads()).toHaveLength(1);
    rerender(ui(false));
    await waitFor(() => expect(reads()).toHaveLength(2));
  });
});

describe("Composer context meter", () => {
  const c = en.composer;
  // The ring's circumference: radius 6.5 in its 18x18 viewBox.
  const RING_C = 2 * Math.PI * 6.5;
  const usage = (used: number, limit: number) =>
    c.contextUsage
      .replace("{{used}}", formatCompact(used))
      .replace("{{limit}}", formatCompact(limit));

  const ring = (used: number, limit: number) =>
    screen.getByRole("button", {
      name: c.contextOpen.replace("{{usage}}", usage(used, limit)),
    });
  const noRing = () => {
    expect(
      screen.queryByRole("button", { name: /^Context window/ }),
    ).toBeNull();
    expect(document.querySelector(".ctx-wrap")).toBeNull();
  };

  it("shows the context window as a ring at the end of the left tools", () => {
    render(
      <Composer
        sessionId="s1"
        running={false}
        context={{ tokens: 340000, limit: 367000 }}
      />,
    );
    const button = ring(340000, 367000);
    expect(button).toHaveClass("ctx-ring");
    // The figures are the tooltip of the ring inside, not the button's
    // description.
    expect(button).not.toHaveAttribute("title");
    expect(button).toHaveAccessibleDescription("");
    expect(button.querySelector(".ctx-ring-in")).toHaveAttribute(
      "title",
      usage(340000, 367000),
    );
    expect(button).toHaveAttribute("data-tone", "full");
    expect(button).toHaveTextContent("");
    expect(button.querySelector(".ctx-ring-fill")).toHaveAttribute(
      "stroke-dasharray",
      `${(340000 / 367000) * RING_C} ${RING_C}`,
    );
    const wrap = button.parentElement;
    expect(wrap).toHaveClass("ctx-wrap");
    const tools = wrap?.parentElement;
    expect(tools).toHaveClass("comp-tools");
    expect(tools?.parentElement).toHaveClass("comp-bar");
    expect(tools?.nextElementSibling).toHaveClass("grow");
    expect(wrap?.previousElementSibling).toHaveClass("usage-wrap");
    expect(wrap?.nextElementSibling).toBeNull();
    expect(screen.queryByRole("meter")).toBeNull();
  });

  it("groups the actions, the cost and the ring, apart from send", () => {
    const { container } = render(
      <Composer
        sessionId="s1"
        running={false}
        context={{ tokens: 340000, limit: 367000 }}
      />,
    );
    const tools = container.querySelector(".comp-tools")!;
    expect([...tools.children].map((el) => el.className)).toEqual([
      "pick-wrap",
      "usage-wrap",
      "ctx-wrap",
    ]);
    expect(tools.children[0]).toContainElement(
      screen.getByRole("button", { name: c.actions }),
    );
    const send = screen.getByRole("button", { name: c.send });
    expect(container.querySelector(".comp-bar")!.lastElementChild).toBe(send);
    expect(tools).not.toContainElement(send);
  });

  it("groups the cost alone without attachments and a context", () => {
    const { container } = render(<Composer sessionId="s1" running={false} />);
    // Bash mode takes no attachments.
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!" },
    });
    const tools = container.querySelector(".comp-tools")!;
    expect([...tools.children].map((el) => el.className)).toEqual([
      "usage-wrap",
    ]);
  });

  it("caps the ring at the limit", () => {
    render(
      <Composer
        sessionId="s1"
        running={false}
        context={{ tokens: 400, limit: 300 }}
      />,
    );
    expect(ring(400, 300).querySelector(".ctx-ring-fill")).toHaveAttribute(
      "stroke-dasharray",
      `${RING_C} ${RING_C}`,
    );
  });

  it("has no ring without a limit", () => {
    render(
      <Composer sessionId="s1" running={false} context={{ tokens: 5000 }} />,
    );
    noRing();
  });

  it("has no ring in bash mode", () => {
    render(
      <Composer
        sessionId="s1"
        running={false}
        context={{ tokens: 340000, limit: 367000 }}
      />,
    );
    expect(ring(340000, 367000)).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText(c.placeholder), {
      target: { value: "!" },
    });
    noRing();
  });

  it("knows of a turn that ended while the ring was away", async () => {
    vi.useFakeTimers();
    try {
      const calls = routeFetch({
        "GET /api/sessions/s1/usage": json(500, { code: "internal" }),
      });
      const ui = (open: boolean) => (
        <Composer
          sessionId="s1"
          running={open}
          usageTurn={{ open }}
          context={{ tokens: 340000, limit: 367000 }}
        />
      );
      const pass = (ms: number) =>
        act(async () => {
          await vi.advanceTimersByTimeAsync(ms);
        });
      const view = render(ui(true));
      fireEvent.change(screen.getByLabelText(c.placeholder), {
        target: { value: "!" },
      });
      noRing();
      view.rerender(ui(false));
      fireEvent.keyDown(screen.getByRole("textbox"), { key: "Escape" });
      fireEvent.click(ring(340000, 367000));
      await pass(0);
      expect(calls.map((call) => call.url)).toEqual([
        "/api/sessions/s1/usage?turns=true&tail=60",
      ]);
      await pass(1500);
      expect(calls).toHaveLength(2);
      await pass(15_000);
      expect(calls).toHaveLength(2);
    } finally {
      vi.useRealTimers();
      vi.unstubAllGlobals();
    }
  });

  it("closes the cost popover when the focus moves to the ring", async () => {
    routeFetch({
      "GET /api/sessions/s1/usage": json(500, { code: "internal" }),
    });
    try {
      render(
        <Composer
          sessionId="s1"
          running={false}
          context={{ tokens: 340000, limit: 367000 }}
        />,
      );
      fireEvent.click(screen.getByRole("button", { name: c.usageOpen }));
      expect(screen.getByRole("dialog")).toHaveAccessibleName(c.usageTitle);
      const button = ring(340000, 367000);
      act(() => button.focus());
      fireEvent.click(button);
      expect(screen.getByRole("dialog")).toHaveAccessibleName(c.contextLabel);
      expect(await screen.findByRole("alert")).toBeInTheDocument();
    } finally {
      vi.unstubAllGlobals();
    }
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

  it("takes the German /idee and any case", async () => {
    const calls = routeFetch({ [ideasRoute]: json(201, kept) });
    render(<Composer sessionId="s1" project={project} running={false} />);
    type("/IDEE Admin UI");
    fireEvent.keyDown(box(), { key: "Enter" });
    await screen.findByRole("status");
    expect(calls.map((x) => x.body)).toEqual([{ text: "Admin UI" }]);
  });

  it("sends nothing for the bare prefix, and keeps it in the box", () => {
    const calls = routeFetch({});
    render(<Composer sessionId="s1" project={project} running={false} />);
    type("/idea ");
    expect(screen.getByRole("button", { name: c.ideaSave })).toBeDisabled();
    fireEvent.keyDown(box(), { key: "Enter" });
    expect(calls).toEqual([]);
    expect(box()).toHaveValue("/idea ");
  });

  it("offers /idea for a lone slash and puts it into the box on Enter", () => {
    const calls = routeFetch({});
    const onSend = sending(true);
    render(
      <Composer
        sessionId="s1"
        project={project}
        running={false}
        onSend={onSend}
      />,
    );
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(box()).not.toHaveAttribute("aria-controls");
    type("/i");
    const list = screen.getByRole("listbox", { name: c.slashLabel });
    const option = within(list).getByRole("option", { selected: true });
    expect(option).toHaveTextContent(`/idea${c.slashIdea}`);
    expect(box()).toHaveAttribute("aria-controls", list.id);
    expect(box()).toHaveAttribute("aria-activedescendant", option.id);

    fireEvent.keyDown(box(), { key: "Enter" });
    expect(box()).toHaveValue("/idea ");
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(box()).not.toHaveAttribute("aria-activedescendant");
    expect(calls).toEqual([]);
    expect(onSend).not.toHaveBeenCalled();
  });

  it("completes with Tab and a click, and closes on Escape until the text changes", () => {
    routeFetch({});
    render(<Composer sessionId="s1" project={project} running={false} />);
    type("/");
    fireEvent.keyDown(box(), { key: "Tab" });
    expect(box()).toHaveValue("/idea ");

    type("/ID");
    fireEvent.click(screen.getByRole("option", { name: /\/idea/ }));
    expect(box()).toHaveValue("/idea ");

    type("/");
    fireEvent.keyDown(box(), { key: "Escape" });
    expect(screen.queryByRole("listbox")).toBeNull();
    type("/i");
    expect(screen.getByRole("listbox")).toBeInTheDocument();
    // The text Escape was pressed on, back later, opens the list again.
    type("");
    type("/");
    expect(screen.getByRole("listbox")).toBeInTheDocument();
  });

  it("offers no command while a send holds the box, or without a project", () => {
    routeFetch({});
    const { rerender } = render(
      <Composer
        sessionId="s1"
        project={project}
        running={false}
        firstPending
      />,
    );
    type("/");
    expect(screen.queryByRole("listbox")).toBeNull();
    fireEvent.keyDown(box(), { key: "Tab" });
    expect(box()).toHaveValue("/");

    rerender(<Composer sessionId="s1" running={false} />);
    type("/i");
    expect(screen.queryByRole("listbox")).toBeNull();
  });

  it("offers nothing once the text is no lone /token, and sends it as typed", () => {
    routeFetch({});
    const onSend = sending(true);
    render(
      <Composer
        sessionId="s1"
        project={project}
        running={false}
        onSend={onSend}
      />,
    );
    for (const text of ["/x", "/i x", " /i", "a/i"]) {
      type(text);
      expect(screen.queryByRole("listbox")).toBeNull();
    }
    type("/tmp is full");
    fireEvent.keyDown(box(), { key: "Enter" });
    expect(onSend).toHaveBeenCalled();
  });

  it("offers no command in bash mode", () => {
    routeFetch({});
    render(<Composer sessionId="s1" project={project} running={false} />);
    type("!");
    const bashBox = screen.getByLabelText(
      c.bashPlaceholder.replace(/\s+/g, " "),
    );
    fireEvent.change(bashBox, { target: { value: "/" } });
    expect(bashBox).toHaveValue("/");
    expect(screen.queryByRole("listbox")).toBeNull();
  });

  it("never sends an idea draft as a message when it has no project", () => {
    const calls = routeFetch({});
    render(<Composer sessionId="s1" running={false} />);
    type("/idea Admin UI");
    expect(screen.getByRole("button", { name: c.ideaSave })).toBeDisabled();
    fireEvent.keyDown(box(), { key: "Enter" });
    expect(calls).toEqual([]);
    expect(box()).toHaveValue("/idea Admin UI");
  });

  it("keeps an idea while a turn runs, without steering or queueing it", async () => {
    const calls = routeFetch({ [ideasRoute]: json(201, kept) });
    render(
      <Composer
        sessionId="s1"
        project={project}
        running={true}
        provider="claude"
        catalog={steerCatalog(true)}
      />,
    );
    type("/idea Admin UI");
    expect(
      screen.queryByRole("button", { name: c.queueInstead }),
    ).not.toBeInTheDocument();
    fireEvent.keyDown(box(), { key: "Enter", altKey: true });
    await screen.findByRole("status");
    expect(calls.map((x) => x.url)).toEqual(["/api/projects/p1/ideas"]);
  });

  it("keeps an idea instead of answering a waiting question", async () => {
    const calls = routeFetch({ [ideasRoute]: json(201, kept) });
    render(
      <Composer
        sessionId="s1"
        project={project}
        running={true}
        waiting
        questionId="q1"
      />,
    );
    fireEvent.change(screen.getByLabelText(c.answerPlaceholder), {
      target: { value: "/idea Admin UI" },
    });
    fireEvent.keyDown(screen.getByLabelText(c.answerPlaceholder), {
      key: "Enter",
    });
    await screen.findByRole("status");
    expect(calls.map((x) => x.url)).toEqual(["/api/projects/p1/ideas"]);
  });

  it("runs /idea as a command in bash mode", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, {}),
    });
    const { container } = render(
      <Composer sessionId="s1" project={project} running={false} />,
    );
    type("!");
    const bashBox = container.querySelector("textarea")!;
    fireEvent.change(bashBox, { target: { value: "/idea x" } });
    expect(container.querySelector(".composer")).not.toHaveClass("idea");
    fireEvent.keyDown(bashBox, { key: "Enter" });
    await waitFor(() => expect(calls.length).toBeGreaterThanOrEqual(1));
    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe("/api/sessions/s1/messages");
    expect(calls[0].body).toMatchObject({ text: "/idea x", shell: true });
  });

  it("hands a refused idea to a notice when its box is gone", async () => {
    let answer: (r: Response) => void = () => {};
    vi.stubGlobal(
      "fetch",
      vi.fn(() => new Promise<Response>((r) => (answer = r))),
    );
    const { unmount } = render(
      <Composer sessionId="s1" project={project} running={false} />,
    );
    type("/idea Admin UI");
    fireEvent.keyDown(box(), { key: "Enter" });
    // Another session shows before the server answers.
    unmount();
    await act(async () => answer(json(500, { code: "internal" })));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(c.ideaNotSaved);
    expect(alert).toHaveTextContent("Admin UI");
  });

  it("keeps the text and tells the failure when the idea is refused", async () => {
    const calls = routeFetch({
      [ideasRoute]: [json(500, { code: "internal" }), json(201, kept)],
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
    expect(calls).toHaveLength(2);
    expect(box()).toHaveValue("");
  });
});
