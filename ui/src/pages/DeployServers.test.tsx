import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { DeployServerView } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { DeployServers } from "./DeployServers";

const en = resources.en.settings;
const errors = resources.en.errors;

const prod: DeployServerView = {
  server: {
    id: "d1",
    name: "prod",
    url: "https://deploy.example.org",
    createdAt: "2026-12-01T09:00:00Z",
  },
  agentVersion: "0.3.1",
  host: "docker-1",
  targets: [
    {
      project: "shop",
      service: "web",
      container: "shop-web-1",
      replicas: 1,
      image: "ghcr.io/acme/shop:1.4.2",
      version: "1.4.2",
      state: "running",
      health: "healthy",
      startedAt: "2026-12-10T08:00:00Z",
      deployable: true,
      lastDeploy: {
        id: "r1",
        state: "done",
        endedAt: "2026-12-10T08:01:00Z",
      },
    },
    {
      project: "shop",
      service: "stage",
      container: "shop-stage-1",
      replicas: 1,
      image: "ghcr.io/acme/shop:latest",
      state: "running",
      startedAt: "2026-12-09T08:00:00Z",
      deployable: false,
      reason: "outside_stacks",
    },
    {
      project: "tools",
      service: "backup",
      container: "tools-backup-1",
      replicas: 1,
      image: "alpine:3",
      state: "exited",
      startedAt: "2026-12-09T08:00:00Z",
      deployable: false,
      reason: "not_running",
    },
    {
      project: "shop",
      service: "worker",
      container: "shop-worker-1",
      replicas: 1,
      image: "ghcr.io/acme/shop-worker:1.4.2",
      version: "1.4.2",
      state: "exited",
      startedAt: "2026-12-10T08:00:00Z",
      deployable: false,
      reason: "not_running",
      lastDeploy: { id: "r2", state: "failed" },
    },
    {
      project: "ship",
      service: "agent",
      container: "ship-agent-1",
      replicas: 1,
      image: "ghcr.io/trick77/ship-agent:latest",
      state: "running",
      startedAt: "2026-12-09T08:00:00Z",
      deployable: false,
      reason: "self",
    },
    {
      project: "tools",
      service: "cron",
      container: "tools-cron-1",
      replicas: 1,
      image: "alpine:3",
      state: "running",
      startedAt: "2026-12-09T08:00:00Z",
      deployable: false,
      reason: "no_label",
    },
  ],
};

const broken: DeployServerView = {
  server: {
    id: "d2",
    name: "lab",
    url: "https://lab.example.org",
    createdAt: "2026-12-02T09:00:00Z",
  },
  targets: [],
  error: "unreachable",
};

interface Call {
  method: string;
  url: string;
  body?: unknown;
}

const json = (status: number, body?: unknown) =>
  new Response(body === undefined ? null : JSON.stringify(body), { status });

// serve answers each list read with the next of lists (the last one again
// once they run out), each other call with the next queued response.
function serve(lists: DeployServerView[][], answers: Response[] = []) {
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
      if (method === "GET" && url === "/api/deploy/servers") {
        const servers = lists.length > 1 ? lists.shift()! : lists[0];
        return json(200, { servers });
      }
      const next = answers.shift();
      if (!next) throw new Error("no answer queued for " + url);
      return next;
    }),
  );
  return calls;
}

function renderServers() {
  render(
    <>
      <DeployServers />
      <Notifications />
    </>,
  );
}

const fill = (name: string, url: string, token: string) => {
  fireEvent.change(screen.getByLabelText(en.deployName), {
    target: { value: name },
  });
  fireEvent.change(screen.getByLabelText(en.deployUrl), {
    target: { value: url },
  });
  fireEvent.change(screen.getByLabelText(en.deployToken), {
    target: { value: token },
  });
};

const addButton = () => screen.getByRole("button", { name: en.deployAdd });

const token = "t".repeat(40);

afterEach(() => {
  vi.unstubAllGlobals();
  act(() => resetNotices());
});

