import { act, fireEvent, render, screen } from "@testing-library/react";

import type { Profile } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { installPush, type FakePush } from "../test/fakePush";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import { NotificationsSection } from "./NotificationsSection";

const en = resources.en.notifications;
const errors = resources.en.errors;
const KEY = "AQID";

const profile = {
  notifyNeedsYou: true,
  notifyTurnDone: true,
  notifyTurnFailed: true,
  notifySystem: true,
} as Profile;

const on = { available: true, publicKey: KEY };

let push: FakePush | undefined;

afterEach(() => {
  push?.uninstall();
  push = undefined;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  act(() => resetNotices());
});

// view is the section with the notices an action puts up.
const view = (p: Profile) => (
  <>
    <NotificationsSection initial={p} />
    <Notifications />
  </>
);

async function renderSection(
  routes: Record<string, Answer | Answer[]>,
  p: Profile = profile,
) {
  const calls = routeFetch(routes);
  await act(async () => {
    render(view(p));
  });
  return calls;
}

// lastAlert is the newest error notice.
const lastAlert = () => {
  const all = screen.getAllByRole("alert");
  return all[all.length - 1];
};

const button = (name: string) => screen.getByRole("button", { name });
const noButton = (name: string) => screen.queryByRole("button", { name });
// kinds is the header of the row of what is sent.
const kinds = () =>
  screen.getByRole("button", { name: new RegExp(`^${en.kinds}`) });

