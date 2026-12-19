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

async function renderSection(
  routes: Record<string, Answer | Answer[]>,
  p: Profile = profile,
) {
  const calls = routeFetch(routes);
  await act(async () => {
    render(
      <>
        <NotificationsSection initial={p} />
        <Notifications />
      </>,
    );
  });
  return calls;
}

const button = (name: string) => screen.getByRole("button", { name });
const kinds = () =>
  screen.getByRole("button", { name: new RegExp(`^${en.kinds}`) });

describe("NotificationsSection", () => {
  it("turns push on for this device", async () => {
    push = installPush();
    const calls = await renderSection({
      "GET /api/push": json(200, on),
      "PUT /api/push/subscription": json(204),
    });
    expect(screen.getByText(en.deviceOff)).toBeInTheDocument();
    await act(async () => {
      fireEvent.click(button(en.turnOn));
    });
    expect(push.log[0]).toBe("requestPermission");
    expect(screen.getByText(en.deviceOn)).toBeInTheDocument();
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "GET /api/push",
      "PUT /api/push/subscription",
    ]);
  });

  it("sends a test and turns push off for this device", async () => {
    push = installPush({ subscribed: KEY });
    const calls = await renderSection({
      "GET /api/push": json(200, on),
      "POST /api/push/test": json(204),
      "DELETE /api/push/subscription": json(204),
    });
    await act(async () => fireEvent.click(button(en.sendTest)));
    expect(screen.getByRole("status")).toHaveTextContent(en.testSent);
    await act(async () => fireEvent.click(button(en.turnOff)));
    expect(screen.getByText(en.deviceOff)).toBeInTheDocument();
    expect(push.subscription).toBeNull();
    expect(calls[2]).toMatchObject({
      method: "DELETE",
      body: { endpoint: "https://push.example/ep-1" },
    });
  });

  it("says when the browser can't do push", async () => {
    await renderSection({ "GET /api/push": json(200, on) });
    expect(screen.getByText(en.unsupported)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: en.turnOn })).toBeNull();
  });

  it("holds a switch while it saves, and an answer sets no other switch", async () => {
    const held: ((r: Response) => void)[] = [];
    const hold = () =>
      new Promise<Response>((r) => {
        held.push(r);
      }) as unknown as Response;
    const calls = await renderSection({
      "GET /api/push": json(200, on),
      "PATCH /api/profile": hold,
    });
    fireEvent.click(kinds());
    const done = screen.getByRole("checkbox", { name: en.turnDone });
    const failed = screen.getByRole("checkbox", { name: en.turnFailed });
    await act(async () => fireEvent.click(done));
    await act(async () => fireEvent.click(failed));
    expect(done).toBeDisabled();
    expect(calls.filter((c) => c.method === "PATCH")).toHaveLength(2);
    // The second save answers first; the first one's answer was read before it.
    await act(async () =>
      held[1](
        json(200, {
          ...profile,
          notifyTurnDone: false,
          notifyTurnFailed: false,
        }),
      ),
    );
    await act(async () =>
      held[0](json(200, { ...profile, notifyTurnDone: false })),
    );
    expect(done).not.toBeChecked();
    expect(failed).not.toBeChecked();
    expect(done).toBeEnabled();
  });

  it("saves a switch at once and puts it back when the save fails", async () => {
    const calls = await renderSection({
      "GET /api/push": json(200, on),
      "PATCH /api/profile": [
        json(200, { ...profile, notifyTurnDone: false }),
        json(500, { code: "internal" }),
      ],
    });
    fireEvent.click(kinds());
    const done = screen.getByRole("checkbox", { name: en.turnDone });
    await act(async () => fireEvent.click(done));
    expect(done).not.toBeChecked();
    expect(calls[calls.length - 1]).toEqual({
      method: "PATCH",
      url: "/api/profile",
      body: { notifyTurnDone: false },
    });
    await act(async () => fireEvent.click(done));
    expect(done).not.toBeChecked();
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
  });
});
