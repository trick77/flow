import { act, fireEvent, render, within } from "@testing-library/react";

import type { ErrorCode, Signal } from "../api/types.gen";
import { formatList, formatNumber } from "../i18n/format";
import { resources } from "../i18n/resources";
import { STORAGE_KEYS } from "../shell/storage";
import { finding, signal } from "../test/signals";

const en = resources.en.signals;
const SEEN = STORAGE_KEYS.signalsSeen;

// MARK is the mark of an owner told of everything up to noon; the builders'
// signals arrive after it.
const MARK = "2026-12-19T12:00:00Z";
const T0 = "2026-12-19T13:42:00Z";
const T1 = "2026-12-19T14:05:00Z";
const T2 = "2026-12-19T15:00:00Z";
const T3 = "2026-12-19T16:00:00Z";
const EPOCH = new Date(0).toISOString();

// The lead finding the builders give, as the notice's plain line.
const f = finding();
const leadLine = `${f.vulnId} ${f.package} ${f.version} → ${f.fixedIn}`;

// The mark lives in the hook's module for the page's life: every test gets
// a fresh module (vi.resetModules + dynamic imports) and is that page's
// first mount, alone and in any order.
type Hook = (typeof import("./useSignalNotice"))["useSignalNotice"];
type Stack = (typeof import("../notify/Notifications"))["Notifications"];

let useSignalNotice: Hook;
let Notifications: Stack;
let resetNotices: () => void;
let NOTICE_MS: number;

beforeEach(async () => {
  vi.resetModules();
  await import("../i18n");
  ({ useSignalNotice } = await import("./useSignalNotice"));
  ({ Notifications } = await import("../notify/Notifications"));
  ({ resetNotices, NOTICE_MS } = await import("../notify/store"));
});

function Harness({
  signals,
  loaded = true,
  error = null,
  onSignals = false,
  open,
}: {
  signals: Signal[];
  loaded?: boolean;
  error?: ErrorCode | null;
  onSignals?: boolean;
  open: (id?: string) => void;
}) {
  useSignalNotice(signals, loaded, error, open, onSignals);
  return <Notifications />;
}

const slot = () =>
  document.querySelector<HTMLElement>('.sb-toast[data-notice="signals-new"]');

interface Opts {
  loaded?: boolean;
  error?: ErrorCode | null;
  onSignals?: boolean;
}

// mount renders the hook and the stack; again moves it to the next list.
function mount(signals: Signal[], opts: Opts = {}) {
  const open = vi.fn();
  const view = render(<Harness signals={signals} open={open} {...opts} />);
  const again = (next: Signal[], nextOpts: Opts = opts) =>
    view.rerender(<Harness signals={next} open={open} {...nextOpts} />);
  return { open, again, ...view };
}