describe("NotificationsSection", () => {
  it("turns push on for this device", async () => {
    push = installPush();
    const calls = await renderSection({
      "GET /api/push": json(200, on),
      "PUT /api/push/subscription": json(204),
    });
    expect(
      screen.getByRole("heading", { level: 2, name: en.title }),
    ).toBeInTheDocument();
    expect(screen.getByText(en.deviceOff)).toBeInTheDocument();
    // What is never sent shows with every row closed.
    expect(kinds()).toHaveAttribute("aria-expanded", "false");
    expect(screen.getByText(en.note)).toBeInTheDocument();
    expect(noButton(en.sendTest)).toBeNull();
    await act(async () => {
      fireEvent.click(button(en.turnOn));
    });
    expect(push.log[0]).toBe("requestPermission");
    expect(screen.getByText(en.deviceOn)).toBeInTheDocument();
    expect(noButton(en.turnOn)).toBeNull();
    expect(button(en.sendTest)).toBeEnabled();
    expect(button(en.turnOff)).toBeEnabled();
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "GET /api/push",
      "PUT /api/push/subscription",
    ]);
  });

  it("holds the buttons while a request runs", async () => {
    push = installPush({ subscribed: KEY });
    let release: (r: Response) => void = () => {};
    await renderSection({
      "GET /api/push": json(200, on),
      "POST /api/push/test": () =>
        new Promise<Response>((r) => {
          release = r;
        }) as unknown as Response,
    });
    fireEvent.click(button(en.sendTest));
    expect(button(en.sendTest)).toBeDisabled();
    expect(button(en.turnOff)).toBeDisabled();
    await act(async () => release(json(204)));
    expect(button(en.sendTest)).toBeEnabled();
    expect(screen.getByRole("status")).toHaveTextContent(en.testSent);
  });

  it("says what became of a test", async () => {
    push = installPush({ subscribed: KEY });
    const calls = await renderSection({
      "GET /api/push": json(200, on),
      "POST /api/push/test": [
        json(502, { code: "upstream" }),
        json(500, { code: "internal" }),
        json(404, { code: "not_found" }),
      ],
    });
    await act(async () => fireEvent.click(button(en.sendTest)));
    expect(lastAlert()).toHaveTextContent(en.testRefused);
    expect(calls[1].body).toEqual({ endpoint: "https://push.example/ep-1" });
    await act(async () => fireEvent.click(button(en.sendTest)));
    expect(lastAlert()).toHaveTextContent(errors.internal);
    await act(async () => fireEvent.click(button(en.sendTest)));
    expect(lastAlert()).toHaveTextContent(en.testGone);
    expect(screen.getByText(en.deviceOff)).toBeInTheDocument();
    expect(button(en.turnOn)).toBeInTheDocument();
  });

  it("turns push off for this device", async () => {
    push = installPush({ subscribed: KEY });
    const calls = await renderSection({
      "GET /api/push": json(200, on),
      "DELETE /api/push/subscription": json(204),
    });
    expect(screen.getByText(en.deviceOn)).toBeInTheDocument();
    await act(async () => fireEvent.click(button(en.turnOff)));
    expect(screen.getByText(en.deviceOff)).toBeInTheDocument();
    expect(push.subscription).toBeNull();
    expect(calls[1]).toMatchObject({
      method: "DELETE",
      body: { endpoint: "https://push.example/ep-1" },
    });
  });

  it("says when turning off failed", async () => {
    push = installPush({ subscribed: KEY });
    push.subscription!.unsubscribe = () => Promise.reject(new Error("no"));
    await renderSection({
      "GET /api/push": json(200, on),
      "DELETE /api/push/subscription": json(204),
    });
    await act(async () => fireEvent.click(button(en.turnOff)));
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
    expect(screen.getByText(en.deviceOn)).toBeInTheDocument();
  });

  it("offers only Turn off for a subscribed device when the server sends none", async () => {
    push = installPush({ subscribed: KEY });
    await renderSection({
      "GET /api/push": json(200, { available: false, publicKey: "" }),
    });
    expect(screen.getByText(en.deviceOn)).toBeInTheDocument();
    expect(noButton(en.sendTest)).toBeNull();
    expect(button(en.turnOff)).toBeInTheDocument();
  });

  it("says when push is off on the server", async () => {
    push = installPush();
    await renderSection({
      "GET /api/push": json(200, { available: false, publicKey: "" }),
    });
    expect(screen.getByText(en.serverOff)).toBeInTheDocument();
    expect(noButton(en.turnOn)).toBeNull();
  });

  it("sends an iPhone to the Home Screen", async () => {
    vi.spyOn(navigator, "userAgent", "get").mockReturnValue(
      "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)",
    );
    await renderSection({ "GET /api/push": json(200, on) });
    expect(screen.getByText(en.needsInstall)).toBeInTheDocument();
    expect(screen.getByText(en.deviceOff)).toBeInTheDocument();
    expect(noButton(en.turnOn)).toBeNull();
  });

  it("says when the browser can't do push", async () => {
    await renderSection({ "GET /api/push": json(200, on) });
    expect(screen.getByText(en.unsupported)).toBeInTheDocument();
    expect(noButton(en.turnOn)).toBeNull();
  });

  it("says where to allow notifications blocked before", async () => {
    push = installPush({ permission: "denied" });
    await renderSection({ "GET /api/push": json(200, on) });
    expect(screen.getByText(en.denied)).toBeInTheDocument();
    expect(noButton(en.turnOn)).toBeNull();
  });

  it("keeps the button after a dismissed prompt and hides it after a block", async () => {
    push = installPush({ answer: "default" });
    const calls = await renderSection({ "GET /api/push": json(200, on) });
    await act(async () => fireEvent.click(button(en.turnOn)));
    expect(screen.getByRole("status")).toHaveTextContent(en.dismissed);
    expect(button(en.turnOn)).toBeEnabled();
    push.uninstall();
    push = installPush({ answer: "denied" });
    await act(async () => fireEvent.click(button(en.turnOn)));
    expect(screen.getByText(en.denied)).toBeInTheDocument();
    expect(noButton(en.turnOn)).toBeNull();
    expect(screen.queryByText(en.dismissed)).toBeNull();
    expect(calls).toHaveLength(1);
  });

  it("says when the server refused the subscription", async () => {
    push = installPush();
    await renderSection({
      "GET /api/push": json(200, on),
      "PUT /api/push/subscription": json(400, {
        code: "invalid_request",
        field: "applicationServerKey",
      }),
    });
    await act(async () => fireEvent.click(button(en.turnOn)));
    expect(screen.getByRole("alert")).toHaveTextContent(errors.invalid_request);
    expect(screen.getByText(en.deviceOff)).toBeInTheDocument();
  });

  it("says when the push settings could not be read", async () => {
    push = installPush();
    await renderSection({ "GET /api/push": json(500, { code: "internal" }) });
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
    expect(noButton(en.turnOn)).toBeNull();
  });

  it("reads a browser whose worker can't be asked as off", async () => {
    push = installPush();
    navigator.serviceWorker.getRegistration = () =>
      Promise.reject(new Error("no"));
    await renderSection({ "GET /api/push": json(200, on) });
    expect(screen.getByText(en.deviceOff)).toBeInTheDocument();
  });

  it("shows nothing for the device until both answers are in", async () => {
    push = installPush();
    routeFetch({
      "GET /api/push": () => new Promise(() => {}) as unknown as Response,
    });
    render(view(profile));
    expect(screen.getByText(en.device)).toBeInTheDocument();
    expect(screen.queryByText(en.deviceOff)).toBeNull();
  });

  it("saves each switch at once, its own field only", async () => {
    const fields = [
      [en.needsYou, "notifyNeedsYou"],
      [en.turnDone, "notifyTurnDone"],
      [en.turnFailed, "notifyTurnFailed"],
      [en.system, "notifySystem"],
    ] as const;
    let held = { ...profile };
    const calls = await renderSection({
      "GET /api/push": json(200, on),
      "PATCH /api/profile": (c) => {
        held = { ...held, ...(c.body as object) };
        return json(200, held);
      },
    });
    // Closed, the row says how many are on.
    expect(kinds()).toHaveTextContent("All 4 events");
    expect(kinds()).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("checkbox")).toBeNull();
    fireEvent.click(kinds());
    expect(kinds()).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByText(en.needsYouHint)).toBeInTheDocument();
    expect(screen.getByText(en.systemHint)).toBeInTheDocument();
    expect(screen.getByText(en.kindsHint)).toBeInTheDocument();
    for (const [label, field] of fields) {
      const box = screen.getByRole("checkbox", { name: new RegExp(label) });
      expect(box).toBeChecked();
      await act(async () => fireEvent.click(box));
      expect(box).not.toBeChecked();
      expect(calls[calls.length - 1]).toEqual({
        method: "PATCH",
        url: "/api/profile",
        body: { [field]: false },
      });
    }
    expect(kinds()).toHaveTextContent("0 of 4 events");
    fireEvent.click(button(resources.en.settings.close));
    expect(kinds()).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("checkbox")).toBeNull();
  });

  it("puts a switch back when the save fails, and follows the answer", async () => {
    await renderSection(
      {
        "GET /api/push": json(200, on),
        "PATCH /api/profile": [
          json(500, { code: "internal" }),
          json(200, { ...profile, notifyTurnDone: false, notifySystem: false }),
        ],
      },
      { ...profile, notifyTurnDone: false },
    );
    expect(kinds()).toHaveTextContent("3 of 4 events");
    fireEvent.click(kinds());
    const done = screen.getByRole("checkbox", { name: en.turnDone });
    expect(done).not.toBeChecked();
    fireEvent.click(done);
    expect(done).toBeChecked();
    await act(async () => {});
    expect(done).not.toBeChecked();
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
    const system = screen.getByRole("checkbox", {
      name: new RegExp(en.system),
    });
    await act(async () => fireEvent.click(system));
    expect(system).not.toBeChecked();
    // The save went through: no second error beside the first.
    expect(screen.getAllByRole("alert")).toHaveLength(1);
  });
});
