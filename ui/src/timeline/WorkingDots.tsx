// WorkingDots: three clay dots that bounce in sequence, the mark of the
// turn's one live line. Decoration only: the line's text and the timeline's
// polite live region say what happens.
export function WorkingDots() {
  return (
    <span className="dots" aria-hidden="true">
      <span />
      <span />
      <span />
    </span>
  );
}
