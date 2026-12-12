import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { ApiToken } from "../api/types.gen";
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
};

const fresh: ApiToken = {
  id: "t2",
  name: "ci",
  prefix: "flow_wxyz",
  createdAt: "2026-11-21T09:00:00Z",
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
function serve(tokens: ApiToken[], answers: Response[] = []) {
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
      if (method === "GET" && url === "/api/tokens") return json(200, tokens);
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

const create = async (name: string) => {
  fireEvent.click(newToken());
  fireEvent.change(screen.getByLabelText(en.tokenName), {
    target: { value: name },
  });
  fireEvent.click(screen.getByRole("button", { name: en.tokenCreate }));
  await settle();
};

const revoke = async (name: string) => {
  const row = screen.getByRole("group", { name });
  fireEvent.click(within(row).getByRole("button", { name: en.tokenRevoke }));
  fireEvent.click(
    within(within(row).getByRole("alertdialog")).getByRole("button", {
      name: en.tokenRevoke,
    }),
  );
  await settle();
};

afterEach(() => {
  vi.unstubAllGlobals();
  act(() => resetNotices());
});

describe("ApiTokens", () => {
  it("lists each token with its prefix", async () => {
    serve([used]);
    await renderTokens();
    const row = screen.getByRole("group", { name: "log-reader" });
    expect(within(row).getByText("flow_abcd…")).toBeInTheDocument();
  });

  it("creates a token and shows its secret once", async () => {
    const secret = "flow_wxyz" + "x".repeat(48);
    const calls = serve([], [json(201, { token: fresh, secret })]);
    await renderTokens();
    await create("ci");
    expect(calls[calls.length - 1]).toEqual({
      method: "POST",
      url: "/api/tokens",
      body: { name: "ci", expiresInDays: 90 },
    });
    const panel = screen.getByRole("region", { name: en.tokenSecret });
    expect(within(panel).getByLabelText(en.tokenSecret)).toHaveTextContent(
      secret,
    );
    expect(screen.getByRole("group", { name: "ci" })).toBeInTheDocument();
    fireEvent.click(within(panel).getByRole("button", { name: en.tokenDone }));
    expect(screen.queryByText(secret)).not.toBeInTheDocument();
  });

  it("keeps the form and its input when the name is refused", async () => {
    serve([], [json(400, { code: "invalid_request", field: "name" })]);
    await renderTokens();
    await create("x");
    expect(screen.getByRole("alert")).toHaveTextContent(en.invalidTokenName);
    expect(screen.getByLabelText(en.tokenName)).toHaveValue("x");
    expect(
      screen.queryByRole("region", { name: en.tokenSecret }),
    ).not.toBeInTheDocument();
  });

  it("revokes the confirmed token, and only that one", async () => {
    const calls = serve([used, fresh], [json(204)]);
    await renderTokens();
    await revoke("log-reader");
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

  it("keeps the token when a revoke fails", async () => {
    serve([used], [json(500, { code: "internal" })]);
    await renderTokens();
    await revoke("log-reader");
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
    expect(
      screen.getByRole("group", { name: "log-reader" }),
    ).toBeInTheDocument();
  });
});
