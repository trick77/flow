import {
  addProjectRepo,
  answerLost,
  ApiError,
  removeProjectRepo,
  markSessionSeen,
  removeQueued,
  replyPlan,
  replyQuestion,
  sendQueuedNow,
  updateSession,
  createApiKey,
  createPreviewTicket,
  createProject,
  createSession,
  deleteApiKey,
  deleteProject,
  disconnectGitHub,
  errorCode,
  getAuthSession,
  listGitHubRepos,
  pollGitHubDeviceFlow,
  startGitHubDeviceFlow,
  syncConfigRepo,
  getConnections,
  getProfile,
  getSession,
  getSessionDiff,
  getSessionRecap,
  getSandbox,
  getSetupLog,
  retrySetup,
  sandboxAction,
  updateProfile,
  interruptTurn,
  listAgents,
  listProjects,
  listSessions,
  logout,
  onUnauthenticated,
  replyPermission,
  sendMessage,
  fetchAttachment,
  uploadAttachment,
} from ".";

function respond(status: number, body?: unknown, raw?: string): Response {
  const text = raw ?? (body === undefined ? "" : JSON.stringify(body));
  return new Response(status === 204 ? null : text, { status });
}

describe("API client", () => {
  const fetchMock = vi.fn<typeof fetch>();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("reads JSON lists", async () => {
    fetchMock.mockResolvedValueOnce(respond(200, { items: [] }));
    fetchMock.mockResolvedValueOnce(respond(200, { items: [{ id: "p" }] }));
    await expect(listSessions()).resolves.toEqual({ items: [] });
    await expect(listProjects()).resolves.toEqual({ items: [{ id: "p" }] });
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions");
    expect(fetchMock.mock.calls[0][1]?.method).toBe("GET");
    expect(fetchMock.mock.calls[0][1]?.body).toBeUndefined();
    expect(fetchMock.mock.calls[1][0]).toBe("/api/projects");
  });

  it("reads the agent catalog and creates a session", async () => {
    const catalog = { providers: [], modes: ["plan", "ask"] };
    fetchMock.mockResolvedValueOnce(respond(200, catalog));
    fetchMock.mockResolvedValueOnce(
      respond(201, { summary: { id: "s1" }, worktrees: [] }),
    );
    await expect(listAgents()).resolves.toEqual(catalog);
    const body = {
      projectId: "p1",
      repoIds: ["r1"],
      provider: "claude" as const,
      model: "m",
      mode: "ask" as const,
    };
    await expect(createSession(body)).resolves.toMatchObject({
      summary: { id: "s1" },
    });
    expect(fetchMock.mock.calls[0][0]).toBe("/api/agents");
    expect(fetchMock.mock.calls[1][0]).toBe("/api/sessions");
    expect(fetchMock.mock.calls[1][1]?.method).toBe("POST");
    expect(JSON.parse(String(fetchMock.mock.calls[1][1]?.body))).toEqual(body);
  });

  it("escapes ids in paths", async () => {
    fetchMock.mockResolvedValueOnce(respond(200, { lastSeq: 3 }));
    await getSession("a/b");
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/a%2Fb");
  });

  it("asks a preview ticket, with the path it lands on", async () => {
    const ticket = { url: "https://p/__flow/ticket?t=x", expiresAt: "z" };
    fetchMock.mockResolvedValueOnce(respond(200, ticket));
    fetchMock.mockResolvedValueOnce(respond(200, ticket));
    expect(await createPreviewTicket("s1", 5173)).toEqual(ticket);
    await createPreviewTicket("s1", 0, "/repo/a b.html?x=1");
    expect(fetchMock.mock.calls[0][0]).toBe(
      "/api/sessions/s1/previews/5173/ticket",
    );
    expect(fetchMock.mock.calls[0][1]?.method).toBe("POST");
    expect(fetchMock.mock.calls[1][0]).toBe(
      "/api/sessions/s1/previews/0/ticket?to=%2Frepo%2Fa%20b.html%3Fx%3D1",
    );
  });

  it("reads a worktree's diff", async () => {
    const diff = { repo: "o/r", baseRef: "main", baseSha: "abc", files: [] };
    fetchMock.mockResolvedValueOnce(respond(200, diff));
    await expect(getSessionDiff("s/1", "r 1")).resolves.toEqual(diff);
    expect(fetchMock.mock.calls[0][0]).toBe(
      "/api/sessions/s%2F1/repos/r%201/diff",
    );
    expect(fetchMock.mock.calls[0][1]?.method).toBe("GET");
  });

  it("reads a session's recap", async () => {
    const recap = { recap: "r", entries: [] };
    fetchMock.mockResolvedValueOnce(respond(200, recap));
    await expect(getSessionRecap("s/1")).resolves.toEqual(recap);
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s%2F1/recap");
    expect(fetchMock.mock.calls[0][1]?.method).toBe("GET");
  });

  it("posts a message as JSON", async () => {
    fetchMock.mockResolvedValueOnce(
      respond(202, { messageId: "m1", queued: false }),
    );
    const accepted = await sendMessage("s1", { clientId: "m1", text: "hi" });
    expect(accepted).toEqual({ messageId: "m1", queued: false });
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe("/api/sessions/s1/messages");
    expect(init?.method).toBe("POST");
    expect(JSON.parse(String(init?.body))).toEqual({
      clientId: "m1",
      text: "hi",
    });
    expect((init?.headers as Record<string, string>)["Content-Type"]).toBe(
      "application/json",
    );
  });

  it("answers a permission and interrupts with 204", async () => {
    fetchMock.mockResolvedValueOnce(respond(204));
    fetchMock.mockResolvedValueOnce(respond(204));
    await expect(
      replyPermission("s1", "perm-1", "allow_always"),
    ).resolves.toBeUndefined();
    await expect(interruptTurn("s1")).resolves.toBeUndefined();
    expect(fetchMock.mock.calls[0][0]).toBe(
      "/api/sessions/s1/permissions/perm-1",
    );
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      decision: "allow_always",
    });
    expect(fetchMock.mock.calls[1][0]).toBe("/api/sessions/s1/interrupt");
  });

  it("stops one background task by its id alone", async () => {
    fetchMock.mockResolvedValueOnce(respond(204));
    await interruptTurn("s1", { taskId: "w8xclgdg6", background: true });
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1/interrupt");
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      taskId: "w8xclgdg6",
    });
  });

  it("treats an empty 2xx body as undefined", async () => {
    fetchMock.mockResolvedValueOnce(respond(202));
    await expect(sendMessage("s", { clientId: "c", text: "t" })).resolves.toBe(
      undefined,
    );
  });

  it("throws the error code of a non-2xx answer", async () => {
    fetchMock.mockResolvedValueOnce(
      respond(409, { code: "session_archived", field: "text" }),
    );
    const err = await sendMessage("s", { clientId: "c", text: "t" }).catch(
      (e: unknown) => e,
    );
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({
      code: "session_archived",
      status: 409,
      field: "text",
      coded: true,
    });
    expect(errorCode(err)).toBe("session_archived");
  });

  it("reads an unknown code, a non-JSON body and a network failure as internal", async () => {
    fetchMock.mockResolvedValueOnce(respond(500, { code: "brand_new" }));
    fetchMock.mockResolvedValueOnce(respond(502, undefined, "<html>"));
    fetchMock.mockRejectedValueOnce(new TypeError("offline"));
    for (let i = 0; i < 3; i++) {
      const err = await listSessions().catch((e: unknown) => e);
      expect(err).toBeInstanceOf(ApiError);
      expect(errorCode(err)).toBe("internal");
      // Not the server's own code: a reader must not take it for its answer.
      expect((err as ApiError).coded).toBe(false);
    }
    expect(errorCode(new Error("x"))).toBe("internal");
  });

  it("reads the auth session and signs out", async () => {
    fetchMock.mockResolvedValueOnce(
      respond(200, { signedIn: true, mode: "oidc", name: "Owner" }),
    );
    fetchMock.mockResolvedValueOnce(respond(204));
    await expect(getAuthSession()).resolves.toEqual({
      signedIn: true,
      mode: "oidc",
      name: "Owner",
    });
    await expect(logout()).resolves.toBeUndefined();
    expect(fetchMock.mock.calls[0][0]).toBe("/api/auth/session");
    expect(fetchMock.mock.calls[1][0]).toBe("/api/auth/logout");
    expect(fetchMock.mock.calls[1][1]?.method).toBe("POST");
  });

  it("reads and changes the profile and the connections", async () => {
    fetchMock.mockResolvedValueOnce(respond(200, { gitName: "a" }));
    fetchMock.mockResolvedValueOnce(respond(200, { gitName: "b" }));
    fetchMock.mockResolvedValueOnce(respond(200, { apiKeys: [] }));
    fetchMock.mockResolvedValueOnce(respond(201, { id: "k" }));
    fetchMock.mockResolvedValueOnce(respond(204));
    await getProfile();
    await updateProfile({ gitName: "b" });
    await getConnections();
    await createApiKey({ kind: "claude_token", value: "v" });
    await deleteApiKey("k/1");
    const calls = fetchMock.mock.calls.map(([url, init]) => [
      url,
      init?.method,
      init?.body,
    ]);
    expect(calls).toEqual([
      ["/api/profile", "GET", undefined],
      ["/api/profile", "PATCH", '{"gitName":"b"}'],
      ["/api/connections", "GET", undefined],
      [
        "/api/connections/api-keys",
        "POST",
        '{"kind":"claude_token","value":"v"}',
      ],
      ["/api/connections/api-keys/k%2F1", "DELETE", undefined],
    ]);
  });

  it("starts a config repository sync and returns its state", async () => {
    fetchMock.mockResolvedValueOnce(respond(202, { state: "syncing" }));
    await expect(syncConfigRepo()).resolves.toEqual({ state: "syncing" });
    expect(fetchMock.mock.calls[0][0]).toBe("/api/profile/config-sync");
    expect(fetchMock.mock.calls[0][1]?.method).toBe("POST");
  });

  it("drives the GitHub connection and lists its repositories", async () => {
    fetchMock.mockResolvedValueOnce(respond(200, { userCode: "ABCD-1234" }));
    fetchMock.mockResolvedValueOnce(respond(200, { state: "pending" }));
    fetchMock.mockResolvedValueOnce(respond(204));
    fetchMock.mockResolvedValueOnce(respond(200, { items: [] }));
    fetchMock.mockResolvedValueOnce(respond(200, { items: [] }));
    await expect(startGitHubDeviceFlow()).resolves.toEqual({
      userCode: "ABCD-1234",
    });
    await expect(pollGitHubDeviceFlow()).resolves.toEqual({
      state: "pending",
    });
    await disconnectGitHub();
    await listGitHubRepos();
    await listGitHubRepos("a b");
    const calls = fetchMock.mock.calls.map(([url, init]) => [
      url,
      init?.method,
    ]);
    expect(calls).toEqual([
      ["/api/connections/github/device", "POST"],
      ["/api/connections/github/device/poll", "POST"],
      ["/api/connections/github", "DELETE"],
      ["/api/github/repos", "GET"],
      ["/api/github/repos?query=a%20b", "GET"],
    ]);
  });

  it("hands a search's signal to fetch", async () => {
    fetchMock.mockResolvedValueOnce(respond(200, { items: [] }));
    const ctl = new AbortController();
    await listGitHubRepos("x", ctl.signal);
    expect(fetchMock.mock.calls[0][1]?.signal).toBe(ctl.signal);
  });

  it("creates and deletes projects, retries their setup and drives the sandbox", async () => {
    fetchMock.mockResolvedValueOnce(respond(201, { id: "p" }));
    fetchMock.mockResolvedValueOnce(respond(204));
    fetchMock.mockResolvedValueOnce(respond(202, { id: "p 1" }));
    await createProject({ name: "n", repos: ["a/b"] });
    await deleteProject("p");
    await retrySetup("p 1");
    for (const a of ["start", "stop", "rebuild"] as const) {
      fetchMock.mockResolvedValueOnce(respond(202, { state: "setup" }));
      await expect(sandboxAction(a)).resolves.toEqual({ state: "setup" });
    }
    fetchMock.mockResolvedValueOnce(respond(200, { state: "warm" }));
    await expect(getSandbox()).resolves.toEqual({ state: "warm" });
    for (let i = 0; i < 3; i++) {
      fetchMock.mockResolvedValueOnce(
        respond(200, { state: "failed", lines: [] }),
      );
    }
    await getSetupLog();
    await getSetupLog(5);
    await getSetupLog(0, 1000);
    expect(
      fetchMock.mock.calls.map(([url, init]) => [url, init?.method]),
    ).toEqual([
      ["/api/projects", "POST"],
      ["/api/projects/p", "DELETE"],
      ["/api/projects/p%201/setup/retry", "POST"],
      ["/api/sandbox/start", "POST"],
      ["/api/sandbox/stop", "POST"],
      ["/api/sandbox/rebuild", "POST"],
      ["/api/sandbox", "GET"],
      ["/api/sandbox/setup-log", "GET"],
      ["/api/sandbox/setup-log?after=5", "GET"],
      ["/api/sandbox/setup-log?tail=1000", "GET"],
    ]);
  });

  it("adds and removes a project's repositories", async () => {
    fetchMock.mockResolvedValueOnce(respond(200, { id: "p 1" }));
    fetchMock.mockResolvedValueOnce(respond(204));
    await expect(addProjectRepo("p 1", { fullName: "a/b" })).resolves.toEqual({
      id: "p 1",
    });
    await expect(removeProjectRepo("p 1", "r/2")).resolves.toBeUndefined();
    expect(
      fetchMock.mock.calls.map(([url, init]) => [
        url,
        init?.method,
        init?.body,
      ]),
    ).toEqual([
      [
        "/api/projects/p%201/repos",
        "POST",
        JSON.stringify({ fullName: "a/b" }),
      ],
      ["/api/projects/p%201/repos/r%2F2", "DELETE", undefined],
    ]);
  });

  it("tells listeners about unauthenticated answers only", async () => {
    const heard = vi.fn();
    const off = onUnauthenticated(heard);
    fetchMock.mockResolvedValueOnce(respond(403, { code: "forbidden" }));
    fetchMock.mockResolvedValueOnce(respond(401, { code: "unauthenticated" }));
    fetchMock.mockResolvedValueOnce(respond(401, { code: "unauthenticated" }));
    await listSessions().catch(() => {});
    expect(heard).not.toHaveBeenCalled();
    await listSessions().catch(() => {});
    expect(heard).toHaveBeenCalledTimes(1);
    off();
    await listSessions().catch(() => {});
    expect(heard).toHaveBeenCalledTimes(1);
  });

  it("uploads and reads attachments as raw bytes", async () => {
    const heard = vi.fn();
    const off = onUnauthenticated(heard);
    const stored = {
      id: "a/1",
      name: "x y.png",
      mediaType: "image/png",
      size: 3,
    };
    fetchMock.mockResolvedValueOnce(respond(200, stored));
    const bytes = new Blob([new Uint8Array([1, 2, 3])], { type: "image/png" });
    await expect(
      uploadAttachment("s/1", "a/1", bytes, "x y.png"),
    ).resolves.toEqual(stored);
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe("/api/sessions/s%2F1/attachments/a%2F1?name=x%20y.png");
    expect(init?.method).toBe("PUT");
    expect(init?.body).toBe(bytes);
    expect(init?.credentials).toBe("same-origin");
    expect(new Headers(init?.headers).get("Content-Type")).toBe(
      "application/octet-stream",
    );

    fetchMock.mockResolvedValueOnce(
      new Response(new Uint8Array([7, 8]), { status: 200 }),
    );
    const got = await fetchAttachment("s/1", "a/1");
    expect(fetchMock.mock.calls[1][0]).toBe(
      "/api/sessions/s%2F1/attachments/a%2F1",
    );
    expect(fetchMock.mock.calls[1][1]?.method).toBe("GET");
    expect(new Uint8Array(await got.arrayBuffer())).toEqual(
      new Uint8Array([7, 8]),
    );

    fetchMock.mockResolvedValueOnce(respond(413, { code: "too_large" }));
    fetchMock.mockResolvedValueOnce(respond(401, { code: "unauthenticated" }));
    fetchMock.mockRejectedValueOnce(new TypeError("network"));
    await expect(
      uploadAttachment("s", "a", bytes, "a.png"),
    ).rejects.toBeInstanceOf(ApiError);
    await expect(fetchAttachment("s", "a")).rejects.toMatchObject({
      code: "unauthenticated",
    });
    expect(heard).toHaveBeenCalledTimes(1);
    await expect(fetchAttachment("s", "a")).rejects.toMatchObject({
      code: "internal",
      status: 0,
    });
    off();
  });

  it("calls the conversation-loop operations", async () => {
    for (let i = 0; i < 5; i++) fetchMock.mockResolvedValueOnce(respond(204));
    fetchMock.mockResolvedValueOnce(
      respond(200, { summary: { id: "s/1", title: "New" } }),
    );
    await replyQuestion("s/1", "q 1", {
      answers: [{ questionId: "q", optionIds: ["a"] }],
    });
    await replyPlan("s/1", "p1", { decision: "approved", mode: "auto" });
    await markSessionSeen("s/1", 7);
    await sendQueuedNow("s/1", "m/1");
    await removeQueued("s/1", "m/1");
    await expect(updateSession("s/1", { title: "New" })).resolves.toMatchObject(
      { summary: { title: "New" } },
    );
    const calls = fetchMock.mock.calls.map((c) => [
      c[0],
      c[1]?.method,
      c[1]?.body === undefined ? undefined : JSON.parse(String(c[1].body)),
    ]);
    expect(calls).toEqual([
      [
        "/api/sessions/s%2F1/questions/q%201",
        "POST",
        { answers: [{ questionId: "q", optionIds: ["a"] }] },
      ],
      [
        "/api/sessions/s%2F1/plans/p1",
        "POST",
        { decision: "approved", mode: "auto" },
      ],
      ["/api/sessions/s%2F1/seen", "POST", { seq: 7 }],
      ["/api/sessions/s%2F1/queue/m%2F1/send-now", "POST", undefined],
      ["/api/sessions/s%2F1/queue/m%2F1", "DELETE", undefined],
      ["/api/sessions/s%2F1", "PATCH", { title: "New" }],
    ]);
  });

  it("tells a lost answer from a refusal", () => {
    expect(answerLost(new ApiError("internal", 0))).toBe(true);
    expect(answerLost(new ApiError("internal", 502))).toBe(true);
    expect(answerLost(new TypeError("x"))).toBe(true);
    expect(answerLost(new ApiError("not_implemented", 501))).toBe(false);
    expect(answerLost(new ApiError("conflict", 409))).toBe(false);
  });
});
