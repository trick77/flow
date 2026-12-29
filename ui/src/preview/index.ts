// Previews: the session header's Preview button and its list; every preview
// opens in a new browser tab through a one-use ticket, the session's images
// in a viewer over the page. Strings: preview
// namespace. Owner: preview area (docs/ownership.md).
export {
  PreviewAskNotice,
  PreviewButton,
  PreviewPopup,
  useLonePreview,
  usePreviewTargets,
  type LonePreview,
  type PreviewFile,
  type PreviewGroup,
  type PreviewTargets,
} from "./PreviewButton";
export { fullName, ImageTile, type ViewerImage } from "./ImageViewer";
export { previewSlot, useOpenPreview } from "./useOpenPreview";
export {
  PreviewProvider,
  SessionByShort,
  portStatus,
  previewsOn,
  readsOf,
  usePreviewSession,
  type PortStatus,
  type PreviewAsk,
  type PreviewNotice,
  type PreviewSession,
} from "./PreviewContext";
export {
  fileLabel,
  findUrls,
  parseLabel,
  parsePreviewLink,
  shortId,
  trimUrl,
  type PreviewLink,
} from "./previewLink";
