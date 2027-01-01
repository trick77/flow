import {
  act,
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { useEffect } from "react";

import type {
  AppEvent,
  Chat,
  ChatProposal,
  Project,
  SessionSummary,
} from "../api/types.gen";
import type { ToolKind, TurnOutcome } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { RETRY_BASE_MS } from "../sidebar/useSessions";
import { FakeEventSource } from "../test/fakeEventSource";
import { mk } from "../test/flowEvents";
import { json, routeFetch } from "../test/routeFetch";
import { ChatButton, ChatProvider, useChats, type ChatsState } from "./index";
import { forgetArchived } from "./sessionLinks";

const en = resources.en.chat;
const errs = resources.en.errors;

const QUESTION = "Why is the sky blue?";
const ANSWER = "Rayleigh scattering, in short.";
const A_ID = "0193a8f2-0000-7000-8000-000000000aaa";
const B_ID = "0193a8f2-0000-7000-8000-000000000bbb";
const C_ID = "0193a8f2-0000-7000-8000-000000000ccc";

function chat(over: Partial<Chat> & { id: string }): Chat {
  return {
    title: QUESTION,
    createdAt: "2026-12-16T10:00:00Z",
    updatedAt: "2026-12-16T11:32:00Z",
    running: false,
    failed: false,
    unread: false,
    ...over,
  };
}

function project(id: string, name: string): Project {
  return {
    id,
    name,
    repos: [],
    setup: { state: "done", repos: [] },
    createdAt: "2026-12-16T10:00:00Z",
    defaultModel: "",
    mcpServerIds: [],
  };
}

function summary(
  over: Partial<SessionSummary> & { id: string },
): SessionSummary {
  return {
    projectId: "p1",
    title: "A session",
    titlePending: false,
    provider: "claude",
    model: "claude-opus-5-5",
    mode: "auto",
    status: "done",
    unseen: false,
    repos: [],
    branch: "",
    backgroundTasks: 0,
    lastActivityAt: "2026-12-16T10:00:00Z",
    createdAt: "2026-12-16T10:00:00Z",
    ...over,
  };
}

// The chat state the provider holds, for tests to drive its followers.
let state: ChatsState | null = null;

function Harness({
  listed = new Map<string, SessionSummary>(),
  projects = [],
  onSelect = vi.fn(),
  openArchived = vi.fn(),
  hiddenView = false,
}: {
  listed?: Map<string, SessionSummary>;
  projects?: Project[];
  onSelect?: (id: string) => void;
  openArchived?: (target?: { id?: string }) => void;
  // A view kept mounted out of sight, its header's button before the shown
  // one's (New session under a session).
  hiddenView?: boolean;
}) {
  const chats = useChats();
  // The chat state the provider holds, for tests to drive its followers.
  useEffect(() => {
    state = chats;
  });
  return (
    <ChatProvider
      chats={chats}
      listed={listed}
      projects={projects}
      onSelect={onSelect}
      openArchived={openArchived}
      EventSource={FakeEventSource}
    >
      {hiddenView && (
        <section hidden>
          <header className="hdr">
            <ChatButton hidden />
          </header>
        </section>
      )}
      <header className="hdr">
        <ChatButton />
      </header>
    </ChatProvider>
  );
}

type Routes = Parameters<typeof routeFetch>[0];

function setup(
  routes: Routes = {},
  props: Parameters<typeof Harness>[0] = {},
): ReturnType<typeof routeFetch> {
  const calls = routeFetch({ "GET /api/chats": json(200, []), ...routes });
  render(<Harness {...props} />);
  return calls;
}

const button = () => screen.getByRole("button", { name: en.button });

function openPanel(): HTMLElement {
  fireEvent.click(button());
  return screen.getByRole("dialog", { name: en.title });
}

const field = () =>
  screen.getByRole("textbox", { name: en.question }) as HTMLTextAreaElement;

function type(text: string): void {
  fireEvent.change(field(), { target: { value: text } });
}

// pick clicks a chat in the recent list by its title, once it is listed.
async function pick(title: string): Promise<void> {
  fireEvent.click((await screen.findByText(title)).closest("button")!);
}

function toRecent(): void {
  fireEvent.click(screen.getByRole("button", { name: en.recent }));
}

async function openChat(title: string): Promise<void> {
  toRecent();
  await pick(title);
}

const userEvent = (text: string, seq = 1) =>
  mk("message.user", { messageId: `m${seq}`, text, origin: "user" }, { seq });

const textEvent = (text: string, seq: number) =>
  mk("assistant.text", { blockId: `b${seq}`, text }, { seq });

const turnEnd = (seq: number, outcome: TurnOutcome = "completed") =>
  mk("turn.ended", { outcome, durationMs: 100 }, { seq });

const tool = (
  toolId: string,
  name: string,
  kind: ToolKind,
  seq: number,
  on: { pattern?: string; path?: string },
) => mk("tool.started", { toolId, name, kind, ...on }, { seq });

// chatStream is the chat's open stream; fail the test when there is none.
function chatStream(id: string): FakeEventSource {
  const es = FakeEventSource.forUrl(`/api/chats/${id}/events`)[0];
  if (!es) throw new Error(`no stream for ${id}`);
  return es;
}

// send opens a chat's stream and emits frames on it.
const send = (id: string, ...events: unknown[]) =>
  act(() => {
    const es = chatStream(id);
    es.open();
    for (const e of events) es.emit("flow", e);
  });

beforeEach(() => {
  FakeEventSource.reset();
  forgetArchived();
  state = null;
});

describe("Flow chat panel", () => {
  it("opens and closes with the icon, Escape (focus back on the icon), a click outside and Close", async () => {
    setup();
    await waitFor(() => expect(state?.loaded).toBe(true));
    const icon = button();
    fireEvent.click(icon);
    expect(icon).toHaveAttribute("aria-expanded", "true");
    expect(icon).toHaveAttribute("aria-haspopup", "dialog");
    expect(field()).toHaveFocus();
    // The icon toggles it shut.
    fireEvent.click(icon);
    expect(screen.queryByRole("dialog")).toBeNull();
    // Escape closes it from anywhere inside and gives focus back.
    fireEvent.click(icon);
    fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(icon).toHaveFocus();
    // A click outside closes it.
    fireEvent.click(icon);
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("dialog")).toBeNull();
    // And the Close button says so.
    fireEvent.click(icon);
    fireEvent.click(screen.getByRole("button", { name: en.close }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(icon).toHaveFocus();
  });

  it("shows the wait until the answer streams or ends", async () => {
    const tl = resources.en.timeline;
    setup({
      // Not running in its row: the wait comes from the ask and the stream.
      "POST /api/chats": json(201, chat({ id: "c1" })),
      "POST /api/chats/c1/messages": json(204),
    });
    openPanel();
    type(QUESTION);
    fireEvent.keyDown(field(), { key: "Enter" });
    await waitFor(() => {
      chatStream("c1");
    });
    send("c1", userEvent(QUESTION, 1));
    expect(await screen.findByText(tl.workingNow)).toBeInTheDocument();
    send("c1", mk("turn.started", { messageId: "m1" }, { seq: 2, turn: "t1" }));
    expect(await screen.findByText(/^Working for /)).toBeInTheDocument();
    // Text that streams is the wait's sign itself.
    send("c1", mk("assistant.text_delta", { blockId: "b3", text: "Rayleigh" }));
    await waitFor(() => expect(screen.queryByText(/^Working/)).toBeNull());
    send("c1", textEvent(ANSWER, 3), turnEnd(4));
    expect(await screen.findByText(ANSWER)).toBeInTheDocument();
    expect(screen.queryByText(/^Working/)).toBeNull();
    // A follow-up waits from the ask on, before the stream brings it back.
    type("And at night?");
    fireEvent.keyDown(field(), { key: "Enter" });
    expect(await screen.findByText(tl.workingNow)).toBeInTheDocument();
    // Stopped before any text: the turn ends with none, the wait with it,
    // though the row the ask set still says running (no chats.updated yet).
    send(
      "c1",
      userEvent("And at night?", 5),
      mk("turn.started", { messageId: "m5" }, { seq: 6, turn: "t2" }),
      turnEnd(7, "interrupted"),
    );
    await waitFor(() => expect(screen.queryByText(/^Working/)).toBeNull());
  });

  it("stays at the bottom as the content grows without a render, until scrolled up", async () => {
    // jsdom lays nothing out: the heights are given here.
    let height = 500;
    const scrollHeight = vi
      .spyOn(Element.prototype, "scrollHeight", "get")
      .mockImplementation(() => height);
    const clientHeight = vi
      .spyOn(Element.prototype, "clientHeight", "get")
      .mockReturnValue(100);
    const observed: { el: Element; cb: () => void }[] = [];
    vi.stubGlobal(
      "ResizeObserver",
      class {
        constructor(private cb: () => void) {}
        observe(el: Element) {
          observed.push({ el, cb: this.cb });
        }
        disconnect() {}
      },
    );
    try {
      setup();
      await waitFor(() => expect(state?.loaded).toBe(true));
      const body = openPanel().querySelector(".fc-body")!;
      const grow = (to: number) => {
        height = to;
        for (const o of observed)
          if (o.el !== body && body.contains(o.el)) o.cb();
      };
      grow(700);
      expect(body.scrollTop).toBe(700);
      // That scroll's event comes once the content has grown again.
      height = 900;
      fireEvent.scroll(body);
      grow(900);
      expect(body.scrollTop).toBe(900);
      body.scrollTop = 300;
      fireEvent.scroll(body);
      grow(1100);
      expect(body.scrollTop).toBe(300);
    } finally {
      scrollHeight.mockRestore();
      clientHeight.mockRestore();
      vi.unstubAllGlobals();
    }
  });

  it("sends on Enter but not on Shift+Enter", async () => {
    const calls = setup({ "POST /api/chats": json(201, chat({ id: "c1" })) });
    openPanel();
    type(QUESTION);
    fireEvent.keyDown(field(), { key: "Enter", shiftKey: true });
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(0);
    expect(field().value).toBe(QUESTION);
    fireEvent.keyDown(field(), { key: "Enter" });
    await waitFor(() =>
      expect(
        calls.some((c) => c.method === "POST" && c.url === "/api/chats"),
      ).toBe(true),
    );
    await waitFor(() => expect(field().value).toBe(""));
  });

  // iOS: a tap that takes the field's focus shuts the keyboard, the page
  // shifts and the click lands outside the panel, which closes it unsent.
  it("leaves the focus in the field when Send or Stop is pressed", async () => {
    setup({ "POST /api/chats": json(201, chat({ id: "c1", running: true })) });
    openPanel();
    type(QUESTION);
    const sendBtn = screen.getByRole("button", { name: en.send });
    expect(fireEvent.mouseDown(sendBtn)).toBe(false);
    fireEvent.click(sendBtn);
    const stop = await screen.findByRole("button", { name: en.stop });
    expect(fireEvent.mouseDown(stop)).toBe(false);
    expect(screen.getByRole("dialog")).toBeInTheDocument();
  });

  it("stays open when a touch inside sends its mousedown outside", async () => {
    setup();
    await waitFor(() => expect(state?.loaded).toBe(true));
    openPanel();
    const dialog = screen.getByRole("dialog");
    fireEvent.pointerDown(dialog, { pointerType: "touch" });
    fireEvent.mouseDown(document.body);
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    // A touch that started outside still closes it.
    fireEvent.pointerDown(document.body, { pointerType: "touch" });
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("stays open on a click inside while a hidden view holds a button too", async () => {
    setup({}, { hiddenView: true });
    await waitFor(() => expect(state?.loaded).toBe(true));
    const dialog = openPanel();
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1);
    fireEvent.mouseDown(screen.getByText(en.lead));
    expect(screen.getByRole("dialog")).toBe(dialog);
    // A click outside still closes it.
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("turns Send into Stop while an answer runs and interrupts it", async () => {
    const calls = setup({
      "POST /api/chats": json(201, chat({ id: "c1", running: true })),
      "POST /api/chats/c1/interrupt": json(204),
    });
    openPanel();
    type(QUESTION);
    fireEvent.keyDown(field(), { key: "Enter" });
    fireEvent.click(await screen.findByRole("button", { name: en.stop }));
    await waitFor(() =>
      expect(calls.some((c) => c.url === "/api/chats/c1/interrupt")).toBe(true),
    );
  });

  it("asks a follow-up in the chat it belongs to", async () => {
    const calls = setup({
      "GET /api/chats": json(200, [chat({ id: "c1" })]),
      "POST /api/chats/c1/messages": json(204),
    });
    openPanel();
    await openChat(QUESTION);
    type("And at night?");
    fireEvent.keyDown(field(), { key: "Enter" });
    await waitFor(() =>
      expect(calls.some((c) => c.url === "/api/chats/c1/messages")).toBe(true),
    );
    expect(calls.find((c) => c.url === "/api/chats/c1/messages")?.body).toEqual(
      { text: "And at night?" },
    );
    await waitFor(() => expect(field().value).toBe(""));
  });

  it("says why a request was refused and keeps the question", async () => {
    const calls = setup({
      "GET /api/chats": json(200, [chat({ id: "c1" })]),
      "POST /api/chats/c1/messages": json(409, { code: "conflict" }),
    });
    openPanel();
    await openChat(QUESTION);
    type("And at night?");
    fireEvent.keyDown(field(), { key: "Enter" });
    expect(await screen.findByText(errs.conflict)).toBeInTheDocument();
    expect(field().value).toBe("And at night?");
    expect(calls.some((c) => c.url === "/api/chats/c1/messages")).toBe(true);
  });

  it("says why a chat could not be started and keeps the question", async () => {
    setup({ "POST /api/chats": json(503, { code: "sandbox_unavailable" }) });
    openPanel();
    type(QUESTION);
    fireEvent.keyDown(field(), { key: "Enter" });
    expect(
      await screen.findByText(errs.sandbox_unavailable),
    ).toBeInTheDocument();
    expect(field().value).toBe(QUESTION);
  });

  describe("a question whose answer was lost, asked again", () => {
    const enter = () => fireEvent.keyDown(field(), { key: "Enter" });
    const posts = (calls: ReturnType<typeof routeFetch>) =>
      calls.filter((c) => c.method === "POST").map((c) => c.url);
    // The list as the server holds it; the tests change it.
    let listed: Chat[];
    const list = () => json(200, listed);

    it("opens the chat it started, without a second one", async () => {
      // An older chat with the same question is not the one.
      const old = chat({ id: "old", title: "Why is it so?" });
      listed = [old];
      const calls = setup({
        "GET /api/chats": list,
        "POST /api/chats": () => {
          listed = [old, chat({ id: "new", title: "Why is it so?" })];
          return json(502);
        },
      });
      await waitFor(() => expect(state?.loaded).toBe(true));
      openPanel();
      type("Why  is it\nso?");
      enter();
      await screen.findByText(errs.internal);
      enter();
      await waitFor(() => expect(field().value).toBe(""));
      // The stream opens in an effect, which may run after the field emptied.
      await waitFor(() => chatStream("new"));
      expect(posts(calls)).toEqual(["/api/chats"]);
    });

    it("is not put a second time to the chat that took it", async () => {
      listed = [chat({ id: "c1" })];
      const calls = setup({
        "GET /api/chats": list,
        "POST /api/chats/c1/messages": () => {
          listed = [chat({ id: "c1", updatedAt: "2026-12-16T11:40:00Z" })];
          return json(502);
        },
      });
      openPanel();
      await openChat(QUESTION);
      type("And at night?");
      enter();
      await screen.findByText(errs.internal);
      enter();
      await waitFor(() => expect(field().value).toBe(""));
      expect(posts(calls)).toEqual(["/api/chats/c1/messages"]);
    });

    it("is sent when no chat took it", async () => {
      listed = [chat({ id: "c1" })];
      const calls = setup({
        "GET /api/chats": list,
        "POST /api/chats/c1/messages": [json(502), json(204)],
      });
      openPanel();
      await openChat(QUESTION);
      type("And at night?");
      enter();
      await screen.findByText(errs.internal);
      enter();
      await waitFor(() => expect(field().value).toBe(""));
      expect(posts(calls)).toHaveLength(2);
    });
  });

  it("names the projects the turn searched, and the archive", async () => {
    setup(
      {
        "GET /api/chats": json(200, [chat({ id: "c1" })]),
      },
      {
        projects: [
          project("aaaaaaaaaaaaaaa123456", "loom"),
          project("bbbbbbbbbbbbbb654321", "trakk"),
        ],
      },
    );
    openPanel();
    await openChat(QUESTION);
    send(
      "c1",
      userEvent(QUESTION, 1),
      mk("turn.started", { messageId: "m1" }, { seq: 2 }),
      tool("t1", "Grep", "search", 3, {
        pattern: "rate limit",
        path: "/srv/flow-work/work/loom-123456/backend",
      }),
      tool("t2", "Read", "read", 4, {
        path: "/srv/flow-work/work/trakk-654321/web/x.go",
      }),
      tool("t3", "Glob", "search", 5, {
        pattern: "**/*.md",
        path: "/srv/flow-work/work/loom-123456/.history/2026-12-01-x.md",
      }),
      turnEnd(6),
    );
    const dialog = screen.getByRole("dialog");
    await waitFor(() => expect(dialog.textContent).toContain("2 projects"));
    // Two projects: the archive is listed among them but is none.
    expect(dialog.textContent).toContain("Searched");
    expect(dialog.textContent).toContain("loom");
    expect(dialog.textContent).toContain("trakk");
    expect(dialog.textContent).toContain(en.archive);
    expect(dialog.textContent).toContain("rate limit");
  });

  it("renders a bare .svg as the chat's file, every other picture as always", async () => {
    setup({ "GET /api/chats": json(200, [chat({ id: "c1" })]) });
    openPanel();
    await openChat(QUESTION);
    send(
      "c1",
      textEvent(
        "![Dia](dia.svg) ![Pic](https://example.com/x.svg) ![File](../x.svg)",
        1,
      ),
    );
    const dialog = screen.getByRole("dialog");
    await waitFor(() =>
      expect(dialog.querySelectorAll("figure.fc-fig img")).toHaveLength(1),
    );
    const img = dialog.querySelector("figure.fc-fig img")!;
    expect(img.getAttribute("src")).toBe("/api/chats/c1/files/dia.svg");
    expect(img.getAttribute("alt")).toBe("Dia");
    expect(dialog.querySelector("a")?.getAttribute("href")).toBe(
      "https://example.com/x.svg",
    );
    expect(dialog.textContent).toContain("File (../x.svg)");
  });

  it("keeps an unknown session id plain", async () => {
    setup({ "GET /api/chats": json(200, [chat({ id: "c1" })]) });
    openPanel();
    await openChat(QUESTION);
    send("c1", textEvent(`See \`${C_ID}\`.`, 1));
    const dialog = screen.getByRole("dialog");
    await waitFor(() =>
      expect(dialog.querySelector("code")?.textContent).toBe(C_ID),
    );
    expect(dialog.querySelector("a")).toBeNull();
  });

  it("marks an unread chat on the icon and clears it after seen", async () => {
    const calls = setup({
      "GET /api/chats": json(200, [chat({ id: "c1", unread: true })]),
      "POST /api/chats/c1/seen": json(204),
    });
    await waitFor(() =>
      expect(button().querySelector(".fc-dot")).not.toBeNull(),
    );
    openPanel();
    await openChat(QUESTION);
    await waitFor(() =>
      expect(calls.some((c) => c.url === "/api/chats/c1/seen")).toBe(true),
    );
    await waitFor(() => expect(button().querySelector(".fc-dot")).toBeNull());
  });

  it("marks a running chat on the icon", async () => {
    setup({
      "GET /api/chats": json(200, [chat({ id: "c1", running: true })]),
    });
    await waitFor(() =>
      expect(button().querySelector(".fc-dot")).not.toBeNull(),
    );
  });

  it("says when the recent chats could not be loaded and loads them again on Try again", async () => {
    // Fails until the click: the list's own retry must not come before it.
    let up = false;
    setup({
      "GET /api/chats": () =>
        up
          ? json(200, [chat({ id: "c1", title: "Question 1" })])
          : json(500, { code: "internal" }),
    });
    openPanel();
    toRecent();
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(en.listFailed);
    expect(alert).toHaveTextContent(errs.internal);
    up = true;
    fireEvent.click(within(alert).getByRole("button", { name: en.retry }));
    expect(await screen.findByText("Question 1")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("lists the recent chats, marks the open one and never mixes chats up", async () => {
    const chats = [1, 2, 3, 4, 5].map((i) =>
      chat({ id: `c${i}`, title: `Question ${i}` }),
    );
    setup({ "GET /api/chats": json(200, chats) });
    openPanel();
    toRecent();
    const dialog = screen.getByRole("dialog");
    await waitFor(() =>
      expect([...dialog.querySelectorAll(".fc-row")]).toHaveLength(5),
    );
    expect(dialog.textContent).toContain(en.kept);
    expect(dialog.querySelector(".fc-row[aria-current]")).toBeNull();
    // The first chat opens, and the list marks it once shown again.
    await pick("Question 1");
    send("c1", userEvent("Asked one", 1));
    expect(await screen.findByText("Asked one")).toBeInTheDocument();
    toRecent();
    const first = dialog.querySelector(".fc-row[aria-current]");
    expect(first?.textContent).toContain("Question 1");
    expect(first?.textContent).toContain(en.open);
    // The fourth takes over; the first's late frames land nowhere.
    await pick("Question 4");
    send("c4", userEvent("Asked four", 1));
    expect(await screen.findByText("Asked four")).toBeInTheDocument();
    act(() => {
      FakeEventSource.forUrl("/api/chats/c1/events")[0].emit(
        "flow",
        userEvent("Left behind", 2),
      );
    });
    expect(screen.queryByText("Left behind")).toBeNull();
    expect(screen.queryByText("Asked one")).toBeNull();
    toRecent();
    const current = dialog.querySelector(".fc-row[aria-current]");
    expect(current?.textContent).toContain("Question 4");
    expect(current?.textContent).toContain(en.open);
  });

  it("says a failed answer and asks its question again", async () => {
    const calls = setup({
      "GET /api/chats": json(200, [chat({ id: "c1", failed: true })]),
      "POST /api/chats/c1/messages": json(204),
    });
    openPanel();
    await openChat(QUESTION);
    send("c1", userEvent(QUESTION, 1));
    expect(await screen.findByText(en.answerFailed)).toBeInTheDocument();
    const retry = screen.getByRole("button", { name: en.retry });
    fireEvent.click(retry);
    fireEvent.click(retry);
    await waitFor(() =>
      expect(calls.some((c) => c.url === "/api/chats/c1/messages")).toBe(true),
    );
    expect(
      calls.filter((c) => c.url === "/api/chats/c1/messages"),
    ).toHaveLength(1);
    expect(calls.find((c) => c.url === "/api/chats/c1/messages")?.body).toEqual(
      { text: QUESTION },
    );
  });

  it("keeps a typed draft when a failed question is asked again", async () => {
    const calls = setup({
      "GET /api/chats": json(200, [chat({ id: "c1", failed: true })]),
      "POST /api/chats/c1/messages": json(204),
    });
    openPanel();
    await openChat(QUESTION);
    send("c1", userEvent(QUESTION, 1));
    type("And at night?");
    fireEvent.click(await screen.findByRole("button", { name: en.retry }));
    await waitFor(() =>
      expect(calls.some((c) => c.url === "/api/chats/c1/messages")).toBe(true),
    );
    // The answer came: the field takes text again.
    await waitFor(() => expect(screen.queryByText(en.answerFailed)).toBeNull());
    expect(field().value).toBe("And at night?");
  });

  it("stays on the chat picked while a new one was being made", async () => {
    let answer: (r: Response) => void = () => {};
    setup({
      "GET /api/chats": json(200, [chat({ id: "c2", title: "Older" })]),
      "POST /api/chats": () =>
        new Promise<Response>((r) => {
          answer = r;
        }) as unknown as Response,
    });
    openPanel();
    type(QUESTION);
    fireEvent.keyDown(field(), { key: "Enter" });
    await openChat("Older");
    await waitFor(() =>
      expect(FakeEventSource.forUrl("/api/chats/c2/events")).toHaveLength(1),
    );
    await act(async () => answer(json(201, chat({ id: "c1" }))));
    // The new chat is listed, but not the one on screen.
    await waitFor(() =>
      expect(state!.chats?.some((c) => c.id === "c1")).toBe(true),
    );
    expect(FakeEventSource.forUrl("/api/chats/c1/events")).toHaveLength(0);
  });

  it("leaves an Enter that confirms an input method's candidate alone", () => {
    const calls = setup();
    openPanel();
    type(QUESTION);
    fireEvent.keyDown(field(), { key: "Enter", keyCode: 229 });
    expect(calls.some((c) => c.method === "POST")).toBe(false);
    expect(field().value).toBe(QUESTION);
  });

  it("takes the failure note down while its retry's answer starts", async () => {
    const calls = setup({
      "GET /api/chats": json(200, [chat({ id: "c1" })]),
      "POST /api/chats/c1/messages": json(204),
    });
    openPanel();
    await openChat(QUESTION);
    // A failed turn from the stream's own events; the row says nothing of it.
    send(
      "c1",
      userEvent(QUESTION, 1),
      mk("turn.started", { messageId: "m1" }, { seq: 2 }),
      tool("t1", "Read", "read", 3, { path: "x.go" }),
      turnEnd(4, "error"),
    );
    const retry = await screen.findByRole("button", { name: en.retry });
    fireEvent.click(retry);
    await waitFor(() =>
      expect(calls.some((c) => c.url === "/api/chats/c1/messages")).toBe(true),
    );
    // The row says the answer runs; no stream event says anything new yet.
    await waitFor(() => expect(screen.queryByText(en.answerFailed)).toBeNull());
    expect(screen.queryByRole("button", { name: en.retry })).toBeNull();
    fireEvent.click(retry);
    expect(
      calls.filter((c) => c.url === "/api/chats/c1/messages"),
    ).toHaveLength(1);
  });

  it("keeps a failed answer's note off the next question while it is answered", async () => {
    setup({ "GET /api/chats": json(200, [chat({ id: "c1" })]) });
    openPanel();
    await openChat(QUESTION);
    // The row says nothing of a failure: the turn's own outcome does.
    send(
      "c1",
      userEvent(QUESTION, 1),
      mk("turn.started", { messageId: "m1" }, { seq: 2 }),
      tool("t1", "Read", "read", 3, { path: "x.go" }),
      turnEnd(4, "error"),
    );
    expect(await screen.findByText(en.answerFailed)).toBeInTheDocument();
    // The next question: the failed answer is no longer the last one asked.
    send(
      "c1",
      userEvent("And at night?", 5),
      mk("turn.started", { messageId: "m2" }, { seq: 6 }),
    );
    expect(screen.queryByText(en.answerFailed)).toBeNull();
  });

  it("takes one question at a time", async () => {
    const calls = setup({ "POST /api/chats": json(201, chat({ id: "c1" })) });
    openPanel();
    type(QUESTION);
    fireEvent.keyDown(field(), { key: "Enter" });
    // The request is out: the panel takes nothing more meanwhile.
    expect(field()).toBeDisabled();
    expect(screen.getByRole("button", { name: en.send })).toBeDisabled();
    fireEvent.keyDown(field(), { key: "Enter" });
    fireEvent.click(screen.getByRole("button", { name: en.send }));
    await waitFor(() =>
      expect(
        calls.filter((c) => c.method === "POST" && c.url === "/api/chats"),
      ).toHaveLength(1),
    );
  });

  it("brings Send back for a chat whose unit died mid-answer", async () => {
    setup({ "GET /api/chats": json(200, [chat({ id: "c1", failed: true })]) });
    openPanel();
    await openChat(QUESTION);
    // No turn.ended: the fold stays open while the row says the answer is
    // over and failed. The row is what the chat stands on.
    send(
      "c1",
      userEvent(QUESTION, 1),
      mk("turn.started", { messageId: "m1" }, { seq: 2 }),
    );
    expect(screen.getByRole("button", { name: en.send })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: en.stop })).toBeNull();
    expect(await screen.findByText(en.answerFailed)).toBeInTheDocument();
  });

  it("takes no question from the keyboard while an answer runs", async () => {
    const calls = setup({
      "GET /api/chats": json(200, [chat({ id: "c1", running: true })]),
    });
    openPanel();
    await openChat(QUESTION);
    type("And at night?");
    fireEvent.keyDown(field(), { key: "Enter" });
    expect(calls.some((c) => c.url === "/api/chats/c1/messages")).toBe(false);
    expect(field().value).toBe("And at night?");
  });

  it("marks the chat seen again after a failed try", async () => {
    const calls = setup({
      "GET /api/chats": [
        json(200, [chat({ id: "c1", unread: true })]),
        json(200, [chat({ id: "c1", unread: true })]),
      ],
      "POST /api/chats/c1/seen": [
        json(503, { code: "sandbox_unavailable" }),
        json(204),
      ],
    });
    openPanel();
    await openChat(QUESTION);
    await waitFor(() =>
      expect(calls.filter((c) => c.url === "/api/chats/c1/seen")).toHaveLength(
        1,
      ),
    );
    // The first try failed; the chat's next change tries again.
    await act(async () => {});
    act(() => {
      state!.follower.onEvent({ kind: "chats.updated" } as AppEvent);
    });
    await waitFor(() =>
      expect(calls.filter((c) => c.url === "/api/chats/c1/seen")).toHaveLength(
        2,
      ),
    );
  });
});

describe("useChats", () => {
  afterEach(() => vi.useRealTimers());

  it("does not list an evicted chat again on a late answer", async () => {
    const c1 = chat({ id: "c1" });
    routeFetch({ "GET /api/chats": [json(200, [c1]), json(200, [])] });
    const { result } = renderHook(() => useChats());
    await waitFor(() => expect(result.current.chats).toEqual([c1]));
    act(() => result.current.follower.onEvent({ kind: "chats.updated" }));
    await waitFor(() => expect(result.current.chats).toEqual([]));
    act(() => result.current.apply({ ...c1, unread: false }));
    expect(result.current.chats).toEqual([]);
    // One created here is unknown too, but listed.
    const c2 = chat({ id: "c2" });
    act(() => result.current.apply(c2, true));
    expect(result.current.chats).toEqual([c2]);
  });

  it("tries a load again that failed on reopen", async () => {
    vi.useFakeTimers();
    routeFetch({
      "GET /api/chats": [
        json(200, []),
        json(503, { code: "internal" }),
        json(200, [chat({ id: "c1" })]),
      ],
    });
    const { result } = renderHook(() => useChats());
    await act(() => vi.advanceTimersByTimeAsync(0));
    act(() => result.current.follower.onOpen());
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(result.current.error).toBe("internal");
    await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
    expect(result.current.error).toBeNull();
    expect(result.current.chats.map((c) => c.id)).toEqual(["c1"]);
  });
});

describe("Flow chat session links", () => {
  it("opens a listed session and closes the panel", async () => {
    const onSelect = vi.fn();
    setup(
      { "GET /api/chats": json(200, [chat({ id: "c1" })]) },
      {
        listed: new Map([
          [A_ID, summary({ id: A_ID, title: "Sidebar width" })],
        ]),
        onSelect,
      },
    );
    openPanel();
    await openChat(QUESTION);
    send("c1", textEvent(`Ran in \`${A_ID}\`.`, 1));
    fireEvent.click(await screen.findByRole("link", { name: "Sidebar width" }));
    expect(onSelect).toHaveBeenCalledWith(A_ID);
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("opens an archived session on its row and closes the panel", async () => {
    const openArchived = vi.fn();
    setup(
      {
        "GET /api/chats": json(200, [chat({ id: "c1" })]),
        "GET /api/sessions": json(200, {
          items: [summary({ id: B_ID, title: "Old chat notes" })],
        }),
      },
      { openArchived },
    );
    openPanel();
    await openChat(QUESTION);
    send("c1", textEvent(`Ran in \`${B_ID}\`.`, 1));
    fireEvent.click(
      await screen.findByRole("link", { name: "Old chat notes" }),
    );
    expect(openArchived).toHaveBeenCalledWith({ id: B_ID });
    expect(screen.queryByRole("dialog")).toBeNull();
  });
});

describe("Flow chat proposals", () => {
  const P1 = project("aaaaaaaaaaaaaaa123456", "loom");
  const items = [
    { id: A_ID, title: "Sidebar width", projectId: P1.id },
    { id: B_ID, title: "Old notes", projectId: P1.id },
    { id: C_ID, title: "Flaky test", projectId: P1.id },
  ];
  const stored = (over: Partial<ChatProposal> = {}): ChatProposal => ({
    id: "pr1",
    chatId: "c1",
    action: "archive",
    items,
    createdAt: "2026-12-16T10:00:00Z",
    results: [],
    ...over,
  });
  const PROP_URL = "/api/chats/c1/proposals/pr1";

  // proposeTurn is a turn whose one call is propose_action, its text the
  // tool's JSON (keys sorted, as Go writes a map).
  const proposeTurn = (action: ChatProposal["action"]) => [
    userEvent("Archive the done ones", 1),
    mk("turn.started", { messageId: "m1" }, { seq: 2 }),
    mk(
      "tool.started",
      { toolId: "t1", name: "mcp__flow__propose_action", kind: "mcp" },
      { seq: 3 },
    ),
    mk(
      "tool.finished",
      {
        toolId: "t1",
        status: "ok",
        output: JSON.stringify({
          action,
          count: 3,
          items: items.map((i) => ({
            id: i.id,
            title: i.title,
            project: "loom",
          })),
          note: "Nothing has been done yet.",
          proposalId: "pr1",
        }),
      },
      { seq: 4 },
    ),
    textEvent("Here they are.", 5),
    turnEnd(6),
  ];

  const onSelect = vi.fn();

  // openProposal shows the card, loaded: its head is name, its body has text.
  async function openProposal(
    routes: Routes,
    {
      action = "archive" as ChatProposal["action"],
      projects = [P1],
      name = en.propTitle.archive as string,
      text = "Old notes",
      listed = [summary({ id: A_ID, title: "Sidebar width" })],
    } = {},
  ): Promise<{
    calls: ReturnType<typeof routeFetch>;
    card: HTMLElement;
  }> {
    const calls = setup(
      { "GET /api/chats": json(200, [chat({ id: "c1" })]), ...routes },
      {
        projects,
        listed: new Map(listed.map((s) => [s.id, s])),
        onSelect,
      },
    );
    openPanel();
    await openChat(QUESTION);
    send("c1", ...proposeTurn(action));
    const card = await screen.findByRole("region", { name });
    await waitFor(() => expect(card.textContent).toContain(text));
    return { calls, card };
  }

  const applyButton = (card: HTMLElement) =>
    card.querySelector<HTMLButtonElement>(".fc-prop-foot .btn")!;

  it("shows the stored proposal with every item checked, and counts it as no search", async () => {
    const { card } = await openProposal({
      [`GET ${PROP_URL}`]: json(200, stored()),
    });
    const boxes = card.querySelectorAll<HTMLInputElement>(
      ".fc-prop-list input[type=checkbox]",
    );
    expect(boxes).toHaveLength(3);
    for (const b of boxes) expect(b).toBeChecked();
    expect(applyButton(card)).toHaveTextContent("Archive (3)");
    // A listed session opens from its row's link (its title toggles the
    // box); the project is named.
    expect(card.querySelectorAll("a")).toHaveLength(1);
    expect(card.textContent).toContain("loom");
    expect(screen.getByRole("dialog").textContent).not.toContain(
      en.searchedVerb,
    );
    fireEvent.click(screen.getByRole("link", { name: "Open Sidebar width" }));
    expect(onSelect).toHaveBeenCalledWith(A_ID);
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  describe("at a set time", () => {
    beforeEach(() => {
      vi.useFakeTimers({ toFake: ["Date"] });
      vi.setSystemTime(new Date("2026-12-31T12:00:00Z"));
    });
    afterEach(() => vi.useRealTimers());

    it("says since when a session is on the Done shelf, only on its row", async () => {
      const { card } = await openProposal(
        {
          [`GET ${PROP_URL}`]: json(200, stored({ items: items.slice(0, 2) })),
        },
        {
          listed: [
            summary({ id: A_ID, settledAt: "2026-12-12T12:00:00Z" }),
            summary({ id: B_ID }),
          ],
        },
      );
      const [shelved, other] = card.querySelectorAll(".fc-prop-row");
      expect(shelved).toHaveTextContent("done since 12.12.2026 · 19 d");
      expect(other).not.toHaveTextContent("done since");
    });
  });

  it("applies the items left checked and says what became of each", async () => {
    const { calls, card } = await openProposal({
      [`GET ${PROP_URL}`]: json(200, stored()),
      [`POST ${PROP_URL}/apply`]: json(
        200,
        stored({
          appliedAt: "2026-12-16T10:05:00Z",
          results: [
            { id: A_ID, ok: true },
            { id: C_ID, ok: false, code: "work_would_be_lost" },
          ],
        }),
      ),
    });
    fireEvent.click(screen.getByRole("checkbox", { name: /Old notes/ }));
    expect(applyButton(card)).toHaveTextContent("Archive (2)");
    fireEvent.click(applyButton(card));
    await waitFor(() =>
      expect(card.textContent).toContain("1 archived, 1 not"),
    );
    expect(
      calls.find((c) => c.method === "POST" && c.url === `${PROP_URL}/apply`)
        ?.body,
    ).toEqual({ items: [A_ID, C_ID] });
    expect(card.querySelector(".fc-prop-foot .btn")).toBeNull();
    expect(card.querySelectorAll("input")).toHaveLength(0);
    expect(card.textContent).toContain(en.propItemLost);
    expect(card.textContent).toContain(en.propItemSkipped);
    expect(screen.getAllByRole("img", { name: en.propItemOk })).toHaveLength(1);
  });

  it("toggles all items at once and applies none", async () => {
    const { card } = await openProposal({
      [`GET ${PROP_URL}`]: json(200, stored()),
    });
    const all = screen.getByRole("checkbox", { name: en.propAll });
    fireEvent.click(all);
    expect(applyButton(card)).toBeDisabled();
    expect(applyButton(card)).toHaveTextContent("Archive (0)");
    fireEvent.click(all);
    expect(applyButton(card)).toHaveTextContent("Archive (3)");
    expect(applyButton(card)).toBeEnabled();
  });

  it("reads the proposal again when it was applied already", async () => {
    const { calls, card } = await openProposal({
      [`GET ${PROP_URL}`]: [
        json(200, stored()),
        json(
          200,
          stored({
            appliedAt: "2026-12-16T10:05:00Z",
            results: items.map((i) => ({ id: i.id, ok: true })),
          }),
        ),
      ],
      [`POST ${PROP_URL}/apply`]: json(409, { code: "conflict" }),
    });
    fireEvent.click(applyButton(card));
    await waitFor(() => expect(card.textContent).toContain("3 archived"));
    expect(calls.filter((c) => c.url === PROP_URL)).toHaveLength(2);
    expect(card.querySelector("[role=alert]")).toBeNull();
  });

  it("renders no card for a failed proposal", async () => {
    setup({ "GET /api/chats": json(200, [chat({ id: "c1" })]) });
    openPanel();
    await openChat(QUESTION);
    send(
      "c1",
      userEvent(QUESTION, 1),
      mk("turn.started", { messageId: "m1" }, { seq: 2 }),
      mk(
        "tool.started",
        { toolId: "t1", name: "mcp__flow__propose_action", kind: "mcp" },
        { seq: 3 },
      ),
      mk(
        "tool.finished",
        { toolId: "t1", status: "error", output: "not_found: nothing matches" },
        { seq: 4 },
      ),
      textEvent("Nothing to archive.", 5),
      turnEnd(6),
    );
    await screen.findByText("Nothing to archive.");
    expect(document.querySelector(".fc-prop")).toBeNull();
  });

  describe("of a session to start", () => {
    const PROMPT = "Read the sidebar first.\n\n- keep **its** width\n- no mock";
    const REPO = "example/loom";
    const NEW_ID = "0193a8f2-0000-7000-8000-000000000ddd";
    const withRepo: Project = {
      ...P1,
      repos: [{ id: "r1", fullName: REPO, defaultBranch: "main" }],
    };
    const toStart = (over: Partial<ChatProposal> = {}) =>
      stored({
        action: "session_create",
        items: [
          {
            id: "0",
            title: "Sidebar remembers its width",
            projectId: P1.id,
            kind: "spec",
            prompt: PROMPT,
            repoIds: ["r1", "r-gone"],
          },
        ],
        ...over,
      });
    const started = toStart({
      appliedAt: "2026-12-16T10:05:00Z",
      results: [{ id: "0", ok: true, sessionId: NEW_ID }],
    });

    const openStart = (routes: Routes, listed: SessionSummary[] = []) =>
      openProposal(
        { [`GET ${PROP_URL}`]: json(200, toStart()), ...routes },
        {
          action: "session_create",
          projects: [withRepo],
          name: en.propTitleSession.spec,
          text: "Sidebar remembers its width",
          listed,
        },
      );
    const startedLink = () =>
      screen.findByRole("link", { name: "Sidebar remembers its width" });

    it("shows the whole session before the click, with nothing to choose", async () => {
      const { card } = await openStart({});
      expect(within(card).getByText("loom")).toBeInTheDocument();
      expect(within(card).getByText(REPO)).toBeInTheDocument();
      // A repository removed since: its id.
      expect(within(card).getByText("r-gone")).toBeInTheDocument();
      expect(card.querySelector(".prompt")?.textContent).toBe(PROMPT);
      expect(within(card).queryByRole("checkbox")).toBeNull();
      expect(applyButton(card)).toHaveTextContent(en.propVerb.session_create);
    });

    it.each([
      { row: "listed", listed: [summary({ id: NEW_ID })] },
      { row: "not listed yet", listed: [] },
    ])("starts it and links the session, $row", async ({ listed }) => {
      onSelect.mockClear();
      const { calls, card } = await openStart(
        { [`POST ${PROP_URL}/apply`]: json(200, started) },
        listed,
      );
      fireEvent.click(applyButton(card));
      const link = await startedLink();
      expect(calls.find((c) => c.url === `${PROP_URL}/apply`)?.body).toEqual({
        items: ["0"],
      });
      expect(within(card).queryByRole("button")).toBeNull();
      expect(link).toHaveAttribute("href", `/session/${NEW_ID}`);
      // Seen after the app's handlers; jsdom cannot follow the link itself.
      let toBrowser: boolean | undefined;
      const seen = (e: Event) => {
        toBrowser = !e.defaultPrevented;
        e.preventDefault();
      };
      window.addEventListener("click", seen, { once: true });
      fireEvent.click(link);
      if (listed.length > 0) {
        expect(toBrowser).toBe(false);
        expect(onSelect).toHaveBeenCalledWith(NEW_ID);
        expect(screen.queryByRole("dialog")).toBeNull();
      } else {
        // The app would show another session for one it does not list.
        expect(toBrowser).toBe(true);
        expect(onSelect).not.toHaveBeenCalled();
        expect(screen.getByRole("dialog")).toBeInTheDocument();
      }
    });

    it("says why a start failed and starts again", async () => {
      const failed = (code: "provider_unavailable" | "not_found") =>
        toStart({
          appliedAt: "2026-12-16T10:05:00Z",
          results: [{ id: "0", ok: false, code }],
        });
      const { card } = await openStart({
        [`POST ${PROP_URL}/apply`]: [
          json(200, failed("provider_unavailable")),
          json(200, failed("not_found")),
          json(200, started),
        ],
      });
      fireEvent.click(applyButton(card));
      await screen.findByText(errs.provider_unavailable);
      const again = () => within(card).getByRole("button", { name: en.retry });
      fireEvent.click(again());
      await screen.findByText(en.propGone);
      fireEvent.click(again());
      await startedLink();
      expect(within(card).queryByRole("alert")).toBeNull();
    });
  });
});
