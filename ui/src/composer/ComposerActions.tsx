import { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Icon, type IconName } from "../shell/Icon";
import { useMenu } from "../shell/useMenu";
import { popupRoom } from "./Picker";

// One entry of the composer's actions menu (attach images).
export type ComposerAction = {
  key: string;
  icon: IconName;
  label: string;
  disabled?: boolean;
  onSelect: () => void;
};

// ComposerActions is the composer's "+" button: a menu of what can be added
// to the message. Nothing renders without actions. An item's onSelect runs
// inside its click, before the menu closes: a file dialog needs the user's
// gesture.
export function ComposerActions({
  actions,
  disabled = false,
}: {
  actions: readonly ComposerAction[];
  disabled?: boolean;
}) {
  const { t } = useTranslation("composer");
  const buttonRef = useRef<HTMLButtonElement>(null);
  const { open, setOpen, wrap, menu, button, onKeyDown } = useMenu({
    buttonRef,
  });
  const menuId = useId();

  // On open, the menu takes the larger side of the button inside the area it
  // opens in (the timeline, or a new session's page before its first
  // message), above on a tie, and no more height than that side's room.
  const [placement, setPlacement] = useState<"up" | "down">("up");
  useLayoutEffect(() => {
    const m = open ? document.getElementById(menuId) : null;
    if (!m || !buttonRef.current) return;
    const room = popupRoom(buttonRef.current);
    const side = room.above < room.below ? "down" : "up";
    setPlacement(side);
    const max = side === "up" ? room.above : room.below;
    if (max < parseFloat(getComputedStyle(m).maxHeight))
      m.style.maxHeight = `${max}px`;
  }, [open, menuId]);

  // Hidden or disabled while open (a question took the composer): the menu
  // closes, so it does not come back open with the actions.
  const gone = disabled || actions.length === 0;
  useEffect(() => {
    if (open && gone) setOpen(false);
  }, [open, gone, setOpen]);

  if (actions.length === 0) return null;

  return (
    <div
      className="pick-wrap"
      ref={wrap}
      onKeyDown={(e) => {
        if (open && e.key === "Tab") {
          setOpen(false);
          return;
        }
        onKeyDown(e);
      }}
    >
      <button
        ref={button}
        className="comp-actions"
        type="button"
        aria-label={t("actions")}
        title={t("actions")}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        disabled={disabled}
        onClick={() => setOpen((o) => !o)}
        onKeyDown={(e) => {
          if (open) return;
          if (e.key === "ArrowDown" || e.key === "ArrowUp") {
            e.preventDefault();
            setOpen(true);
          }
        }}
      >
        <Icon name="plus" />
      </button>
      {open && (
        <div
          className={`pop ${placement} comp-actions-pop`}
          role="menu"
          id={menuId}
          aria-label={t("actions")}
          ref={menu}
          // A click on its padding or a disabled item keeps the focus.
          onMouseDown={(e) => e.preventDefault()}
        >
          {actions.map((a) => (
            <button
              key={a.key}
              type="button"
              role="menuitem"
              className="opt"
              disabled={a.disabled}
              onClick={() => {
                a.onSelect();
                setOpen(false);
                button.current?.focus();
              }}
            >
              <Icon name={a.icon} />
              <span className="grow">{a.label}</span>
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
