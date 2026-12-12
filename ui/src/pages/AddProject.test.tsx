import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { GitHubRepo, Project } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { connections, json, routeFetch } from "../test/routeFetch";
import { AddProject } from "./AddProject";
import { forgetDeviceFlow } from "./useDeviceFlow";

const en = resources.en.projects;
const settings = resources.en.settings;

const repo = (fullName: string, locked = false): GitHubRepo => ({
  fullName,
  defaultBranch: "main",
  private: locked,
});

const created: Project = {
  id: "p9",
  name: "x",
  repos: [],
  setup: { state: "running", repos: [] },
  createdAt: "2026-11-28T10:00:00Z",
  defaultModel: "",
  mergeGuard: true,
};

const noGitHub = connections({ state: "disconnected", available: false });

const flush = () => act(async () => {});

async function renderForm() {
  const onCreated = vi.fn();
  render(
    <>
      <AddProject onClose={vi.fn()} onCreated={onCreated} />
      <Notifications />
    </>,
  );
  await flush();
  return { onCreated };
}

const nameField = () => screen.getByLabelText(en.name);
const byName = (label = en.byName) => screen.getByLabelText(label);
const submitBtn = () => screen.getByRole("button", { name: en.create });
const submit = () =>
  act(async () => {
    fireEvent.click(submitBtn());
  });
const openPicker = () =>
  act(async () => {
    fireEvent.click(
      screen.getByRole("button", { name: /Choose repositories/ }),
    );
  });

function addByName(text: string, label = en.byName) {
  fireEvent.change(byName(label), { target: { value: text } });
  fireEvent.keyDown(byName(label), { key: "Enter" });
}

const chips = () =>
  within(screen.getByRole("list", { name: en.repoChosen }))
    .getAllByRole("listitem")
    .map((li) => li.textContent);

afterEach(() => {
  act(() => resetNotices());
  vi.unstubAllGlobals();
  vi.useRealTimers();
  forgetDeviceFlow();
});

describe("AddProject without GitHub on the server", () => {
  it("says so and adds public repositories by name", async () => {
    const calls = routeFetch({
      "GET /api/connections": noGitHub,
      "POST /api/projects": json(201, created),
    });
    const { onCreated } = await renderForm();
    expect(screen.getByText(en.ghUnavailable)).toBeInTheDocument();
    expect(submitBtn()).toBeDisabled();

    addByName("cli");
    expect(screen.getByRole("alert")).toHaveTextContent(en.byNameInvalid);
    addByName("https://github.com/cli/cli.git");
    expect(chips()).toEqual(["cli/cli"]);
    expect(nameField()).toHaveValue("cli");
    addByName("cli/go-gh");
    expect(chips()).toEqual(["cli/cli", "cli/go-gh"]);

    await submit();
    expect(calls[calls.length - 1]).toEqual({
      method: "POST",
      url: "/api/projects",
      body: { name: "cli", repos: ["cli/cli", "cli/go-gh"] },
    });
    expect(onCreated).toHaveBeenCalledWith(created);
  });

  it("refuses while a typed repository is not added", async () => {
    const calls = routeFetch({
      "GET /api/connections": noGitHub,
      "POST /api/projects": json(201, created),
    });
    await renderForm();
    fireEvent.change(nameField(), { target: { value: "notes" } });
    fireEvent.change(byName(), { target: { value: "cli/cli" } });
    expect(submitBtn()).toBeDisabled();
    fireEvent.submit(screen.getByRole("form", { name: en.createTitle }));
    await flush();
    expect(calls.some((c) => c.method === "POST")).toBe(false);
  });

  it("names the project after the first repository until a name is typed", async () => {
    routeFetch({ "GET /api/connections": noGitHub });
    await renderForm();
    addByName("octo/web-app");
    expect(nameField()).toHaveValue("web-app");
    fireEvent.change(nameField(), { target: { value: "shop" } });
    addByName("octo/other");
    expect(nameField()).toHaveValue("shop");
  });
});

describe("AddProject with GitHub not connected", () => {
  it("connects right in the form and keeps what was chosen", async () => {
    routeFetch({
      "GET /api/connections": connections({
        state: "disconnected",
        available: true,
      }),
      "POST /api/connections/github/device": json(200, {
        userCode: "WDJB-MJHT",
        verificationUri: "https://github.com/login/device",
        expiresAt: "2026-11-28T10:15:00Z",
        expiresInSeconds: 900,
        intervalSeconds: 1,
      }),
      "POST /api/connections/github/device/poll": [
        json(200, { state: "connected", available: true, login: "octo" }),
      ],
      "GET /api/github/repos": json(200, { items: [repo("octo/app", true)] }),
    });
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await renderForm();
    addByName("cli/cli", en.byNameOr);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: en.ghConnect }));
    });
    expect(screen.getByText("WDJB-MJHT")).toBeInTheDocument();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1100);
    });
    expect(
      screen.getByText(settings.deviceConnectedAs.replace("{{login}}", "octo")),
    ).toBeInTheDocument();
    expect(chips()).toEqual(["cli/cli"]);
  });
});

describe("AddProject with GitHub connected", () => {
  it("picks from the list and sends owner/name only", async () => {
    const calls = routeFetch({
      "GET /api/connections": connections({
        state: "connected",
        available: true,
      }),
      "GET /api/github/repos": json(200, {
        items: [repo("octo/app", true), repo("octo/site")],
      }),
      "POST /api/projects": json(201, created),
    });
    await renderForm();
    await openPicker();
    fireEvent.click(screen.getByRole("option", { name: /octo\/site/ }));
    fireEvent.click(screen.getByRole("option", { name: /octo\/app/ }));
    expect(chips()).toEqual(["octo/site", "octo/app"]);
    await submit();
    expect(calls[calls.length - 1].body).toEqual({
      name: "site",
      repos: ["octo/site", "octo/app"],
    });
  });

  it("puts a refusal at the field it names", async () => {
    routeFetch({
      "GET /api/connections": connections({
        state: "connected",
        available: true,
      }),
      "GET /api/github/repos": json(200, { items: [repo("octo/app")] }),
      "POST /api/projects": [
        json(409, { code: "conflict", field: "name" }),
        json(400, { code: "invalid_request", field: "repos" }),
      ],
    });
    await renderForm();
    await openPicker();
    fireEvent.click(screen.getByRole("option", { name: /octo\/app/ }));
    await submit();
    expect(screen.getByRole("alert")).toHaveTextContent(en.nameTaken);
    expect(nameField()).toHaveAttribute("aria-invalid", "true");
    await submit();
    expect(
      screen.getByRole("group", { name: en.repos }),
    ).toHaveAccessibleDescription(en.invalidRepos);
  });
});
