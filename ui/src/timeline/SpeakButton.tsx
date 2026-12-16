import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Icon } from "../shell/Icon";

// SpeakButton reads an answer aloud with the browser's own voice; a second
// click stops it. While another answer speaks, a click does nothing until that
// one is stopped. A browser without speech synthesis shows no button, nor
// does an answer with nothing to say (a code block alone).
export function SpeakButton({ text }: { text: string }) {
  const { t } = useTranslation("timeline");
  // The utterance this button started and still owns: a cancelled one's late
  // end or error event must not end the next one's state.
  const current = useRef<SpeechSynthesisUtterance | null>(null);
  const [speaking, setSpeaking] = useState(false);
  // An answer leaving the screen stops its own narration.
  useEffect(
    () => () => {
      if (current.current) window.speechSynthesis?.cancel();
    },
    [],
  );
  if (typeof window === "undefined" || !window.speechSynthesis) return null;
  if (text === "") return null;

  function stop() {
    current.current = null;
    window.speechSynthesis?.cancel();
    setSpeaking(false);
  }

  // Safari speaks reliably only this way (as loom found): guard on the
  // engine's own speaking flag, no cancel() or resume() before speak(), an
  // end listener, then speak.
  function toggle() {
    const synth = window.speechSynthesis;
    // Ours: stop it. Also when the engine fell silent without an end event
    // (Chrome cuts long text off): the press means stop, not start over.
    if (current.current) {
      stop();
      return;
    }
    if (synth.speaking) return;
    const utterance = new SpeechSynthesisUtterance(text);
    // Unset, the engine takes the document's language (en-CH): a German
    // answer would get an English voice. The browser's language is the owner's.
    utterance.lang = navigator.language;
    const done = () => {
      if (current.current !== utterance) return;
      current.current = null;
      setSpeaking(false);
    };
    utterance.addEventListener("end", done);
    utterance.addEventListener("error", done);
    current.current = utterance;
    synth.speak(utterance);
    setSpeaking(true);
  }

  const label = speaking ? t("stopReading") : t("readAloud");
  return (
    <button
      type="button"
      className={speaking ? "code-copy speaking" : "code-copy"}
      aria-label={label}
      aria-pressed={speaking}
      title={label}
      onClick={toggle}
    >
      <Icon name="msg-volume" />
    </button>
  );
}
