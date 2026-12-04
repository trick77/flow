import { useEffect, useMemo } from "react";
import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";
import { sectionOf } from "../sidebar/group";

// The app icon the badge is drawn on.
export const ICON = "/icon.svg";
const SIZE = 64;

// attentionCount: sessions waiting for the owner (Needs you) and those that
// finished or failed unseen.
export function attentionCount(
  sessions: readonly Pick<SessionSummary, "status" | "unseen">[],
): number {
  return sessions.filter((s) => {
    const section = sectionOf(s);
    return section === "needs" || section === "done";
  }).length;
}

export function badgeLabel(count: number): string {
  return count > 9 ? "9+" : String(count);
}

// drawBadge paints the icon with a red dot carrying label in its top right
// corner, as a PNG data URL: a raster renders as a favicon in every browser
// (Safari ignores SVG favicons). null without a 2D canvas.
export function drawBadge(
  icon: CanvasImageSource,
  label: string,
): string | null {
  const canvas = document.createElement("canvas");
  canvas.width = SIZE;
  canvas.height = SIZE;
  const ctx = canvas.getContext("2d");
  if (!ctx) return null;
  ctx.drawImage(icon, 0, 0, SIZE, SIZE);
  const wide = label.length > 1;
  const r = wide ? 20 : 18;
  const cx = SIZE - r - 2;
  const cy = r + 2;
  ctx.beginPath();
  ctx.arc(cx, cy, r, 0, 2 * Math.PI);
  ctx.fillStyle = "#e5484d";
  ctx.fill();
  // A ring in the page colour parts the red dot from the orange chip.
  ctx.lineWidth = 4;
  ctx.strokeStyle = "#1f1f1e";
  ctx.stroke();
  ctx.fillStyle = "#ffffff";
  ctx.font = `700 ${wide ? 24 : 30}px system-ui, sans-serif`;
  ctx.textAlign = "center";
  ctx.textBaseline = "middle";
  ctx.fillText(label, cx, cy + 2);
  return canvas.toDataURL("image/png");
}

// useAttentionBadge shows how many sessions want attention in the tab: the
// title reads "(3) Flow" and the favicon carries a red dot with the number.
// At zero, and when unmounted, both are as the page shipped them.
export function useAttentionBadge(
  sessions: readonly Pick<SessionSummary, "status" | "unseen">[],
): number {
  const { t } = useTranslation("common");
  const count = useMemo(() => attentionCount(sessions), [sessions]);
  const name = t("appName");

  useEffect(() => {
    document.title = count > 0 ? `(${count}) ${name}` : name;
    return () => {
      document.title = name;
    };
  }, [count, name]);

  useEffect(() => {
    if (count === 0) return;
    const link = document.querySelector<HTMLLinkElement>('link[rel="icon"]');
    if (!link) return;
    const href = link.getAttribute("href");
    const type = link.getAttribute("type");
    let live = true;
    const img = new Image();
    img.onload = () => {
      if (!live) return;
      const url = drawBadge(img, badgeLabel(count));
      if (url === null) return;
      link.setAttribute("type", "image/png");
      link.setAttribute("href", url);
    };
    img.src = ICON;
    return () => {
      live = false;
      if (type === null) link.removeAttribute("type");
      else link.setAttribute("type", type);
      link.setAttribute("href", href ?? ICON);
    };
  }, [count]);

  return count;
}
