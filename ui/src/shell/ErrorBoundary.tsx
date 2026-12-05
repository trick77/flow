import { Component, type ErrorInfo, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import i18n from "../i18n";
import { MenuButton } from "./drawer";

// Fallback stands in for a part that failed to render: what failed and a
// button that renders it again.
export function Fallback({
  label,
  onRetry,
}: {
  label: string;
  onRetry: () => void;
}) {
  const { t } = useTranslation("shell");
  return (
    <div className="rp-empty" role="alert">
      <p>{label}</p>
      <button type="button" className="btn sm" onClick={onRetry}>
        {t("tryAgain")}
      </button>
    </div>
  );
}

interface Props {
  children: ReactNode;
  // label says what could not be shown (logged with the error).
  label: string;
  // A changed resetKey clears the error: the part is tried again.
  resetKey?: unknown;
  // fallback replaces the plain Fallback; retry renders the part again.
  fallback?: (retry: () => void) => ReactNode;
}

interface State {
  error: boolean;
  resetKey?: unknown;
}

// ErrorBoundary keeps a render error in one part from unmounting the whole
// app: that part shows its fallback, the rest stays.
export class ErrorBoundary extends Component<Props, State> {
  state: State = { error: false, resetKey: this.props.resetKey };

  static getDerivedStateFromError(): Partial<State> {
    return { error: true };
  }

  static getDerivedStateFromProps(
    props: Props,
    state: State,
  ): Partial<State> | null {
    if (Object.is(props.resetKey, state.resetKey)) return null;
    return { error: false, resetKey: props.resetKey };
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error(this.props.label, error, info.componentStack);
  }

  retry = () => this.setState({ error: false });

  render() {
    if (!this.state.error) return this.props.children;
    if (this.props.fallback) return this.props.fallback(this.retry);
    return <Fallback label={this.props.label} onRetry={this.retry} />;
  }
}

// ViewBoundary guards one view of the centre. Its fallback is a view too:
// a header with the menu button (the only way to the drawer on narrow
// screens) and the nav, then extra (what must stay usable, an archive
// confirm), then what failed.
export function ViewBoundary({
  children,
  nav,
  name,
  hidden,
  resetKey,
  extra,
}: {
  children: ReactNode;
  nav?: ReactNode;
  // name labels the view's section.
  name?: string;
  hidden?: boolean;
  resetKey?: unknown;
  extra?: ReactNode;
}) {
  const { t } = useTranslation("shell");
  return (
    <ErrorBoundary
      label={t("viewBroken")}
      resetKey={resetKey}
      fallback={(retry) => (
        <section className="view" aria-label={name} hidden={hidden}>
          <header className="hdr">
            <MenuButton />
            <span className="hdr-spacer" />
            {nav}
          </header>
          {extra}
          <Fallback label={t("viewBroken")} onRetry={retry} />
        </section>
      )}
    >
      {children}
    </ErrorBoundary>
  );
}

// RootBoundary is the last resort around the app: a reload is all that is
// left. It reads its strings from the i18n instance, not a hook: the
// resources are bundled and set up when ../i18n is imported, so they are
// there even when React's tree is not.
export function RootBoundary({ children }: { children: ReactNode }) {
  return (
    <ErrorBoundary
      label="app"
      fallback={() => (
        <div className="rp-empty" role="alert">
          <p>{i18n.t("appBroken", { ns: "shell" })}</p>
          <button
            type="button"
            className="btn sm"
            onClick={() => window.location.reload()}
          >
            {i18n.t("reload", { ns: "shell" })}
          </button>
        </div>
      )}
    >
      {children}
    </ErrorBoundary>
  );
}
