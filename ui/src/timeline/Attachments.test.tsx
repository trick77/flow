import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";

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

const pdf = (id: string, name = `${id}.pdf`): Attachment => ({
  id,
  name,
  mediaType: "application/pdf",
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

  const pdfRes = () =>
    new Response(new Blob([new Uint8Array([1, 2, 3])]), {
      status: 200,
      headers: { "Content-Type": "application/pdf" },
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

  it("opens the viewer, closes it by Escape and gives focus back", async () => {
    fetchMock.mockImplementation(() => Promise.resolve(png()));
    render(<AttachmentThumbs sessionId="s1" attachments={[att("a")]} />);
    await screen.findByRole("img", { name: "a.png" });
    const thumb = screen.getByRole("button", { name: "a.png" });
    fireEvent.click(thumb);
    const dialog = screen.getByRole("dialog", { name: "a.png" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(
      screen.getByRole("button", { name: en.timeline.imageClose }),
    ).toHaveFocus();
    const outer = vi.fn();
    document.addEventListener("keydown", outer);
    fireEvent.keyDown(dialog, { key: "Escape" });
    document.removeEventListener("keydown", outer);
    expect(outer).not.toHaveBeenCalled();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(thumb).toHaveFocus();
  });

  it("reads the image again once the sandbox is warm", async () => {
    const view = (warm: boolean) => (
      <SandboxWarm.Provider value={warm}>
        <AttachmentThumbs sessionId="s1" attachments={[att("a")]} />
      </SandboxWarm.Provider>
    );
    fetchMock.mockImplementationOnce(() =>
      Promise.resolve(
        new Response(JSON.stringify({ code: "sandbox_unavailable" }), {
          status: 503,
        }),
      ),
    );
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

  it("names a PDF without reading it; a click reads once and downloads it", async () => {
    const clicks: string[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      clicks.push(this.download);
    });
    render(
      <AttachmentThumbs sessionId="s1" attachments={[pdf("p", "spec.pdf")]} />,
    );
    const chip = screen.getByRole("button", {
      name: en.timeline.attachmentDownload.replace("{{name}}", "spec.pdf"),
    });
    expect(chip).toHaveAttribute(
      "title",
      en.timeline.attachmentDownload.replace("{{name}}", "spec.pdf"),
    );
    expect(fetchMock).not.toHaveBeenCalled();

    fetchMock.mockImplementation(() => Promise.resolve(pdfRes()));
    fireEvent.click(chip);
    expect(chip).toHaveAttribute("aria-busy", "true");
    await waitFor(() => expect(clicks).toEqual(["spec.pdf"]));
    expect(fetchMock.mock.calls.map((c) => c[0])).toEqual([
      "/api/sessions/s1/attachments/p",
    ]);
    expect(create).toHaveBeenCalledTimes(1);
  });

  it("keeps the download's URL until a timer revokes it", async () => {
    vi.useFakeTimers();
    try {
      const clicks: string[] = [];
      vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(
        function (this: HTMLAnchorElement) {
          clicks.push(this.download);
        },
      );
      fetchMock.mockImplementation(() => Promise.resolve(pdfRes()));
      render(
        <AttachmentThumbs
          sessionId="s1"
          attachments={[pdf("p", "spec.pdf")]}
        />,
      );
      fireEvent.click(
        screen.getByRole("button", {
          name: en.timeline.attachmentDownload.replace("{{name}}", "spec.pdf"),
        }),
      );
      // The read is a promise chain: let it answer, nothing is waited out.
      const settle = () =>
        act(async () => {
          await vi.advanceTimersByTimeAsync(0);
        });
      await settle();
      await settle();
      expect(clicks).toEqual(["spec.pdf"]);
      expect(revoke).not.toHaveBeenCalled();

      await act(async () => {
        await vi.advanceTimersByTimeAsync(40_000);
      });
      expect(revoke).toHaveBeenCalledWith("blob:test/1");
    } finally {
      vi.useRealTimers();
    }
  });

  it("downloads a PDF again on a click after a failure that is not not_found", async () => {
    const click = vi
      .spyOn(HTMLAnchorElement.prototype, "click")
      .mockImplementation(() => {});
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ code: "internal" }), { status: 500 }),
    );
    render(<AttachmentThumbs sessionId="s1" attachments={[pdf("p")]} />);
    fireEvent.click(
      screen.getByRole("button", {
        name: en.timeline.attachmentDownload.replace("{{name}}", "p.pdf"),
      }),
    );
    const chip = await screen.findByRole("button", {
      name: en.timeline.attachmentRetryName.replace("{{name}}", "p.pdf"),
    });
    expect(chip).toHaveAttribute("title", en.timeline.attachmentRetry);
    expect(fetchMock).toHaveBeenCalledTimes(1);

    fetchMock.mockImplementationOnce(() => Promise.resolve(pdfRes()));
    fireEvent.click(chip);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(click).toHaveBeenCalledTimes(1));
  });

  it("leaves only the name of a PDF that is gone", async () => {
    fetchMock.mockResolvedValue(
      new Response(JSON.stringify({ code: "not_found" }), { status: 404 }),
    );
    render(<AttachmentThumbs sessionId="s1" attachments={[pdf("p")]} />);
    fireEvent.click(
      screen.getByRole("button", {
        name: en.timeline.attachmentDownload.replace("{{name}}", "p.pdf"),
      }),
    );
    await screen.findByText("p.pdf");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("names an echo's PDF, without a button or a read", () => {
    render(<AttachmentThumbs attachments={[pdf("p")]} />);
    expect(screen.getByText("p.pdf")).toBeInTheDocument();
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
