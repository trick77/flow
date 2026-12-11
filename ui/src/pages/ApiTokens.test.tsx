import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { ApiToken } from "../api/types.gen";
import { formatDate, formatDateTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { ApiTokens } from "./ApiTokens";

const en = resources.en.settings;
const errors = resources.en.errors;

const used: ApiToken = {
  id: "t1",
  name: "log-reader",
  prefix: "flow_abcd",
  createdAt: "2026-11-20T09:00:00Z",
  lastUsedAt: "2026-12-01T14:05:00Z",
  expiresAt: "2099-01-01T00:00:00Z",
};

const fresh: ApiToken = {
  id: "t2",
  name: "ci",
  prefix: "flow_wxyz",
  createdAt: "2026-11-21T09:00:00Z",
};

const old: ApiToken = {
  id: "t3",
  name: "old-script",
  prefix: "flow_qqqq",
  createdAt: "2026-01-01T09:00:00Z",
  expiresAt: "2026-02-01T09:00:00Z",
};

interface Call {
  method: string;
  url: string;
  body?: unknown;
}

const json = (status: number, body?: unknown) =>
  new Response(body === undefined ? null : JSON.stringify(body), { status });

// serve answers the list read with tokens, then each other call with the
// next queued response.
function serve(tokens: ApiToken[] | Response, answers: Response[] = []) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      calls.push({
        method,
        url,
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      });
      if (method === "GET" && url === "/api/tokens") {
        return tokens instanceof Response ? tokens : json(200, tokens);
      }
      const next = answers.shift();
      if (!next) throw new Error("no answer queued for " + url);
      return next;
    }),
  );
  return calls;
}

async function renderTokens() {
  render(
    <>
      <ApiTokens />
      <Notifications />
    </>,
  );
  await act(async () => {});
}

const settle = () => act(async () => {});

// newToken is the header of the row that opens the create form.
const newToken = () =>
  screen.getByRole("button", { name: new RegExp(`^${en.tokenNew}`) });

afterEach(() => {
  vi.unstubAllGlobals();
  act(() => resetNotices());
});

