import { useTranslation } from "react-i18next";

import { Icon, type IconName } from "./Icon";

export type Kind = "spec" | "build" | "review";

const ICON: Record<Kind, IconName> = {
  spec: "sheet",
  build: "hammer",
  review: "search",
};

const HINT = {
  spec: "specSession",
  build: "buildSession",
  review: "reviewSession",
} as const satisfies Record<Kind, string>;

// KindIcon goes before a title and says what the session or unit does: a
// sheet plans (a spec session), a hammer builds (a session another one
// started, a unit run as a subagent), a lens checks (a review session).
export function KindIcon({ kind }: { kind: Kind }) {
  const { t } = useTranslation("common");
  return (
    <span
      className={`k-ico ${kind}`}
      role="img"
      aria-label={t(kind)}
      title={t(HINT[kind])}
    >
      <Icon name={ICON[kind]} />
    </span>
  );
}
