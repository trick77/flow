import type { KeyboardEvent as ReactKeyboardEvent } from "react";

// isComposingKey: the key belongs to an input method (IME), not to the app.
// Safari sends the Enter that confirms a candidate after compositionend, with
// isComposing false and keyCode 229.
export function isComposingKey(e: KeyboardEvent | ReactKeyboardEvent): boolean {
  const key = "nativeEvent" in e ? e.nativeEvent : e;
  return key.isComposing || key.keyCode === 229;
}