describe("ApiTokens", () => {
  it("lists each token with its prefix and meta line", async () => {
    serve([used, fresh]);
    await renderTokens();
    const row = screen.getByRole("group", { name: "log-reader" });
    expect(within(row).getByText("flow_abcd…")).toBeInTheDocument();
    expect(
      within(row).getByText(
        `Created ${formatDate(new Date(used.createdAt))} · Last used ${formatDateTime(new Date(used.lastUsedAt!))} · Expires ${formatDate(new Date(used.expiresAt!))}`,
      ),
    ).toBeInTheDocument();
    const ci = screen.getByRole("group", { name: "ci" });
    expect(
      within(ci).getByText(
        `Created ${formatDate(new Date(fresh.createdAt))} · Last used never · Expires never`,
      ),
    ).toBeInTheDocument();
    expect(within(ci).queryByText(en.tokenExpired)).not.toBeInTheDocument();
  });

  it("marks an expired token", async () => {
    serve([old]);
    await renderTokens();
    const row = screen.getByRole("group", { name: "old-script" });
    expect(within(row).getByText(en.tokenExpired)).toBeInTheDocument();
    expect(
      within(row).getByText(
        `Created ${formatDate(new Date(old.createdAt))} · Last used never · Expired ${formatDate(new Date(old.expiresAt!))}`,
      ),
    ).toBeInTheDocument();
  });

  it("says when there are no tokens", async () => {
    serve([]);
    await renderTokens();
    expect(screen.getByText(en.tokensEmpty)).toBeInTheDocument();
  });

  it("says when the list fails", async () => {
    serve(json(500, { code: "internal" }));
    await renderTokens();
    expect(screen.getByRole("alert")).toHaveTextContent(en.tokensLoadFailed);
  });

  it("creates a token and shows its secret once", async () => {
    const made: ApiToken = {
      id: "t9",
      name: "playwright",
      prefix: "flow_zzzz",
      createdAt: "2026-12-04T10:00:00Z",
      expiresAt: "2099-01-03T10:00:00Z",
    };
    const secret = "flow_zzzz" + "x".repeat(48);
    const calls = serve([], [json(201, { token: made, secret })]);
    await renderTokens();

    // The form waits behind its row.
    expect(screen.queryByLabelText(en.tokenName)).toBeNull();
    expect(newToken()).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(newToken());
    expect(screen.getByText(en.tokenNewHint)).toBeInTheDocument();
    const create = screen.getByRole("button", { name: en.tokenCreate });
    expect(create).toBeDisabled();
    const name = screen.getByLabelText(en.tokenName);
    expect(name).toBeRequired();
    expect(name).toHaveAttribute("maxLength", "64");
    expect(screen.getByLabelText(en.tokenExpires)).toHaveValue("90");

    fireEvent.change(name, { target: { value: "playwright" } });
    fireEvent.change(screen.getByLabelText(en.tokenExpires), {
      target: { value: "30" },
    });
    fireEvent.click(create);
    await settle();

    expect(calls[calls.length - 1]).toEqual({
      method: "POST",
      url: "/api/tokens",
      body: { name: "playwright", expiresInDays: 30 },
    });
    const panel = screen.getByRole("region", { name: en.tokenSecret });
    expect(panel).toHaveTextContent(
      'Token "playwright" created. Copy it now: Flow shows it only once.',
    );
    expect(within(panel).getByLabelText(en.tokenSecret)).toHaveTextContent(
      secret,
    );
    expect(panel).toHaveTextContent(
      `Send it as Authorization: Bearer <token> on GET requests to ${window.location.origin}/api.`,
    );
    expect(
      screen.getByRole("group", { name: "playwright" }),
    ).toBeInTheDocument();
    expect(screen.queryByText(en.tokensEmpty)).not.toBeInTheDocument();
    // The row closed; opened again, the form is blank.
    expect(newToken()).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(newToken());
    expect(screen.getByLabelText(en.tokenName)).toHaveValue("");
    expect(screen.getByLabelText(en.tokenExpires)).toHaveValue("90");

    fireEvent.click(within(panel).getByRole("button", { name: en.tokenDone }));
    expect(
      screen.queryByRole("region", { name: en.tokenSecret }),
    ).not.toBeInTheDocument();
    expect(screen.queryByText(secret)).not.toBeInTheDocument();
  });

  it("copies the secret", async () => {
    const writeText = vi.fn(async () => undefined);
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    serve([], [json(201, { token: fresh, secret: "flow_secret" })]);
    await renderTokens();
    fireEvent.click(newToken());
    fireEvent.change(screen.getByLabelText(en.tokenName), {
      target: { value: "ci" },
    });
    fireEvent.click(screen.getByRole("button", { name: en.tokenCreate }));
    await settle();
    fireEvent.click(screen.getByRole("button", { name: en.tokenCopy }));
    await settle();
    expect(writeText).toHaveBeenCalledWith("flow_secret");
    expect(
      screen.getByRole("button", { name: en.tokenCopied }),
    ).toBeInTheDocument();
  });

  it("marks a refused name and says why at the form, which stays open", async () => {
    serve([], [json(400, { code: "invalid_request", field: "name" })]);
    await renderTokens();
    fireEvent.click(newToken());
    const name = screen.getByLabelText(en.tokenName);
    fireEvent.change(name, { target: { value: "x" } });
    fireEvent.click(screen.getByRole("button", { name: en.tokenCreate }));
    await settle();
    expect(screen.getByRole("alert")).toHaveTextContent(en.invalidTokenName);
    expect(name).toHaveAttribute("aria-invalid", "true");
    expect(name).toHaveValue("x");
    expect(newToken()).toHaveAttribute("aria-expanded", "true");
    expect(
      screen.queryByRole("region", { name: en.tokenSecret }),
    ).not.toBeInTheDocument();
  });

  it("offers a new token while the list fails", async () => {
    serve(json(500, { code: "internal" }));
    await renderTokens();
    expect(newToken()).toBeInTheDocument();
  });

  it("revokes a token after confirming", async () => {
    const calls = serve([used, fresh], [json(204)]);
    await renderTokens();
    const row = screen.getByRole("group", { name: "log-reader" });
    fireEvent.click(within(row).getByRole("button", { name: en.tokenRevoke }));
    const confirm = within(row).getByRole("alertdialog");
    expect(confirm).toHaveTextContent(
      'Revoke "log-reader"? Anything using it gets 401 from now on.',
    );
    fireEvent.click(
      within(confirm).getByRole("button", { name: en.tokenRevoke }),
    );
    await settle();
    expect(calls[calls.length - 1]).toEqual({
      method: "DELETE",
      url: "/api/tokens/t1",
      body: undefined,
    });
    expect(
      screen.queryByRole("group", { name: "log-reader" }),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("group", { name: "ci" })).toBeInTheDocument();
  });

  it("keeps a token when the revoke is cancelled", async () => {
    const calls = serve([used]);
    await renderTokens();
    const row = screen.getByRole("group", { name: "log-reader" });
    fireEvent.click(within(row).getByRole("button", { name: en.tokenRevoke }));
    fireEvent.click(within(row).getByRole("button", { name: en.cancel }));
    expect(within(row).queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(calls).toHaveLength(1);
  });

  it("says in a notice why a revoke failed", async () => {
    serve([used], [json(500, { code: "internal" })]);
    await renderTokens();
    const row = screen.getByRole("group", { name: "log-reader" });
    fireEvent.click(within(row).getByRole("button", { name: en.tokenRevoke }));
    fireEvent.click(
      within(within(row).getByRole("alertdialog")).getByRole("button", {
        name: en.tokenRevoke,
      }),
    );
    await settle();
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
    expect(
      screen.getByRole("group", { name: "log-reader" }),
    ).toBeInTheDocument();
  });
});
