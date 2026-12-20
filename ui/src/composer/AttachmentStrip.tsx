import { useTranslation } from "react-i18next";

import { Icon } from "../shell/Icon";
import type { AttachmentItem } from "./attachments";

// AttachmentStrip: the files attached to the next message, each with its
// remove button. An image is its thumbnail, a PDF its name beside the file
// icon. disabled while the message (and so the files) is sent.
export function AttachmentStrip({
  items,
  disabled,
  onRemove,
}: {
  items: readonly AttachmentItem[];
  disabled: boolean;
  onRemove: (id: string) => void;
}) {
  const { t } = useTranslation("composer");
  return (
    <ul className="att-strip">
      {items.map((it) => (
        <li
          key={it.id}
          className={it.mediaType === "application/pdf" ? "att att-doc" : "att"}
          title={it.name}
          aria-busy={disabled}
        >
          {it.mediaType === "application/pdf" ? (
            <span className="att-doc-in">
              <Icon name="file" />
              <span className="att-doc-name">{it.name}</span>
            </span>
          ) : (
            <img src={it.url} alt={it.name} />
          )}
          <button
            type="button"
            className="att-x"
            aria-label={t("attachRemove", { name: it.name })}
            disabled={disabled}
            onClick={() => onRemove(it.id)}
          >
            <Icon name="x" />
          </button>
        </li>
      ))}
    </ul>
  );
}
