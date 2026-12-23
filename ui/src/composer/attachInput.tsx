import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ClipboardEvent,
  type ReactNode,
  type RefObject,
} from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { Icon } from "../shell/Icon";
import { ACCEPTED_TYPES } from "./attachments";

// The ways files reach a composer: dropped anywhere on the window, pasted
// into its box, picked with the file dialog its actions menu opens. Both
// composers use them alike.

const carriesFiles = (e: DragEvent) =>
  Array.from(e.dataTransfer?.types ?? []).includes("Files");

// useAttachDrop takes files dropped anywhere on the window for the composer
// around root: whether the drop overlay shows, and the box's paste handler.
// Nothing is taken while canAttach is false, the composer's view is hidden
// (it stays mounted) or a modal is open.
export function useAttachDrop(
  root: RefObject<HTMLElement | null>,
  canAttach: boolean,
  onFiles: (files: File[]) => void,
) {
  const [dragging, setDragging] = useState(false);
  const latest = useRef({ canAttach, onFiles });
  useLayoutEffect(() => {
    latest.current = { canAttach, onFiles };
  });

  // App's window guard refuses the drops not taken here. It may run first:
  // defaultPrevented says nothing.
  useEffect(() => {
    // A drag of one of the page's own pictures carries "Files" too in
    // Chromium. Only a drag from the page fires dragstart in it.
    // The dragged node, not a flag: removed mid-drag, its dragend never
    // reaches the window, a flag would stick.
    let dragged: Node | null = null;
    const own = () => {
      if (!dragged?.isConnected) dragged = null;
      return dragged !== null;
    };
    // The target the drag is over, not a count of enters and leaves: an
    // element removed under the pointer (a running timeline) never sends its
    // dragleave, a count would stick. Only a leave to nowhere (no
    // relatedTarget) from that target, or once it is gone from any, leaves
    // the window: moves inside a textarea enter and leave the textarea.
    let entered: Node | null = null;
    const show = (e: DragEvent) => {
      entered = e.target as Node;
      setDragging(true);
    };
    const hide = () => {
      entered = null;
      setDragging(false);
    };
    const acceptable = () =>
      latest.current.canAttach &&
      !!root.current &&
      !root.current.closest("[hidden]") &&
      document.querySelector('[aria-modal="true"]') === null;

    const onDragStart = (e: DragEvent) => {
      dragged = e.target as Node;
    };
    const onDragEnd = () => {
      dragged = null;
    };
    const onDragEnter = (e: DragEvent) => {
      if (own() || !carriesFiles(e)) return;
      if (!acceptable()) return hide();
      e.preventDefault();
      show(e);
    };
    const onDragOver = (e: DragEvent) => {
      if (own() || !carriesFiles(e)) return;
      if (!acceptable()) return hide();
      e.preventDefault();
      e.dataTransfer!.dropEffect = "copy";
      show(e);
    };
    const onDragLeave = (e: DragEvent) => {
      if (own() || !carriesFiles(e)) return;
      if (!acceptable()) return hide();
      if (e.relatedTarget !== null) return;
      if (e.target === entered || !entered?.isConnected) hide();
    };
    const onDrop = (e: DragEvent) => {
      const ignored = own() || !carriesFiles(e);
      dragged = null;
      if (ignored) return;
      hide();
      if (!acceptable()) return;
      e.preventDefault();
      const files = Array.from(e.dataTransfer!.files);
      if (files.length > 0) latest.current.onFiles(files);
    };
    window.addEventListener("dragstart", onDragStart);
    window.addEventListener("dragend", onDragEnd);
    window.addEventListener("dragenter", onDragEnter);
    window.addEventListener("dragover", onDragOver);
    window.addEventListener("dragleave", onDragLeave);
    window.addEventListener("drop", onDrop);
    return () => {
      window.removeEventListener("dragstart", onDragStart);
      window.removeEventListener("dragend", onDragEnd);
      window.removeEventListener("dragenter", onDragEnter);
      window.removeEventListener("dragover", onDragOver);
      window.removeEventListener("dragleave", onDragLeave);
      window.removeEventListener("drop", onDrop);
    };
  }, [root]);

  // A copy from a spreadsheet or word processor carries a picture of it
  // next to its text and HTML: that paste is text. A file with only its
  // name as text (a file copied in a file manager) or only HTML (a
  // browser's "copy image") attaches.
  const onPaste = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    if (!canAttach) return;
    const types = Array.from(e.clipboardData?.types ?? []);
    if (types.includes("text/plain") && types.includes("text/html")) return;
    const files = Array.from(e.clipboardData?.files ?? []).filter(
      (f) => f.type.startsWith("image/") || f.type === "application/pdf",
    );
    if (files.length === 0) return;
    e.preventDefault();
    onFiles(files);
  };

  return { dragging: dragging && canAttach, onPaste };
}

// DropOverlay covers the window while files are dragged over it.
export function DropOverlay() {
  const { t } = useTranslation("composer");
  return createPortal(
    <div className="comp-drop" aria-hidden="true">
      <Icon name="image" />
      <span>{t("attachDrop")}</span>
    </div>,
    document.body,
  );
}

// useAttachPicker is the file dialog for attachments: input is its hidden
// file input, to be rendered where it stays mounted (a closed menu must not
// take it away), open shows the dialog. It needs a user gesture: call open
// inside a click handler. The files picked go to onFiles.
export function useAttachPicker(onFiles: (files: File[]) => void): {
  open: () => void;
  input: ReactNode;
} {
  const ref = useRef<HTMLInputElement>(null);
  const input = (
    <input
      ref={ref}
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
  );
  return { open: () => ref.current?.click(), input };
}
