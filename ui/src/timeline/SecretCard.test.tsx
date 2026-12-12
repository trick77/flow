import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { PermissionRequested } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import type { PermissionItem } from "./fold";
import { SecretCard } from "./SecretCard";

const en = resources.en.timeline;
const VALUE = "not-a-real-secret";

const request: PermissionRequested = {
  requestId: "sec-1",
  tool: "mcp__flow__request_secret",
  kind: "secret",
  input: { name: "STRIPE_KEY", purpose: "Run the payment tests" },
  mode: "auto",
  canAlwaysAllow: false,
};

function item(over: Partial<PermissionItem> = {}): PermissionItem {
  return { type: "permission", key: "perm:sec-1", request, ...over };
}

const field = () =>
  screen.getByLabelText("Value for STRIPE_KEY") as HTMLTextAreaElement;
const handOver = () => screen.getByRole("button", { name: en.secretHandOver });

describe("SecretCard", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("shows what the agent wants and why, with no allow button", () => {
    render(<SecretCard item={item()} sessionId="s1" provider="claude" />);
    expect(
      screen.getByText("Claude Code asks for a secret"),
    ).toBeInTheDocument();
    expect(screen.getByText("Run the payment tests")).toBeInTheDocument();
    expect(screen.getByText("STRIPE_KEY")).toHaveClass("mono");
    expect(screen.getByText(en.secretNote)).toBeInTheDocument();
    expect(screen.getAllByRole("button").map((b) => b.textContent)).toEqual([
      en.secretShow,
      en.secretHandOver,
      en.secretDecline,
    ]);
    expect(screen.queryByText(en.allowOnce)).toBeNull();
    expect(screen.queryByText(en.allowAlways)).toBeNull();
    expect(handOver()).toBeDisabled();
  });

  it("masks the value until shown and keeps it out of autofill", () => {
    render(<SecretCard item={item()} sessionId="s1" />);
    const f = field();
    expect(f.tagName).toBe("TEXTAREA");
    expect(f).toHaveClass("masked");
    expect(f).toHaveAttribute("autocomplete", "off");
    expect(f).toHaveAttribute("autocapitalize", "off");
    expect(f).toHaveAttribute("autocorrect", "off");
    expect(f).toHaveAttribute("spellcheck", "false");
    expect(f).toHaveAttribute("name", "flow-handover");
    const toggle = screen.getByRole("button", { name: en.secretShow });
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    fireEvent.click(toggle);
    expect(f).not.toHaveClass("masked");
    expect(screen.getByRole("button", { name: en.secretHide })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
  });

  it("posts the value to the secrets route and clears the field", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s%201/secrets/sec-1": json(204),
    });
    render(<SecretCard item={item()} sessionId="s 1" />);
    fireEvent.change(field(), { target: { value: `${VALUE}\nline 2` } });
    expect(handOver()).toBeEnabled();
    fireEvent.click(handOver());
    expect(calls).toEqual([
      {
        method: "POST",
        url: "/api/sessions/s%201/secrets/sec-1",
        body: { value: `${VALUE}\nline 2` },
      },
    ]);
    await waitFor(() => expect(field().value).toBe(""));
    // Waits for permission.resolved.
    expect(handOver()).toBeDisabled();
    expect(
      screen.getByRole("button", { name: en.secretDecline }),
    ).toBeDisabled();
  });

  it.each([
    ["spaces", "   "],
    ["a byte order mark", "﻿"],
  ])("keeps Hand over disabled for %s only", (_, value) => {
    const calls = routeFetch({
      "POST /api/sessions/s1/secrets/sec-1": json(204),
    });
    render(<SecretCard item={item()} sessionId="s1" />);
    fireEvent.change(field(), { target: { value } });
    expect(handOver()).toBeDisabled();
    fireEvent.keyDown(field(), { key: "Enter", ctrlKey: true });
    expect(calls).toHaveLength(0);
  });

  it("says a request that is no longer open, keeping the value", async () => {
    routeFetch({
      "POST /api/sessions/s1/secrets/sec-1": json(409, {
        code: "request_not_pending",
      }),
    });
    render(<SecretCard item={item()} sessionId="s1" />);
    fireEvent.change(field(), { target: { value: VALUE } });
    fireEvent.click(handOver());
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.secretNotOpen,
    );
    expect(field().value).toBe(VALUE);
    expect(handOver()).toBeEnabled();
  });

  it("shows any other failure as the neighbours do, never the value", async () => {
    routeFetch({
      "POST /api/sessions/s1/secrets/sec-1": json(400, {
        code: "invalid_request",
      }),
    });
    render(<SecretCard item={item()} sessionId="s1" />);
    fireEvent.change(field(), { target: { value: VALUE } });
    fireEvent.click(handOver());
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(resources.en.errors.invalid_request);
    expect(alert).not.toHaveTextContent(VALUE);
    expect(field().value).toBe(VALUE);
  });

  it("keeps the value out of storage, the URL and the log", async () => {
    routeFetch({ "POST /api/sessions/s1/secrets/sec-1": json(204) });
    const set = vi.spyOn(Storage.prototype, "setItem");
    const log = vi.spyOn(console, "log");
    const warn = vi.spyOn(console, "warn");
    const error = vi.spyOn(console, "error");
    const url = window.location.href;
    render(<SecretCard item={item()} sessionId="s1" />);
    fireEvent.change(field(), { target: { value: VALUE } });
    fireEvent.click(screen.getByRole("button", { name: en.secretShow }));
    fireEvent.click(handOver());
    await waitFor(() => expect(field().value).toBe(""));
    expect(set).not.toHaveBeenCalled();
    for (const s of [localStorage, sessionStorage]) {
      for (let i = 0; i < s.length; i++) {
        expect(s.getItem(s.key(i)!)).not.toContain(VALUE);
      }
    }
    expect(window.location.href).toBe(url);
    for (const spy of [log, warn, error]) {
      expect(JSON.stringify(spy.mock.calls)).not.toContain(VALUE);
    }
  });

  it.each([
    ["allow_once", "Secret STRIPE_KEY provided", false],
    ["deny", "Secret STRIPE_KEY declined", true],
    ["future", `${en.resolved.expired} STRIPE_KEY`, true],
  ] as const)("resolves %s to a compact row", (decision, text, denied) => {
    const { container } = render(
      <SecretCard
        item={item({ decision: decision as PermissionItem["decision"] })}
        sessionId="s1"
      />,
    );
    const row = container.querySelector(".resolved") as HTMLElement;
    expect(row).toHaveTextContent(text);
    expect(row.querySelector(".mono")).toHaveTextContent("STRIPE_KEY");
    expect(row.classList.contains("denied")).toBe(denied);
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("drops the typed value once the request resolves", () => {
    const { rerender } = render(<SecretCard item={item()} sessionId="s1" />);
    fireEvent.change(field(), { target: { value: VALUE } });
    rerender(
      <SecretCard item={item({ decision: "expired" })} sessionId="s1" />,
    );
    rerender(<SecretCard item={item()} sessionId="s1" />);
    expect(field().value).toBe("");
  });
});