describe("DeployServers", () => {
  it("lists each server with its targets, or its error", async () => {
    serve([[prod, broken]]);
    renderServers();
    const row = await screen.findByRole("group", { name: "prod" });
    expect(within(row).getByText("docker-1 · agent 0.3.1")).toBeInTheDocument();
    expect(within(row).getByText("shop/web")).toBeInTheDocument();
    expect(within(row).getByText("ghcr.io/acme/shop:1.4.2")).toHaveAttribute(
      "title",
      "ghcr.io/acme/shop:1.4.2",
    );
    expect(within(row).getByText("running · healthy")).toBeInTheDocument();
    expect(
      within(row).getByText(
        `Last deploy done, ${formatDateTime(new Date("2026-12-10T08:01:00Z"))}`,
      ),
    ).toBeInTheDocument();
    expect(within(row).getByText("shop/stage")).toBeInTheDocument();
    expect(within(row).getByText("–")).toBeInTheDocument();
    expect(
      within(row).getByText("Not deployable: outside the stacks directory"),
    ).toBeInTheDocument();
    // A stopped service that was deployed stays: its failed deploy in sight.
    expect(within(row).getByText("shop/worker")).toBeInTheDocument();
    expect(
      within(row).getByText("Not deployable: not running · last deploy failed"),
    ).toBeInTheDocument();
    for (const hidden of ["tools/cron", "tools/backup", "ship/agent"]) {
      expect(within(row).queryByText(hidden)).not.toBeInTheDocument();
    }
    expect(
      within(row).getByText("3 services without a ship.deploy label"),
    ).toBeInTheDocument();

    const lab = screen.getByRole("group", { name: "lab" });
    expect(within(lab).getByRole("alert")).toHaveTextContent(
      en.deployErrorUnreachable,
    );
    expect(within(lab).queryByRole("list")).not.toBeInTheDocument();
  });

  it("says nothing labelled runs on a server with only unlabelled services", async () => {
    const unlabeled = prod.targets.filter((t) => t.reason === "no_label")[0];
    serve([
      [
        {
          ...prod,
          targets: [
            unlabeled,
            { ...unlabeled, service: "mail", container: "tools-mail-1" },
          ],
        },
      ],
    ]);
    renderServers();
    const row = await screen.findByRole("group", { name: "prod" });
    expect(within(row).getByText(en.deployNoTargets)).toBeInTheDocument();
    expect(
      within(row).getByText("2 services without a ship.deploy label"),
    ).toBeInTheDocument();
    expect(within(row).queryByRole("list")).not.toBeInTheDocument();
  });

  it("words each error code, and an unknown one as could not be asked", async () => {
    const as = (id: string, error: string): DeployServerView => ({
      ...broken,
      server: { ...broken.server, id, name: id },
      error,
    });
    serve([
      [
        as("a", "token_unreadable"),
        as("b", "token_refused"),
        as("c", "timeout"),
        as("d", "bad_status"),
        as("e", "not_agent"),
        as("f", "bad_answer"),
        as("g", "tls_mismatch"),
      ],
    ]);
    renderServers();
    const alert = async (name: string) =>
      within(await screen.findByRole("group", { name })).getByRole("alert");
    expect(await alert("a")).toHaveTextContent(en.deployErrorTokenUnreadable);
    expect(await alert("b")).toHaveTextContent(en.deployErrorTokenRefused);
    expect(await alert("c")).toHaveTextContent(en.deployErrorTimeout);
    expect(await alert("d")).toHaveTextContent(en.deployErrorBadStatus);
    expect(await alert("e")).toHaveTextContent(en.deployErrorNotAgent);
    expect(await alert("f")).toHaveTextContent(en.deployErrorBadAnswer);
    expect(await alert("g")).toHaveTextContent(
      "The server could not be asked (tls_mismatch).",
    );
  });

  it("says when no server is registered", async () => {
    serve([[]]);
    renderServers();
    expect(await screen.findByText(en.deployEmpty)).toBeInTheDocument();
    expect(addButton()).toBeDisabled();
  });

  it("keeps the form usable when the list fails", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => json(500, { code: "internal" })),
    );
    renderServers();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.deployLoadFailed,
    );
    fill("prod", "https://deploy.example.org", token);
    expect(addButton()).toBeEnabled();
  });

  it("adds a server, clears the form and reads the list again", async () => {
    const calls = serve([[], [prod]], [json(201, prod.server)]);
    renderServers();
    await screen.findByText(en.deployEmpty);
    fill(" prod ", "https://deploy.example.org", token);
    fireEvent.click(addButton());
    expect(await screen.findByRole("group", { name: "prod" })).toBeVisible();
    expect(calls.filter((c) => c.method === "POST")).toEqual([
      {
        method: "POST",
        url: "/api/deploy/servers",
        body: { name: "prod", url: "https://deploy.example.org", token },
      },
    ]);
    expect(
      calls.filter(
        (c) => c.method === "GET" && c.url === "/api/deploy/servers",
      ),
    ).toHaveLength(2);
    expect(screen.getByLabelText(en.deployName)).toHaveValue("");
    expect(screen.getByLabelText(en.deployToken)).toHaveValue("");
  });

  it("words a refused field's rule at that field, from its code", async () => {
    serve(
      [[]],
      [
        json(400, {
          code: "invalid_request",
          field: "url",
          detail: "url_https",
        }),
      ],
    );
    renderServers();
    await screen.findByText(en.deployEmpty);
    fill("prod", "http://deploy.example.org", token);
    fireEvent.click(addButton());
    const url = screen.getByLabelText(en.deployUrl);
    await screen.findByText(en.deployInvalidUrlHttps);
    expect(url).toHaveAttribute("aria-invalid", "true");
    expect(url).toHaveAccessibleDescription(en.deployInvalidUrlHttps);
    expect(url).toHaveValue("http://deploy.example.org");
    expect(screen.getByLabelText(en.deployName)).not.toHaveAttribute(
      "aria-invalid",
    );
  });

  it("never shows the server's detail: an unknown code is the generic text", async () => {
    serve(
      [[]],
      [
        json(400, {
          code: "invalid_request",
          field: "token",
          detail: "the server's own English",
        }),
      ],
    );
    renderServers();
    await screen.findByText(en.deployEmpty);
    fill("prod", "https://deploy.example.org", token);
    fireEvent.click(addButton());
    expect(await screen.findByText(errors.invalid_request)).toBeInTheDocument();
    expect(screen.getByLabelText(en.deployToken)).toHaveAccessibleDescription(
      errors.invalid_request,
    );
    expect(
      screen.queryByText("the server's own English"),
    ).not.toBeInTheDocument();
  });

  it("says a taken name at the name", async () => {
    serve([[prod]], [json(409, { code: "conflict" })]);
    renderServers();
    await screen.findByRole("group", { name: "prod" });
    fill("prod", "https://other.example.org", token);
    fireEvent.click(addButton());
    await screen.findByText(en.deployNameTaken);
    expect(screen.getByLabelText(en.deployName)).toHaveAccessibleDescription(
      en.deployNameTaken,
    );
  });

  it("sends any other failure to the notices", async () => {
    serve([[]], [json(502, { code: "upstream" })]);
    renderServers();
    await screen.findByText(en.deployEmpty);
    fill("prod", "https://deploy.example.org", token);
    fireEvent.click(addButton());
    expect(await screen.findByText(errors.upstream)).toBeInTheDocument();
    expect(screen.getByLabelText(en.deployName)).toHaveValue("prod");
  });

  it("removes the confirmed server, and only that one", async () => {
    const calls = serve([[prod, broken]], [json(204)]);
    renderServers();
    const row = await screen.findByRole("group", { name: "prod" });
    fireEvent.click(within(row).getByRole("button", { name: en.deployRemove }));
    expect(within(row).getByRole("alertdialog")).toHaveTextContent(
      'Remove "prod"?',
    );
    fireEvent.click(
      within(within(row).getByRole("alertdialog")).getByRole("button", {
        name: en.deployRemove,
      }),
    );
    await waitFor(() =>
      expect(
        screen.queryByRole("group", { name: "prod" }),
      ).not.toBeInTheDocument(),
    );
    expect(calls.filter((c) => c.method === "DELETE")).toEqual([
      { method: "DELETE", url: "/api/deploy/servers/d1", body: undefined },
    ]);
    // The list is read again after the removal.
    await waitFor(() =>
      expect(calls[calls.length - 1]).toMatchObject({
        method: "GET",
        url: "/api/deploy/servers",
      }),
    );
    expect(screen.getByRole("group", { name: "lab" })).toBeInTheDocument();
  });

  it("keeps a removed server gone when a read from before answers late", async () => {
    const added: DeployServerView = {
      ...broken,
      server: { ...broken.server, id: "d3", name: "edge" },
      error: undefined,
    };
    // Each list read waits for the test to answer it.
    const reads: ((servers: DeployServerView[]) => void)[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? "GET";
        if (method === "GET")
          return new Promise<Response>((resolve) =>
            reads.push((servers) => resolve(json(200, { servers }))),
          );
        if (method === "POST") return json(201, added.server);
        return json(204);
      }),
    );
    renderServers();
    await waitFor(() => expect(reads).toHaveLength(1));
    act(() => reads[0]([prod, broken]));
    const row = await screen.findByRole("group", { name: "prod" });

    // An add reads the list again; that read is still out when prod goes.
    fill("edge", "https://edge.example.org", token);
    fireEvent.click(addButton());
    await waitFor(() => expect(reads).toHaveLength(2));
    fireEvent.click(within(row).getByRole("button", { name: en.deployRemove }));
    fireEvent.click(
      within(within(row).getByRole("alertdialog")).getByRole("button", {
        name: en.deployRemove,
      }),
    );
    await waitFor(() =>
      expect(
        screen.queryByRole("group", { name: "prod" }),
      ).not.toBeInTheDocument(),
    );
    // The removal reads the list again too.
    await waitFor(() => expect(reads).toHaveLength(3));

    // The read from before the removal answers late, with prod in it: dropped.
    await act(async () => reads[1]([prod, broken, added]));
    expect(
      screen.queryByRole("group", { name: "prod" }),
    ).not.toBeInTheDocument();
    // The read after it, from an agent list still holding prod, leaves it out.
    await act(async () => reads[2]([prod, broken, added]));
    expect(await screen.findByRole("group", { name: "edge" })).toBeVisible();
    expect(
      screen.queryByRole("group", { name: "prod" }),
    ).not.toBeInTheDocument();
  });
});
