import type { ReactNode } from "react";

import { RecapLine, RecapNote, type Recap } from "./Recap";
import "./recapframe.css";

// RecapFrame is a session's recap around its stream (children): in a margin
// right of it where the pane has room, else a line above it. Without a recap
// the stream keeps the whole pane.
export function RecapFrame({
  recap,
  children,
}: {
  recap: Recap;
  children: ReactNode;
}) {
  const shows = Boolean(recap.text);
  // The margin follows the stage, as it stands right of the stream: reading
  // and tab order go stream, composer, recap.
  return (
    <div className="rf-frame">
      {shows && (
        <div className="rf-top">
          <div className="rf-top-in">
            <RecapLine recap={recap} />
          </div>
        </div>
      )}
      <div className={shows ? "rf-stage columned" : "rf-stage"}>{children}</div>
      {shows && (
        <div className="rf-col">
          <div className="rf-col-in">
            <RecapNote recap={recap} />
          </div>
        </div>
      )}
    </div>
  );
}
