import {
  createContext,
  lazy,
  Suspense,
  useCallback,
  useContext,
  useState,
  type ComponentType,
  type ReactElement,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";

import { MenuButton } from "./shell/drawer";

// The loaders of the chunks preloadChunks has not tried yet.
const waiting: (() => Promise<unknown>)[] = [];
let preloading = Promise.resolve();

async function drain() {
  for (let load = waiting.shift(); load; load = waiting.shift()) {
    // Forgotten: rendering the part tries its import again.
    await load().catch(() => {});
  }
}

// preloadChunks loads every part registered with lazyPart or lazyPage, one
// after another, each once; it settles when all were tried.
export function preloadChunks(): Promise<void> {
  preloading = preloading.then(drain);
  return preloading;
}

// now is a thenable that answers within the call, which no Promise does: a
// part already loaded renders at once, without a frame of its fallback.
function now<T>(value: T): Promise<T> {
  return {
    then: (done: (value: T) => void) => done(value),
  } as unknown as Promise<T>;
}

// What imports the part around again.
const Retry = createContext<() => void>(() => {});

// useRetry is for a part's Failed: it imports the part again.
export function useRetry(): () => void {
  return useContext(Retry);
}

// lazyPart is a component as its own chunk, fallback stands in while it loads.
// A chunk that cannot be loaded resolves to Failed, which gets the part's
// props. React.lazy keeps its answer for good, so every attempt is a lazy of
// its own: one per mount, one more per retry.
export function lazyPart<P extends object>(
  load: () => Promise<ComponentType<P>>,
  Failed: ComponentType<P>,
  fallback: ReactNode = null,
): ComponentType<P> {
  let loaded: ComponentType<P> | undefined;
  const get = () => load().then((part) => (loaded = part));
  waiting.push(() => (loaded ? Promise.resolve() : get()));
  const attempt = () =>
    lazy(() => {
      if (loaded) return now({ default: loaded });
      return get()
        .catch((err: unknown) => {
          console.error("chunk not loaded", err);
          return Failed;
        })
        .then((part) => ({ default: part }));
    });
  return function Part(props: P) {
    // The Suspense is in here: React drops the state of a component that
    // suspends before its first commit, and each render would load anew.
    const [Attempt, setAttempt] = useState(attempt);
    const retry = useCallback(() => setAttempt(attempt()), []);
    return (
      <Retry.Provider value={retry}>
        <Suspense fallback={fallback}>
          <Attempt {...props} />
        </Suspense>
      </Retry.Provider>
    );
  };
}

// lazyPage is a page of the centre as its own chunk.
export function lazyPage<P extends object>(
  load: () => Promise<ComponentType<P>>,
): ComponentType<P> {
  return lazyPart<P>(load, PageFailed, <PageLoading />);
}

// LoadFailed stands in for a part whose chunk did not load. A short network
// failure is over with another try; a chunk a deploy removed only comes with a
// reload, which brings the new build.
export function LoadFailed(): ReactElement {
  const { t } = useTranslation("shell");
  const retry = useRetry();
  return (
    <div className="rp-empty" role="alert">
      <p>{t("viewBroken")}</p>
      <button type="button" className="btn sm" onClick={retry}>
        {t("tryAgain")}
      </button>{" "}
      <button
        type="button"
        className="btn sm"
        onClick={() => window.location.reload()}
      >
        {t("reload")}
      </button>
    </div>
  );
}

// PageLoading is the view while a page's chunk loads: its header holds the
// menu button, the only way to the drawer on narrow screens.
function PageLoading(): ReactElement {
  return (
    <section className="view">
      <header className="hdr">
        <MenuButton />
      </header>
    </section>
  );
}

function PageFailed() {
  return (
    <section className="view">
      <header className="hdr">
        <MenuButton />
      </header>
      <LoadFailed />
    </section>
  );
}
