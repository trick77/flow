import { fireEvent, render, screen } from "@testing-library/react";

import { resources } from "../i18n/resources";
import type { AttachmentItem } from "./attachments";
import { AttachmentStrip } from "./AttachmentStrip";

const en = resources.en;

const blob = (type: string) => new Blob([new Uint8Array([1])], { type });
const item = (over: Partial<AttachmentItem>): AttachmentItem => ({
  id: "1",
  name: "a.png",
  mediaType: "image/png",
  blob: blob("image/png"),
  url: "blob:1",
  ...over,
});

describe("AttachmentStrip", () => {
  it("shows an image as a thumbnail and a PDF as its name, each removable", () => {
    const onRemove = vi.fn();
    render(
      <AttachmentStrip
        items={[
          item({ id: "a", name: "shot.png", url: "blob:a" }),
          item({
            id: "p",
            name: "spec.pdf",
            mediaType: "application/pdf",
            blob: blob("application/pdf"),
            url: undefined,
          }),
        ]}
        disabled={false}
        onRemove={onRemove}
      />,
    );
    expect(screen.getByRole("img", { name: "shot.png" })).toHaveAttribute(
      "src",
      "blob:a",
    );
    expect(
      screen.queryByRole("img", { name: "spec.pdf" }),
    ).not.toBeInTheDocument();
    expect(screen.getByText("spec.pdf")).toBeInTheDocument();
    expect(screen.getByTitle("spec.pdf")).toBeInTheDocument();

    fireEvent.click(
      screen.getByRole("button", {
        name: en.composer.attachRemove.replace("{{name}}", "shot.png"),
      }),
    );
    fireEvent.click(
      screen.getByRole("button", {
        name: en.composer.attachRemove.replace("{{name}}", "spec.pdf"),
      }),
    );
    expect(onRemove.mock.calls).toEqual([["a"], ["p"]]);
  });

  it("holds the remove buttons back while the message is sent", () => {
    render(
      <AttachmentStrip
        items={[
          item({ id: "p", name: "spec.pdf", mediaType: "application/pdf" }),
        ]}
        disabled
        onRemove={vi.fn()}
      />,
    );
    expect(
      screen.getByRole("button", {
        name: en.composer.attachRemove.replace("{{name}}", "spec.pdf"),
      }),
    ).toBeDisabled();
  });
});
