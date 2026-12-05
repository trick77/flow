import { useRef, useState, type ClipboardEvent, type DragEvent } from "react";
import { useTranslation } from "react-i18next";

import { Icon } from "../shell/Icon";
import { ACCEPTED_TYPES } from "./attachments";

// The ways images reach a composer: dropped on its form, pasted into its
// box, picked with its attach button. Both composers use them alike.

const carriesFiles = (e: DragEvent) =>
  Array.from(e.dataTransfer?.types ?? []).includes("Files");

// useAttachDrop: the form's drag handlers, whether the drop overlay shows,
// and the box's paste handler. Nothing is taken while canAttach is false.
export function useAttachDrop(
  canAttach: boolean,
  onFiles: (files: File[]) => void,
) {
  // Counts dragenter minus dragleave: entering a child must not hide the
  // overlay.
  const dragDepth = useRef(0);
  const [dragging, setDragging] = useState(false);

  const onDragEnter = (e: DragEvent) => {
    if (!canAttach || !carriesFiles(e)) return;
    e.preventDefault();
    dragDepth.current++;
    setDragging(true);
  };
  const onDragOver = (e: DragEvent) => {
    if (!canAttach || !carriesFiles(e)) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = "copy";
  };
  const onDragLeave = (e: DragEvent) => {
    if (dragDepth.current === 0 || !carriesFiles(e)) return;
    dragDepth.current--;
    if (dragDepth.current === 0) setDragging(false);
  };
  const onDrop = (e: DragEvent) => {
    dragDepth.current = 0;
    setDragging(false);
    if (!canAttach || !carriesFiles(e)) return;
    e.preventDefault();
    onFiles(Array.from(e.dataTransfer.files));
  };

  // A copy from a spreadsheet or word processor carries a picture of it
  // next to its text and HTML: that paste is text. An image with only its
  // name as text (a file copied in a file manager) or only HTML (a
  // browser's "copy image") attaches.
  const onPaste = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    if (!canAttach) return;
    const types = Array.from(e.clipboardData?.types ?? []);
    if (types.includes("text/plain") && types.includes("text/html")) return;
    const images = Array.from(e.clipboardData?.files ?? []).filter((f) =>
      f.type.startsWith("image/"),
    );
    if (images.length === 0) return;
    e.preventDefault();
    onFiles(images);
  };

  return {
    dragging: dragging && canAttach,
    dropHandlers: { onDragEnter, onDragOver, onDragLeave, onDrop },
    onPaste,
  };
}

// DropOverlay covers the form while files are dragged over it.
export function DropOverlay() {
  const { t } = useTranslation("composer");
  return (
    <div className="comp-drop" aria-hidden="true">
      <Icon name="image" />
      <span>{t("attachDrop")}</span>
    </div>
  );
}

// AttachButton opens the file picker; the files picked go to onFiles.
export function AttachButton({
  disabled,
  onFiles,
}: {
  disabled: boolean;
  onFiles: (files: File[]) => void;
}) {
  const { t } = useTranslation("composer");
  const fileInput = useRef<HTMLInputElement>(null);
  return (
    <>
      <button
        className="comp-attach"
        type="button"
        aria-label={t("attach")}
        title={t("attach")}
        disabled={disabled}
        onClick={() => fileInput.current?.click()}
      >
        <Icon name="image" />
      </button>
      <input
        ref={fileInput}
        type="file"
        multiple
        accept={ACCEPTED_TYPES.join(",")}
        hidden
        tabIndex={-1}
        onChange={(e) => {
          const files = Array.from(e.target.files ?? []);
          e.target.value = "";
          onFiles(files);
        }}
      />
    </>
  );
}