afterEach(() => {
  act(() => resetNotices());
  window.localStorage.clear();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("useSignalNotice", () => {
  it("stores the newest as seen on the first load and says nothing", () => {
    mount([
      signal({ id: "sig1", createdAt: T0 }),
      signal({ id: "sig2", repo: "dev/scener", createdAt: T1 }),
    ]);
    expect(slot()).toBeNull();
    expect(window.localStorage.getItem(SEEN)).toBe(T1);
  });

  it("stores the epoch on the first load of an empty list", () => {
    const { again } = mount([]);
    expect(slot()).toBeNull();
    expect(window.localStorage.getItem(SEEN)).toBe(EPOCH);
    // The first signal ever is news.
    again([signal({ id: "sig1", createdAt: T0 })]);
    expect(slot()).toHaveTextContent(en.noticeOne);
  });

  it("shows a signal that arrives after the load, and keeps it up", () => {
    vi.useFakeTimers();
    window.localStorage.setItem(SEEN, MARK);
    const s = signal({ id: "sig1", createdAt: T0 });
    const { again } = mount([]);
    expect(slot()).toBeNull();
    again([s]);
    expect(slot()).toHaveTextContent(en.noticeOne);
    expect(slot()).toHaveTextContent(`${s.repo} ${en.separator} ${leadLine}`);
    act(() => vi.advanceTimersByTime(NOTICE_MS * 10));
    expect(slot()).not.toBeNull();
  });

  it("announces at once what arrived while the owner was away", () => {
    window.localStorage.setItem(SEEN, MARK);
    mount([signal({ id: "sig1", createdAt: T0 })]);
    expect(slot()).toHaveTextContent(en.noticeOne);
  });

  it("keeps the stored mark on the module's very first mount", () => {
    window.localStorage.setItem(SEEN, MARK);
    mount([
      signal({ id: "sig1", createdAt: T0 }),
      signal({ id: "sig2", repo: "dev/scener", createdAt: T1 }),
    ]);
    expect(slot()).toHaveTextContent(
      en.noticeMany_other.replace("{{n}}", formatNumber(2)),
    );
    // The first mount overwrites nothing: what arrived while away stands.
    expect(window.localStorage.getItem(SEEN)).toBe(MARK);
  });

  it("counts several new signals, names their repos and opens the list", () => {
    window.localStorage.setItem(SEEN, MARK);
    const { open } = mount([
      signal({ id: "sig1", createdAt: T0 }),
      signal({ id: "sig2", repo: "dev/scener", createdAt: T1 }),
    ]);
    expect(slot()).toHaveTextContent(
      en.noticeMany_other.replace("{{n}}", formatNumber(2)),
    );
    expect(slot()).toHaveTextContent("trick77/trakk");
    expect(slot()).toHaveTextContent("dev/scener");
    fireEvent.click(
      within(slot()!).getByRole("button", { name: en.noticeOpen }),
    );
    expect(open).toHaveBeenCalledWith();
    expect(slot()).toBeNull();
    expect(window.localStorage.getItem(SEEN)).toBe(T1);
  });

  it("opens the one new signal by its id", () => {
    window.localStorage.setItem(SEEN, MARK);
    const { open } = mount([signal({ id: "sig1", createdAt: T0 })]);
    fireEvent.click(
      within(slot()!).getByRole("button", { name: en.noticeOpen }),
    );
    expect(open).toHaveBeenCalledWith("sig1");
  });

  it("names three repos and counts the rest", () => {
    window.localStorage.setItem(SEEN, MARK);
    mount([
      signal({ id: "sig1", repo: "a/one", createdAt: T0 }),
      signal({ id: "sig2", repo: "b/two", createdAt: T1 }),
      signal({ id: "sig3", repo: "c/three", createdAt: T2 }),
      signal({ id: "sig4", repo: "d/four", createdAt: T3 }),
    ]);
    expect(slot()).toHaveTextContent(
      `${formatList(["a/one", "b/two", "c/three"])} ${en.separator} ${en.more.replace(
        "{{n}}",
        formatNumber(1),
      )}`,
    );
    expect(slot()).not.toHaveTextContent("d/four");
  });

  it("is dismissed for good, and shows a later signal again", () => {
    window.localStorage.setItem(SEEN, MARK);
    const a = signal({ id: "sig1", createdAt: T0 });
    const { again } = mount([a]);
    expect(slot()).toHaveTextContent(en.noticeOne);
    fireEvent.click(
      within(slot()!).getByRole("button", {
        name: resources.en.notify.dismiss,
      }),
    );
    expect(slot()).toBeNull();
    expect(window.localStorage.getItem(SEEN)).toBe(T0);
    again([a]);
    expect(slot()).toBeNull();
    again([a, signal({ id: "sig2", repo: "dev/scener", createdAt: T1 })]);
    expect(slot()).toHaveTextContent(en.noticeOne);
  });

  it("updates in place when one goes, and re-announces when one comes", () => {
    window.localStorage.setItem(SEEN, MARK);
    const a = signal({ id: "sig1", createdAt: T0 });
    const b = signal({ id: "sig2", repo: "dev/scener", createdAt: T1 });
    const { again } = mount([a, b]);
    expect(slot()).toHaveTextContent(
      en.noticeMany_other.replace("{{n}}", formatNumber(2)),
    );
    const up = slot();
    again([a]);
    expect(slot()).toBe(up);
    expect(slot()).toHaveTextContent(en.noticeOne);
    again([a, b]);
    expect(slot()).not.toBe(up);
    again([]);
    expect(slot()).toBeNull();
  });

  it("has no action while the signals view shows, and stays", () => {
    window.localStorage.setItem(SEEN, MARK);
    render(
      <Harness
        signals={[signal({ id: "sig1", createdAt: T0 })]}
        open={vi.fn()}
        onSignals
      />,
    );
    expect(slot()).not.toBeNull();
    expect(
      within(slot()!).queryByRole("button", { name: en.noticeOpen }),
    ).toBeNull();
  });

  it("says the unmatched note for a signal no project holds", () => {
    window.localStorage.setItem(SEEN, MARK);
    const s = signal({ id: "sig1", createdAt: T0, status: "unmatched" });
    mount([s]);
    expect(slot()).toHaveTextContent(
      en.unmatchedNote.replace("{{repo}}", s.repo),
    );
  });

  it("shows and stores nothing before the first load answers", () => {
    const old = signal({ id: "sig1", createdAt: T0 });
    const { again } = mount([old], { loaded: false });
    expect(slot()).toBeNull();
    expect(window.localStorage.getItem(SEEN)).toBeNull();
    again([old], { loaded: true });
    expect(slot()).toBeNull();
    expect(window.localStorage.getItem(SEEN)).toBe(T0);
  });

  it("shows and stores nothing while the list is in error", () => {
    const a = signal({ id: "sig1", createdAt: T0 });
    const b = signal({ id: "sig2", repo: "dev/scener", createdAt: T1 });
    const c = signal({ id: "sig3", repo: "trick77/loom", createdAt: T2 });
    const { again } = mount([a], { error: "internal" });
    expect(slot()).toBeNull();
    expect(window.localStorage.getItem(SEEN)).toBeNull();
    // Nothing is raised while the list is in error, not even for a new one.
    again([a, b], { error: "internal" });
    expect(slot()).toBeNull();
    expect(window.localStorage.getItem(SEEN)).toBeNull();
    // Once it answers, the backlog is not announced…
    again([a, b], { error: null });
    expect(slot()).toBeNull();
    expect(window.localStorage.getItem(SEEN)).toBe(T1);
    // …but a later signal is.
    again([a, b, c], { error: null });
    expect(slot()).toHaveTextContent(en.noticeOne);
  });

  it("keeps the notice up while the list is in error", () => {
    window.localStorage.setItem(SEEN, MARK);
    const a = signal({ id: "sig1", createdAt: T0 });
    const { again } = mount([a]);
    expect(slot()).toHaveTextContent(en.noticeOne);
    again([a], { error: "internal" });
    expect(slot()).toHaveTextContent(en.noticeOne);
    // Dismissing it still works, error or not.
    fireEvent.click(
      within(slot()!).getByRole("button", {
        name: resources.en.notify.dismiss,
      }),
    );
    expect(slot()).toBeNull();
    expect(window.localStorage.getItem(SEEN)).toBe(T0);
  });

  it("keeps the mark in memory when the store gives up", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    const a = signal({ id: "sig1", createdAt: T0 });
    const b = signal({ id: "sig2", repo: "dev/scener", createdAt: T1 });
    const first = mount([a]);
    expect(slot()).toBeNull();
    first.again([a, b]);
    expect(slot()).toHaveTextContent(en.noticeOne);
    first.unmount();
    // A remount keeps what the page holds: the mark is never read again.
    mount([a, b]);
    expect(slot()).toHaveTextContent(en.noticeOne);
  });

  it("never lets a mark move backwards", () => {
    window.localStorage.setItem(SEEN, MARK);
    const a = signal({ id: "sig1", createdAt: T0 });
    mount([a]);
    expect(slot()).toHaveTextContent(en.noticeOne);
    act(() => {
      // Another tab dismissed further along than this one.
      window.localStorage.setItem(SEEN, T1);
      fireEvent.click(
        within(slot()!).getByRole("button", {
          name: resources.en.notify.dismiss,
        }),
      );
    });
    expect(slot()).toBeNull();
    expect(window.localStorage.getItem(SEEN)).toBe(T1);
  });

  it("takes the notice down when another tab's dismissal arrives", () => {
    window.localStorage.setItem(SEEN, MARK);
    mount([signal({ id: "sig1", createdAt: T0 })]);
    expect(slot()).toHaveTextContent(en.noticeOne);
    act(() => {
      window.dispatchEvent(
        new StorageEvent("storage", { key: SEEN, newValue: T1 }),
      );
    });
    expect(slot()).toBeNull();
  });
});
