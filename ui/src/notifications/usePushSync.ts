import { useEffect } from "react";

import { getPushConfig } from "../api";
import { pushSupport, syncPush } from "./pushDevice";

// usePushSync stores this browser's subscription again once per load, when
// it has push on and the server sends push. A browser without permission
// asks nothing.
export function usePushSync(): void {
  useEffect(() => {
    if (pushSupport() !== "supported") return;
    if (Notification.permission !== "granted") return;
    getPushConfig().then(
      (c) => {
        if (c.available) void syncPush(c.publicKey);
      },
      () => undefined,
    );
  }, []);
}
