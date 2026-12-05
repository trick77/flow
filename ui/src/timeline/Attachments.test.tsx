import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { Attachment } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { AttachmentThumbs, SandboxWarm } from "./Attachments";

const en = resources.en;

const att = (id: string): Attachment => ({
  id,
  name: `${id}.png`,
  mediaType: "image/png",
  size: 3,
});

describe("AttachmentThumbs", () => {
  const fetchMock = vi.fn<typeof fetch>();
  const create = vi.fn<(b: Blob) => string>();
  const revoke = vi.fn<(u: string) => void>();
  let n = 0;
  beforeEach(() => {
    n = 0;
    fetchMock.mockReset();
    create.mockReset().mockImplementation(() => `blob:test/${++n}`);
    revoke.mockReset();
    vi.stubGlobal("fetch", fetchMock);
    URL.createObjectURL = create;
    URL.revokeObjectURL = revoke;
  });
  afterEach(() => vi.unstubAllGlobals());

  const png = () =>
    new Response(new Blob([new Uint8Array([1, 2, 3])]), {
      status: 200,
      headers: { "Content-Type": "image/png" },
    });

  it("shows a placeholder, then the image, and revokes it on unmount", async () => {
    fetchMock.mockImplementation(() => Promise.resolve(png()));
    const { unmount } = render(
      <AttachmentThumbs sessionId="s1" attachments={[att("a"), att("b")]} />,
    );
    expect(screen.getByRole("img", { name: "Loading a.png" })).toHaveAttribute(
      "aria-busy",
      "true",
    );
    const a = await screen.findByRole("img", { name: "a.png" });
    expect(a).toHaveAttribute("src", "blob:test/1");
    expect(await screen.findByRole("img", { name: "b.png" })).toHaveAttribute(
      "src",
      "blob:test/2",
    );
    expect(fetchMock.mock.calls.map((c) => c[0])).toEqual([
      "/api/sessions/s1/attachments/a",
      "/api/sessions/s1/attachments/b",
    ]);
    unmount();
    expect(revoke.mock.calls.map((c) => c[0]).sort()).toEqual([
      "blob:test/1",
      "blob:test/2",
    ]);
  });

  it("aborts a read still under way on unmount", () => {
    let signal: AbortSignal | undefined;
    fetchMock.mockImplementation((_url, init) => {
      signal = init?.signal ?? undefined;
      return new Promise<Response>(() => {});
    });
    const { unmount } = render(
      <AttachmentThumbs sessionId="s1" attachments={[att("a")]} />,
    );
    expect(signal?.aborted).toBe(false);
    unmount();
    expect(signal?.aborted).toBe(true);
    expect(create).not.toHaveBeenCalled();
  });

  it("falls back to the name chip once, without retrying", async () => {
    fetchMock.mockResolvedValue(
      new Response(JSON.stringify({ code: "not_found" }), { status: 404 }),
    );
    render(<AttachmentThumbs sessionId="s1" attachments={[att("gone")]} />);
    expect(await screen.findByText("gone.png")).toBeInTheDocument();
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    expect(screen.queryByRole("img")).not.toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("reads an image that failed for now again on a click on its chip", async () => {
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ code: "internal" }), { status: 500 }),
    );
    render(<AttachmentThumbs sessionId="s1" attachments={[att("a")]} />);
    const chip = await screen.findByRole("button", {
      name: en.timeline.attachmentRetryName.replace("{{name}}", "a.png"),
    });
    expect(chip).toHaveAttribute("title", en.timeline.attachmentRetry);
    expect(fetchMock).toHaveBeenCalledTimes(1);

    fetchMock.mockImplementationOnce(() => Promise.resolve(png()));
    fireEvent.click(chip);
    expect(await screen.findByRole("img", { name: "a.png" })).toHaveAttribute(
      "src",
      "blob:test/1",
    );
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("shows only names without a session", () => {
    render(<AttachmentThumbs attachments={[att("a"), att("b")]} />);
    expect(screen.getByText("a.png")).toBeInTheDocument();
    expect(screen.getByText("b.png")).toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  describe("the viewer", () => {
    const openViewer = async () => {
      fetchMock.mockImplementation(() => Promise.resolve(png()));
      render(<AttachmentThumbs sessionId="s1" attachments={[att("a")]} />);
      await screen.findByRole("img", { name: "a.png" });
      const thumb = screen.getByRole("button", { name: "a.png" });
      fireEvent.click(thumb);
      const dialog = screen.getByRole("dialog", { name: "a.png" });
      expect(dialog).toHaveAttribute("aria-modal", "true");
      const close = screen.getByRole("button", {
        name: en.timeline.imageClose,
      });
      expect(close).toHaveFocus();
      return { thumb, dialog, close };
    };

    it("closes by Escape and gives focus back", async () => {
      const { thumb, dialog } = await openViewer();
      const outer = vi.fn();
      document.addEventListener("keydown", outer);
      fireEvent.keyDown(dialog, { key: "Escape" });
      document.removeEventListener("keydown", outer);
      expect(outer).not.toHaveBeenCalled();
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(thumb).toHaveFocus();
    });

    it("closes by the scrim, not by the image", async () => {
      const { dialog } = await openViewer();
      const img = dialog.querySelector("img") as HTMLElement;
      fireEvent.mouseDown(img);
      expect(screen.getByRole("dialog")).toBeInTheDocument();
      fireEvent.mouseDown(dialog.parentElement as HTMLElement);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });

    it("closes by its button", async () => {
      const { thumb, close } = await openViewer();
      fireEvent.click(close);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(thumb).toHaveFocus();
    });

    it("closes by Escape after a click on the image took the focus", async () => {
      const { thumb, dialog, close } = await openViewer();
      const img = dialog.querySelector("img") as HTMLElement;
      fireEvent.mouseDown(img);
      fireEvent.click(img);
      close.blur();
      expect(close).not.toHaveFocus();
      fireEvent.keyDown(document.body, { key: "Escape" });
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(thumb).toHaveFocus();
      // Closed: Escape is no longer taken.
      const outer = vi.fn();
      document.addEventListener("keydown", outer);
      fireEvent.keyDown(document.body, { key: "Escape" });
      document.removeEventListener("keydown", outer);
      expect(outer).toHaveBeenCalledTimes(1);
    });

    it("keeps Tab on the close button", async () => {
      const { dialog, close } = await openViewer();
      fireEvent.keyDown(dialog, { key: "Tab" });
      expect(close).toHaveFocus();
    });
  });

  it("revokes nothing it did not create", async () => {
    fetchMock.mockImplementation(() => Promise.resolve(png()));
    const { unmount } = render(
      <AttachmentThumbs sessionId="s1" attachments={[att("a")]} />,
    );
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    unmount();
    expect(revoke).toHaveBeenCalledTimes(1);
  });

  describe("with the sandbox down", () => {
    const failing = (code: string, status: number) => () =>
      Promise.resolve(new Response(JSON.stringify({ code }), { status }));
    const view = (warm: boolean) => (
      <SandboxWarm.Provider value={warm}>
        <AttachmentThumbs sessionId="s1" attachments={[att("a")]} />
      </SandboxWarm.Provider>
    );

    it("reads the image again once the sandbox is warm", async () => {
      fetchMock.mockImplementationOnce(failing("sandbox_unavailable", 503));
      const { rerender, unmount } = render(view(false));
      expect(await screen.findByText("a.png")).toBeInTheDocument();
      expect(fetchMock).toHaveBeenCalledTimes(1);
      // Still down: nothing more.
      rerender(view(false));
      expect(fetchMock).toHaveBeenCalledTimes(1);

      fetchMock.mockImplementationOnce(() => Promise.resolve(png()));
      rerender(view(true));
      expect(await screen.findByRole("img", { name: "a.png" })).toHaveAttribute(
        "src",
        "blob:test/1",
      );
      expect(fetchMock).toHaveBeenCalledTimes(2);
      unmount();
      expect(revoke).toHaveBeenCalledWith("blob:test/1");
    });

    it("tries once per turn to warm, no loop", async () => {
      fetchMock.mockImplementation(failing("sandbox_unavailable", 503));
      const { rerender } = render(view(false));
      await screen.findByText("a.png");
      rerender(view(true));
      await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
      expect(await screen.findByText("a.png")).toBeInTheDocument();
      rerender(view(true));
      rerender(view(false));
      rerender(view(true));
      await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(3));
      await screen.findByText("a.png");
      expect(fetchMock).toHaveBeenCalledTimes(3);
    });

    it("leaves an image that does not exist alone", async () => {
      fetchMock.mockImplementation(failing("not_found", 404));
      const { rerender } = render(view(false));
      expect(await screen.findByText("a.png")).toBeInTheDocument();
      rerender(view(true));
      expect(screen.getByText("a.png")).toBeInTheDocument();
      expect(fetchMock).toHaveBeenCalledTimes(1);
    });

    it("aborts a read again under way on unmount", () => {
      let signal: AbortSignal | undefined;
      fetchMock.mockImplementation((_url, init) => {
        signal = init?.signal ?? undefined;
        return new Promise<Response>(() => {});
      });
      const { unmount } = render(view(true));
      unmount();
      expect(signal?.aborted).toBe(true);
      expect(revoke).not.toHaveBeenCalled();
    });
  });
});
