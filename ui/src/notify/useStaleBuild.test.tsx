import { act, render, screen, waitFor, within } from "@testing-library/react";

import { streamAppEvents } from "../api";
import { forgetBackoffs } from "../api/stream";
import type { SendOutcome } from "../composer/Composer";
import { resources } from "../i18n/resources";
import {
  clearSends,
  holdsSends,
  takeFailed,
  trackSend,
} from "../shell/SessionView";
import { FakeEventSource } from "../test/fakeEventSource";
import { routeFetch, type FetchCall } from "../test/routeFetch";
import { Notifications } from "./Notifications";
import { resetNotices } from "./store";
import { useStaleBuild } from "./useStaleBuild";

const enShell = resources.en.shell;

function Harness({ unsaved }: { unsaved?: () => boolean }) {
  useStaleBuild(unsaved);
  return <Notifications />;
}

// shell is the index.html a build serves, by its entry's hash.
const shell = (hash: string) =>
  new Response(
    `<!doctype html><html><head><script type="module" src="/assets/index-${hash}.js"></script></head><body><div id="root"></div></body></html>`,
    { status: 200, headers: { "Content-Type": "text/html" } },
  );

const shellAsks = (calls: FetchCall[]) =>
  calls.filter((c) => c.url === "/").length;

// serves answers GET / with the shells of the hashes, one per call, the last
// staying; a number is an error status.
function serves(...hashes: (string | number)[]) {
  return routeFetch({
    "GET /": hashes.map((h) =>
      typeof h === "number" ? new Response("", { status: h }) : shell(h),
    ),
  });
}

let reload: ReturnType<typeof vi.fn>;
let visibility: DocumentVisibilityState;

beforeEach(() => {
  reload = vi.fn();
  vi.stubGlobal("location", { ...window.location, reload });
  visibility = "visible";
  vi.spyOn(document, "visibilityState", "get").mockImplementation(
    () => visibility,
  );
  // The page runs build "a".
  const entry = document.createElement("script");
  entry.type = "module";
  entry.setAttribute("src", "/assets/index-a.js");
  document.head.append(entry);
});

afterEach(() => {
  act(() => resetNotices());
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  document.head.innerHTML = "";
  document.body.innerHTML = "";
});

// comeBack fires the page's return to sight.
function comeBack() {
  visibility = "visible";
  act(() => {
    document.dispatchEvent(new Event("visibilitychange"));
  });
}

// box puts a text box with text in the page.
function box(text: string, readOnly = false): HTMLTextAreaElement {
  const el = document.createElement("textarea");
  el.value = text;
  el.readOnly = readOnly;
  document.body.append(el);
  return el;
}

describe("useStaleBuild", () => {
  it("reloads when the page shows again on a new build", async () => {
    const calls = serves("a", "b");
    render(<Harness />);
    await waitFor(() => expect(shellAsks(calls)).toBe(1));
    comeBack();
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
  });

  it("knows its build from its own code, not from the server's first answer", async () => {
    // The first ask already meets the new build (a deploy during the load).
    serves("b");
    render(<Harness />);
    expect(await screen.findByText(enShell.staleBuild)).toBeInTheDocument();
    comeBack();
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("offers the reload while a box holds text, and reloads once it is empty", async () => {
    const calls = serves("a", "b");
    const el = box("half a message");
    render(<Harness />);
    await waitFor(() => expect(shellAsks(calls)).toBe(1));
    comeBack();
    const notice = await screen.findByText(enShell.staleBuild);
    expect(reload).not.toHaveBeenCalled();
    const toast = notice.closest<HTMLElement>(".sb-toast")!;
    act(() => {
      within(toast)
        .getByRole("button", { name: enShell.staleBuildReload })
        .click();
    });
    expect(reload).toHaveBeenCalledTimes(1);

    el.value = "";
    comeBack();
    expect(reload).toHaveBeenCalledTimes(2);
  });

  it("holds back for a typed field and attachments, not for a read-only answer", async () => {
    serves("b");
    const field = document.createElement("input");
    field.value = "https://mcp.example";
    document.body.append(field);
    render(<Harness />);
    await screen.findByText(enShell.staleBuild);
    comeBack();
    expect(reload).not.toHaveBeenCalled();

    field.remove();
    const strip = document.createElement("li");
    strip.className = "att";
    document.body.append(strip);
    comeBack();
    expect(reload).not.toHaveBeenCalled();

    strip.remove();
    box("feedback already sent", true);
    comeBack();
    expect(reload).toHaveBeenCalledTimes(1);
  });

  describe("a message of another session, in no box", () => {
    const echo = { messageId: "m1", text: "a long message", ts: "" };
    afterEach(() => clearSends());

    it.each([false, true])(
      "holds the reload back while sent and once failed (turn running: %s)",
      async (running) => {
        serves("b");
        visibility = "hidden";
        let end!: (o: SendOutcome) => void;
        const post = new Promise<SendOutcome>((r) => (end = r));
        trackSend("s1", echo, post, running);
        render(<Harness unsaved={holdsSends} />);
        await screen.findByText(enShell.staleBuild);
        await act(async () => {
          end({ ok: false, error: "internal", returned: false });
          await post;
        });
        comeBack();
        expect(reload).not.toHaveBeenCalled();
        // A composer took it back and it was sent.
        act(() => takeFailed("s1", "m1"));
        comeBack();
        expect(reload).toHaveBeenCalledTimes(1);
      },
    );

    it("lets the reload go once it is sent", async () => {
      serves("b");
      visibility = "hidden";
      const post = Promise.resolve<SendOutcome>({ ok: true });
      trackSend("s1", echo, post, false);
      await act(async () => void (await post));
      render(<Harness unsaved={holdsSends} />);
      await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
    });
  });

  it("takes a failed ask for nothing", async () => {
    const calls = serves("a", 502, "a");
    render(<Harness />);
    await waitFor(() => expect(shellAsks(calls)).toBe(1));
    comeBack();
    await waitFor(() => expect(shellAsks(calls)).toBe(2));
    comeBack();
    await waitFor(() => expect(shellAsks(calls)).toBe(3));
    expect(reload).not.toHaveBeenCalled();
    expect(screen.queryByText(enShell.staleBuild)).toBeNull();
  });

  describe("a stream that reopens after a restart", () => {
    beforeEach(() => {
      forgetBackoffs();
      FakeEventSource.reset();
    });

    // reopen opens the app stream once more, as after a deploy.
    async function reopen(calls: FetchCall[]) {
      await waitFor(() => expect(shellAsks(calls)).toBe(1));
      const close = streamAppEvents({
        EventSource: FakeEventSource,
        onEvent: () => {},
      });
      act(() => FakeEventSource.last().open());
      await waitFor(() => expect(shellAsks(calls)).toBe(2));
      return close;
    }

    it("only offers the reload on a page in sight", async () => {
      const calls = serves("a", "b");
      render(<Harness />);
      const close = await reopen(calls);
      expect(await screen.findByText(enShell.staleBuild)).toBeInTheDocument();
      expect(reload).not.toHaveBeenCalled();
      close();
    });

    it("reloads a hidden tab", async () => {
      const calls = serves("a", "b");
      render(<Harness />);
      visibility = "hidden";
      const close = await reopen(calls);
      await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
      close();
    });
  });
});
