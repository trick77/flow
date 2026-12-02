import type { Project, ProjectColor } from "../api/types.gen";

export type BadgeColor = Exclude<ProjectColor, "auto">;

// The badge colours, in the generated enum's order without auto.
export const BADGE_COLORS: readonly BadgeColor[] = [
  "clay",
  "amber",
  "olive",
  "green",
  "teal",
  "blue",
  "purple",
  "rose",
];

// hash is a small stable string hash (FNV-1a, 32 bit).
function hash(s: string): number {
  let h = 0x811c9dc5;
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 0x01000193);
  }
  return h >>> 0;
}

// badgeColor is a project badge's colour: the one the owner picked, or on
// auto (or none sent) one derived from the id, not the name, so a rename
// keeps it. No project known: undefined, a grey badge.
export function badgeColor(
  project: Pick<Project, "id" | "color"> | undefined,
): BadgeColor | undefined {
  if (!project) return undefined;
  const picked = project.color;
  if (picked && picked !== "auto" && BADGE_COLORS.includes(picked)) {
    return picked;
  }
  return BADGE_COLORS[hash(project.id) % BADGE_COLORS.length];
}

// projectBadge is the two-letter mark shown for a project wherever it
// appears: the first two letters or digits of its name, uppercase. Separators
// and other signs are skipped ("my-app" → "MY", "3d-viewer" → "3D"); a
// one-letter name gives one letter. A name with no letter or digit at all
// falls back to its first two characters, so the badge is never empty while
// the name is not.
export function projectBadge(name: string): string {
  const chars = [...name.trim()];
  const alnum = chars.filter((c) => /[\p{L}\p{N}]/u.test(c));
  return (alnum.length > 0 ? alnum : chars)
    .slice(0, 2)
    .join("")
    .toLocaleUpperCase("en-CH");
}
