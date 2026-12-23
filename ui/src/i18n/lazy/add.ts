import i18n from "..";
import { spaced } from "../middot";
import type { resources } from "../resources";
import type { startResources } from "../start";

type All = (typeof resources)["en"];
export type LazyNamespace = Exclude<
  keyof All,
  keyof (typeof startResources)["en"]
>;

// addNamespace registers the texts of a namespace the app starts without. The
// modules beside this one call it when they load. Every page that renders such
// a namespace imports its module, so the texts stand before the page's first
// render; missing, t() would show raw keys.
export function addNamespace<N extends LazyNamespace>(ns: N, texts: All[N]) {
  i18n.addResourceBundle("en", ns, spaced(texts));
}
