// The one-shot enter animations of index.css and the area stylesheets.
export const ENTER_ANIMATIONS: ReadonlySet<string> = new Set([
  "reveal-in",
  "pop-in",
  "scrim-in",
  "dialog-in",
  "swap-in",
]);

// A CSS animation restarts whenever its element leaves display: none, and the
// session view stays mounted under .view[hidden]: without this every open
// fold, popover or copy label would enter again on the way back from another
// page. Once an enter animation ended, the element drops it for good; a keyed
// remount is a fresh node and animates again.
export function settleEnterAnimations(root: Document = document): () => void {
  const settle = (e: Event) => {
    const { target } = e;
    if (!ENTER_ANIMATIONS.has((e as AnimationEvent).animationName)) return;
    if (target instanceof HTMLElement || target instanceof SVGElement) {
      target.style.animation = "none";
    }
  };
  root.addEventListener("animationend", settle);
  return () => root.removeEventListener("animationend", settle);
}
