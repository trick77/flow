import { useId, useState, type KeyboardEvent, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { isComposingKey } from "../shell/composingKey";
import { nextOption } from "../shell/listbox";
import { slashCompletion, slashSuggestions, type SlashCommand } from "./slash";

// useSlashMenu is a box's list of Flow's commands (slash.ts), open while its
// text is a lone "/token". Up and Down move the active command, Tab and Enter
// put it into the box, Escape closes the list until the text changes. The
// textarea keeps the focus and stays a text field: it points at the list
// and its active command. off: the box takes no command now.
export function useSlashMenu(
  text: string,
  complete: (text: string) => void,
  off = false,
): {
  menu: ReactNode;
  // onKeyDown takes the keys the open list answers; true when it took one.
  onKeyDown: (e: KeyboardEvent<HTMLTextAreaElement>) => boolean;
  inputProps: {
    "aria-autocomplete": "list";
    "aria-controls": string | undefined;
    "aria-activedescendant": string | undefined;
  };
} {
  const { t } = useTranslation("composer");
  const id = useId();
  // Escape closes the list for the text it was pressed on; another text
  // forgets it, so the same text later opens the list again.
  const [dismissedFor, setDismissedFor] = useState<string | null>(null);
  if (dismissedFor !== null && dismissedFor !== text) setDismissedFor(null);
  // The active command, for the text it was chosen on: a new text starts
  // again at the first.
  const [active, setActive] = useState({ text, index: 0 });
  const shown: readonly SlashCommand[] =
    off || dismissedFor === text ? [] : slashSuggestions(text);
  const open = shown.length > 0;
  const current =
    active.text === text && active.index < shown.length ? active.index : 0;
  const optionId = (i: number) => `${id}-opt-${i}`;
  // Tab and Enter pick, modifiers pass and Escape only dismisses: the
  // textarea's keys, not listboxKey's; the stepping is the same.
  const move = (step: 1 | -1) =>
    setActive({ text, index: nextOption(current, step, shown.length) });
  const pick = (c: SlashCommand) => complete(slashCompletion(c));

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (!open || isComposingKey(e)) return false;
    if (e.altKey || e.ctrlKey || e.metaKey) return false;
    switch (e.key) {
      case "ArrowDown":
        move(1);
        break;
      case "ArrowUp":
        move(-1);
        break;
      case "Escape":
        setDismissedFor(text);
        break;
      case "Tab":
      case "Enter":
        if (e.shiftKey) return false;
        pick(shown[current]);
        break;
      default:
        return false;
    }
    e.preventDefault();
    return true;
  };

  const menu = open && (
    <ul
      className="pop up pop-list slash-menu"
      role="listbox"
      id={`${id}-list`}
      aria-label={t("slashLabel")}
    >
      {shown.map((c, i) => (
        <li
          key={c.name}
          id={optionId(i)}
          role="option"
          aria-selected={i === current}
          className={i === current ? "opt active" : "opt"}
          // The textarea keeps the focus.
          onMouseDown={(e) => e.preventDefault()}
          onMouseMove={() => i !== current && setActive({ text, index: i })}
          onClick={() => pick(c)}
        >
          <span className="slash-name mono">/{c.name}</span>
          <span className="grow d">{t(c.description)}</span>
        </li>
      ))}
    </ul>
  );

  return {
    menu,
    onKeyDown,
    inputProps: {
      "aria-autocomplete": "list",
      "aria-controls": open ? `${id}-list` : undefined,
      "aria-activedescendant": open ? optionId(current) : undefined,
    },
  };
}
