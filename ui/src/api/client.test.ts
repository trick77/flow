import {
  answerLost,
  ApiError,
  errorCode,
  getSession,
  listSessions,
  onUnauthenticated,
  sendMessage,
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

  it("reads JSON and escapes ids in paths", async () => {
    fetchMock.mockResolvedValueOnce(respond(200, { items: [] }));
    fetchMock.mockResolvedValueOnce(respond(200, { lastSeq: 3 }));
    await expect(listSessions()).resolves.toEqual({ items: [] });
    await getSession("a/b");
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions");
    expect(fetchMock.mock.calls[0][1]?.method).toBe("GET");
    expect(fetchMock.mock.calls[1][0]).toBe("/api/sessions/a%2Fb");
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
      expect(errorCode(err)).toBe("internal");
      // Not the server's own code: a reader must not take it for its answer.
      expect((err as ApiError).coded).toBe(false);
    }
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

  it("uploads attachments as raw bytes with the session cookie", async () => {
    const heard = vi.fn();
    const off = onUnauthenticated(heard);
    const stored = { id: "a/1", name: "x.png", mediaType: "image/png" };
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

    fetchMock.mockResolvedValueOnce(respond(401, { code: "unauthenticated" }));
    await expect(
      uploadAttachment("s", "a", bytes, "a.png"),
    ).rejects.toMatchObject({ code: "unauthenticated" });
    expect(heard).toHaveBeenCalledTimes(1);
    off();
  });

  it("tells a lost answer from a refusal", () => {
    expect(answerLost(new ApiError("internal", 0))).toBe(true);
    expect(answerLost(new ApiError("internal", 502))).toBe(true);
    expect(answerLost(new ApiError("conflict", 409))).toBe(false);
  });
});
