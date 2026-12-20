import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";

// Moved shows its children in another element (to), or in place without one.
// They are mounted once, into a node of their own, and only that node moves:
// what the owner typed or sent in a card stays with it, and no second copy
// can answer again.
export function Moved({
  to,
  children,
}: {
  to: HTMLElement | null;
  children: ReactNode;
}) {
  const home = useRef<HTMLDivElement>(null);
  const [host] = useState(() => {
    const el = document.createElement("div");
    el.className = "moved";
    return el;
  });
  useLayoutEffect(() => {
    (to ?? home.current)?.append(host);
    return () => host.remove();
  }, [to, host]);
  return (
    <div className="moved" ref={home}>
      {createPortal(children, host)}
    </div>
  );
}
