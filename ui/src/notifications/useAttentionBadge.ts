import { useEffect, useMemo } from "react";
import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";
import { orderRows, rowSection, sectionOf } from "../sidebar/group";

// The app icon the badge is drawn on.
export const ICON = "/icon.svg";
const SIZE = 64;

// attentionCount: the sidebar's rows off the shelf (orderRows), pinned ones
// too, that wait for the owner as Needs you sorts them (rowSection: a child
// that asks, a steered course that waits) or that ended unseen (an open
// revision's end too), and those whose main session finished or failed
// unseen while a child works. A shelved row is left out: the server takes a
// session that asks or ended unseen off the shelf, so only a waiting course
// can stand there, set aside by the owner or the server's idle rule.
export function attentionCount(sessions: readonly SessionSummary[]): number {
  return orderRows(sessions).filter((r) => {
    const section = rowSection(r);
    return (
      section === "needs" ||
      section === "done" ||
      sectionOf(r.session) === "done"
    );
  }).length;
}

function badgeLabel(count: number): string {
  return count > 9 ? "9+" : String(count);
}

// drawBadge paints the icon with a red dot carrying label in its top right
// corner, as a PNG data URL: a raster renders as a favicon in every browser
// (Safari ignores SVG favicons). null without a 2D canvas.
function drawBadge(icon: CanvasImageSource, label: string): string | null {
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

// useAttentionBadge shows how much wants attention in the tab: the sessions
// (attentionCount) and the open network questions (asks), one each. The
// title reads "(3) <session or page> · Flow" (no label: "(3) Flow") and the
// favicon carries a red dot with the number. At zero the title has no number
// and the favicon is as the page shipped it; unmounted, both are.
export function useAttentionBadge(
  sessions: readonly SessionSummary[],
  asks = 0,
  label?: string,
): number {
  const { t } = useTranslation("common");
  const waiting = useMemo(() => attentionCount(sessions), [sessions]);
  const count = waiting + asks;
  const name = t("appName");

  useEffect(() => {
    const base = label ? t("tabTitle", { label, app: name }) : name;
    document.title = count > 0 ? `(${count}) ${base}` : base;
  }, [count, label, name, t]);

  // Its own effect: a reset on every change would run before the address
  // effect's push and leave the entry just left under the app's bare name.
  useEffect(
    () => () => {
      document.title = name;
    },
    [name],
  );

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
