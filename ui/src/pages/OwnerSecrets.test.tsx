import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { OwnerSecret } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { OwnerSecrets } from "./OwnerSecrets";

const en = resources.en.settings;

const token: OwnerSecret = {
  name: "flow-api-token",
  createdAt: "2026-12-01T09:00:00Z",
  updatedAt: "2026-12-10T14:05:00Z",
};

interface Call {
  method: string;
  url: string;
  body?: unknown;
}

const json = (status: number, body?: unknown) =>
  new Response(body === undefined ? null : JSON.stringify(body), { status });

// serve answers the list read with secrets, then each other call with the
// next queued response.
function serve(secrets: OwnerSecret[], answers: Response[] = []) {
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
      if (method === "GET" && url === "/api/secrets") return json(200, secrets);
      const next = answers.shift();
      if (!next) throw new Error("no answer queued for " + url);
      return next;
    }),
  );
  return calls;
}

const settle = () => act(async () => {});

async function renderSecrets() {
  render(
    <>
      <OwnerSecrets />
      <Notifications />
    </>,
  );
  await settle();
}

const newSecret = () =>
  screen.getByRole("button", { name: new RegExp(`^${en.secretNew}`) });

const fill = (name: string, value: string) => {
  fireEvent.change(screen.getByLabelText(en.secretName), {
    target: { value: name },
  });
  fireEvent.change(screen.getByLabelText(en.secretValueLabel), {
    target: { value },
  });
};

afterEach(() => {
  vi.unstubAllGlobals();
  resetNotices();
});

it("lists the secrets by name with their file, never a value", async () => {
  serve([token]);
  await renderSecrets();
  const row = screen.getByRole("group", { name: "flow-api-token" });
  expect(
    within(row).getByText("/run/flow/credentials/secrets/flow-api-token"),
  ).toBeInTheDocument();
});

it("says so when there is none", async () => {
  serve([]);
  await renderSecrets();
  expect(screen.getByText(en.secretsEmpty)).toBeInTheDocument();
});

it("stores a secret with PUT by name and lists it, the field masked", async () => {
  const calls = serve([], [json(200, { ...token, name: "deploy.key" })]);
  await renderSecrets();
  fireEvent.click(newSecret());
  fill("deploy.key", "fake-value");
  const field = screen.getByLabelText(en.secretValueLabel);
  expect(field).toHaveClass("masked");
  fireEvent.click(screen.getByRole("button", { name: en.secretShow }));
  expect(field).not.toHaveClass("masked");
  fireEvent.click(screen.getByRole("button", { name: en.secretStore }));
  await settle();
  expect(calls[1]).toEqual({
    method: "PUT",
    url: "/api/secrets/deploy.key",
    body: { value: "fake-value" },
  });
  expect(screen.getByRole("group", { name: "deploy.key" })).toBeInTheDocument();
  expect(screen.queryByLabelText(en.secretValueLabel)).toBeNull();
});

it("keeps Store disabled for a name the server would refuse or a blank value", async () => {
  serve([]);
  await renderSecrets();
  fireEvent.click(newSecret());
  const store = screen.getByRole("button", { name: en.secretStore });
  fill("Bad Name", "fake-value");
  expect(store).toBeDisabled();
  fill("good", " \n");
  expect(store).toBeDisabled();
  fill("good", "fake-value");
  expect(store).toBeEnabled();
});

it("shows a refused value below the form", async () => {
  serve(
    [],
    [json(400, { code: "invalid_request", field: "value", message: "" })],
  );
  await renderSecrets();
  fireEvent.click(newSecret());
  fill("big", "fake-value");
  fireEvent.click(screen.getByRole("button", { name: en.secretStore }));
  await settle();
  expect(screen.getByText(en.invalidSecretValue)).toBeInTheDocument();
});

it("masks the value again when the form is opened anew", async () => {
  serve([]);
  await renderSecrets();
  fireEvent.click(newSecret());
  fireEvent.click(screen.getByRole("button", { name: en.secretShow }));
  expect(screen.getByLabelText(en.secretValueLabel)).not.toHaveClass("masked");
  fireEvent.click(screen.getByRole("button", { name: en.cancel }));
  fireEvent.click(newSecret());
  expect(screen.getByLabelText(en.secretValueLabel)).toHaveClass("masked");
});

it("deletes a secret after asking", async () => {
  const calls = serve([token], [json(204)]);
  await renderSecrets();
  fireEvent.click(screen.getByRole("button", { name: en.secretDelete }));
  const confirm = screen.getByRole("alertdialog", { name: "flow-api-token" });
  fireEvent.click(
    within(confirm).getByRole("button", { name: en.secretDelete }),
  );
  await settle();
  expect(calls[1]).toEqual({
    method: "DELETE",
    url: "/api/secrets/flow-api-token",
    body: undefined,
  });
  expect(screen.getByText(en.secretsEmpty)).toBeInTheDocument();
});
