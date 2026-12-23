import type { ReactNode } from "react";

// Line icons on a 24-unit grid, stroked in the current color (.i in
// index.css). Decorative: the control around one carries the label.
const paths = {
  branch: (
    <>
      <circle cx="6.5" cy="5.5" r="2.2" />
      <circle cx="6.5" cy="18.5" r="2.2" />
      <circle cx="17.5" cy="7" r="2.2" />
      <path d="M6.5 7.7v8.6M17.5 9.2c0 4.2-3.6 4.6-9.4 7.6" />
    </>
  ),
  eye: (
    <>
      <path d="M2.5 12s3.5-6.5 9.5-6.5S21.5 12 21.5 12s-3.5 6.5-9.5 6.5S2.5 12 2.5 12z" />
      <circle cx="12" cy="12" r="2.5" />
    </>
  ),
  edit: (
    <>
      <path d="M4.5 19.5h4l10-10-4-4-10 10z" />
      <path d="M13 7l4 4" />
    </>
  ),
  file: (
    <>
      <path d="M6.5 3.5h7L18 8v12.5H6.5z" />
      <path d="M13.5 3.5V8H18" />
    </>
  ),
  search: (
    <>
      <circle cx="11" cy="11" r="6.5" />
      <path d="M20 20l-4.3-4.3" />
    </>
  ),
  run: <path d="M5 7.5l4.5 4.5L5 16.5M12 17h7" />,
  external: (
    <path d="M14 4h6v6M20 4l-8.5 8.5M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5" />
  ),
  list: (
    <path d="M9 6.5h11M9 12h11M9 17.5h11M4.5 6.5h.01M4.5 12h.01M4.5 17.5h.01" />
  ),
  person: (
    <>
      <circle cx="12" cy="7.5" r="4" />
      <path d="M3.9 21.3c.6-4.5 3.9-6.9 8.1-6.9s7.5 2.4 8.1 6.9" />
    </>
  ),
  agent: (
    <>
      <rect x="5" y="7" width="14" height="11" rx="3" />
      <path d="M12 4v3M9.5 12h.01M14.5 12h.01" />
    </>
  ),
  plug: <path d="M9 3v5M15 3v5M6.5 8h11v3a5.5 5.5 0 0 1-11 0zM12 16.5V21" />,
  help: (
    <>
      <circle cx="12" cy="12" r="8.5" />
      <path d="M9.7 9.6a2.4 2.4 0 1 1 3.3 2.2c-.7.3-1 .8-1 1.6M12 16.6h.01" />
    </>
  ),
  map: (
    <>
      <path d="M9 4.5l-5.5 2v13l5.5-2 6 2 5.5-2v-13l-5.5 2z" />
      <path d="M9 4.5v13M15 6.5v13" />
    </>
  ),
  box: (
    <>
      <path d="M12 3l8 4.5v9L12 21l-8-4.5v-9z" />
      <path d="M4 7.5l8 4.5 8-4.5M12 12v9" />
    </>
  ),
  shield: <path d="M12 3l7 3v5.5c0 4.5-3 7.5-7 9.5-4-2-7-5-7-9.5V6z" />,
  clock: (
    <>
      <circle cx="12" cy="12" r="8.5" />
      <path d="M12 7.5V12l3 2" />
    </>
  ),
  usage: <path d="M6.5 19v-7M12 19V5M17.5 19v-4.5" />,
  system: (
    <>
      <path d="M4.5 16a7.5 7.5 0 1 1 15 0" />
      <path d="M12 16l3.5-4.5" />
    </>
  ),
  info: (
    <>
      <circle cx="12" cy="12" r="8.5" />
      <path d="M12 11v5.5M12 7.8h.01" />
    </>
  ),
  alert: (
    <>
      <circle cx="12" cy="12" r="8.5" />
      <path d="M12 7.5v5.5M12 16.2h.01" />
    </>
  ),
  check: <path d="M5 12.5l4.5 4.5L19 7.5" />,
  // The Flow chat's speech bubble.
  chat: (
    <path d="M6 4.5h12A2.5 2.5 0 0 1 20.5 7v7.5A2.5 2.5 0 0 1 18 17h-6.5l-4.5 3.5V17H6a2.5 2.5 0 0 1-2.5-2.5V7A2.5 2.5 0 0 1 6 4.5z" />
  ),
  copy: (
    <>
      <rect x="8.5" y="8.5" width="12" height="12" rx="2.5" />
      <path d="M15.5 8.5V6a2.5 2.5 0 0 0-2.5-2.5H6A2.5 2.5 0 0 0 3.5 6v7A2.5 2.5 0 0 0 6 15.5h2.5" />
    </>
  ),
  image: (
    <>
      <rect x="3.5" y="4.5" width="17" height="15" rx="2.5" />
      <circle cx="9" cy="9.5" r="1.6" />
      <path d="M3.5 17l5-5 4 4 2.5-2.5 5.5 5.5" />
    </>
  ),
  x: <path d="M6.5 6.5l11 11M17.5 6.5l-11 11" />,
  terminal: (
    <>
      <rect x="3" y="4.5" width="18" height="15" rx="2.5" />
      <path d="M7.5 9.5l3 2.5-3 2.5M13 15h4" />
    </>
  ),
  arrowUp: <path d="M12 19V5M6.5 10.5L12 5l5.5 5.5" />,
  arrowDown: <path d="M12 5v14M6.5 13.5L12 19l5.5-5.5" />,
  stop: <rect x="5" y="5" width="14" height="14" rx="2.5" />,
  signout: (
    <path d="M14.5 4H18a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-3.5M10 16l-4-4 4-4M6 12h10" />
  ),
  folder: (
    <path d="M3.5 7.5a2 2 0 0 1 2-2h4l2 2.2h7a2 2 0 0 1 2 2v8.3a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2z" />
  ),
  sliders: (
    <>
      <path d="M4 7h9M17 7h3M4 17h3M11 17h9" />
      <circle cx="15" cy="7" r="2" />
      <circle cx="9" cy="17" r="2" />
    </>
  ),
  back: <path d="M14.5 6l-6 6 6 6" />,
  chevDown: <path d="M6.5 9.5l5.5 5.5 5.5-5.5" />,
  chevRight: <path d="M9.5 6.5l5.5 5.5-5.5 5.5" />,
  chevUpDown: <path d="M7 9.5l5-5 5 5M7 14.5l5 5 5-5" />,
  pin: <path d="M9 4h6l-1 6 3 3.5H7l3-3.5-1-6zM12 13.5V20" />,
  plus: <path d="M12 5v14M5 12h14" />,
  key: (
    <>
      <circle cx="8" cy="15" r="4" />
      <path d="M11 12l8.5-8.5M16 7l2.5 2.5" />
    </>
  ),
  repo: (
    <path d="M5.5 18.5V5a2 2 0 0 1 2-2h11v15h-11a2 2 0 0 0-2 2 2 2 0 0 0 2 2h11" />
  ),
  lock: (
    <>
      <rect x="5.5" y="10.5" width="13" height="9.5" rx="2" />
      <path d="M8.5 10.5V8a3.5 3.5 0 0 1 7 0v2.5" />
    </>
  ),
  reload: (
    <>
      <path d="M19.5 12a7.5 7.5 0 1 1-2.2-5.3" />
      <path d="M19.5 4.5v4.5H15" />
    </>
  ),
  repeat: (
    <path d="M4.5 10.5a7.5 7.5 0 0 1 12.9-4.65l2.1 2.1M19.5 3.6v4.35h-4.35M19.5 13.5a7.5 7.5 0 0 1-12.9 4.65l-2.1-2.1M4.5 20.4v-4.35h4.35" />
  ),
  archive: (
    <>
      <rect x="3.5" y="4.5" width="17" height="4" rx="1" />
      <path d="M5 8.5v10a1.5 1.5 0 0 0 1.5 1.5h11a1.5 1.5 0 0 0 1.5-1.5v-10M10 12.5h4" />
    </>
  ),
  trash: (
    <path d="M4.5 7h15M9.5 7V4.5h5V7M6.5 7l1 12.5h9l1-12.5M10.5 10.5v6M13.5 10.5v6" />
  ),
  sidebar: (
    <>
      <rect x="3" y="4" width="18" height="16" rx="3" />
      <path d="M9.5 4v16" />
    </>
  ),
  panelRight: (
    <>
      <rect x="3" y="4" width="18" height="16" rx="3" />
      <path d="M14.5 4v16" />
    </>
  ),
  menu: <path d="M4 7h16M4 12h16M4 17h16" />,
  more: (
    <>
      <circle cx="5.5" cy="12" r="1" />
      <circle cx="12" cy="12" r="1" />
      <circle cx="18.5" cy="12" r="1" />
    </>
  ),
  // Work that goes on in the background: an open ring around a dot, spun.
  background: (
    <>
      <path d="M12 4a8 8 0 1 1-8 8" />
      <circle cx="12" cy="12" r="2.2" />
    </>
  ),
  moreVertical: (
    <>
      <circle cx="12" cy="5.5" r="1" />
      <circle cx="12" cy="12" r="1" />
      <circle cx="12" cy="18.5" r="1" />
    </>
  ),
  stack: (
    <>
      <path d="M12 4l8 4-8 4-8-4z" />
      <path d="M4 12l8 4 8-4M4 16l8 4 8-4" />
    </>
  ),
  // A project's ideas.
  bulb: (
    <>
      <path d="M9.5 17.5v-1.6c0-.9-.5-1.6-1.2-2.2a6 6 0 1 1 7.4 0c-.7.6-1.2 1.3-1.2 2.2v1.6" />
      <path d="M9.5 17.5h5M10.5 20.5h3" />
    </>
  ),
  // A spec session.
  sheet: (
    <>
      <path d="M6 2.7h7.8L18 6.9v14.4H6z" />
      <path d="M13.5 3v4.5H18M9 12h6M9 15.9h6" />
    </>
  ),
  // A session an orchestrated build started.
  hammer: (
    <>
      <path d="M12.3 3.3l8.4 8.4-3 3-8.4-8.4z" />
      <path d="M12.6 9.6l-8.7 8.7a1.5 1.5 0 0 0 0 2.1l.3.3a1.5 1.5 0 0 0 2.1 0L15 12" />
    </>
  ),
} satisfies Record<string, ReactNode>;

// Filled glyphs on the same grid, for a message's copy and read aloud: the
// outlines of loom's icon font, so both apps show the same row.
const glyphs = {
  "msg-copy":
    "M5.4 3.53H15Q15.53 3.53 15.95 3.78Q16.37 4.03 16.62 4.45Q16.87 4.87 16.87 5.4V15Q16.87 15.53 16.62 15.95Q16.37 16.37 15.95 16.62Q15.53 16.87 15 16.87H5.4Q4.87 16.87 4.45 16.62Q4.03 16.37 3.78 15.95Q3.53 15.53 3.53 15V5.4Q3.53 4.87 3.78 4.45Q4.03 4.03 4.45 3.78Q4.87 3.53 5.4 3.53ZM5.4 4.87Q5.18 4.87 5.03 5.03Q4.87 5.18 4.87 5.4V15Q4.87 15.22 5.03 15.37Q5.18 15.53 5.4 15.53H15Q15.22 15.53 15.37 15.37Q15.53 15.22 15.53 15V5.4Q15.53 5.18 15.37 5.03Q15.22 4.87 15 4.87ZM16.2 8.47V7.13H18.6Q19.13 7.13 19.55 7.38Q19.97 7.63 20.22 8.05Q20.47 8.47 20.47 9V18.6Q20.47 19.13 20.22 19.55Q19.97 19.97 19.55 20.22Q19.13 20.47 18.6 20.47H9Q8.47 20.47 8.05 20.22Q7.63 19.97 7.38 19.55Q7.13 19.13 7.13 18.6V16.2H8.47V18.6Q8.47 18.82 8.63 18.97Q8.78 19.13 9 19.13H18.6Q18.82 19.13 18.97 18.97Q19.13 18.82 19.13 18.6V9Q19.13 8.78 18.97 8.63Q18.82 8.47 18.6 8.47Z",
  "msg-check":
    "M4.03 11.88Q3.82 11.69 3.82 11.4Q3.82 11.11 4.03 10.92Q4.22 10.73 4.5 10.73Q4.78 10.73 4.97 10.92L9.6 15.55L19.32 5.83Q19.51 5.62 19.8 5.62Q20.09 5.62 20.28 5.83Q20.47 6.02 20.47 6.3Q20.47 6.58 20.28 6.77L10.08 16.97Q9.89 17.18 9.6 17.18Q9.31 17.18 9.12 16.97Z",
  "msg-volume":
    "M19.37 8.11Q19.22 7.87 19.31 7.61Q19.39 7.34 19.66 7.2Q19.9 7.08 20.16 7.16Q20.42 7.25 20.57 7.49Q21.1 8.5 21.38 9.64Q21.67 10.78 21.67 12Q21.67 13.22 21.38 14.36Q21.1 15.5 20.57 16.51Q20.42 16.75 20.16 16.84Q19.9 16.92 19.66 16.8Q19.39 16.66 19.31 16.39Q19.22 16.13 19.37 15.89Q19.82 15.02 20.08 14.04Q20.33 13.06 20.33 12Q20.33 10.94 20.08 9.96Q19.82 8.98 19.37 8.11ZM17.4 14.78Q17.28 15.02 17 15.12Q16.73 15.22 16.49 15.07Q16.25 14.95 16.16 14.69Q16.08 14.42 16.2 14.16L16.46 13.58Q17.02 12 16.46 10.42L16.2 9.84Q16.08 9.58 16.16 9.31Q16.25 9.05 16.49 8.93Q16.73 8.81 17 8.89Q17.28 8.98 17.4 9.22L17.74 9.98Q18.07 10.94 18.07 12Q18.07 13.06 17.74 14.02ZM4.2 7.13H6.17Q6.36 7.13 6.5 7.01L11.81 2.66Q12.1 2.45 12.44 2.41Q12.79 2.38 13.13 2.52Q13.46 2.66 13.66 2.98L13.82 3.29L13.87 3.48V20.33Q13.87 20.71 13.68 21.01Q13.49 21.31 13.16 21.48Q12.84 21.65 12.48 21.6L12.12 21.53L11.95 21.43L6.5 16.99Q6.36 16.87 6.17 16.87H4.2Q3.67 16.87 3.25 16.62Q2.83 16.37 2.58 15.95Q2.33 15.53 2.33 15V9Q2.33 8.47 2.58 8.05Q2.83 7.63 3.25 7.38Q3.67 7.13 4.2 7.13ZM4.2 8.47Q3.98 8.47 3.83 8.63Q3.67 8.78 3.67 9V15Q3.67 15.22 3.83 15.37Q3.98 15.53 4.2 15.53H6.17Q6.84 15.53 7.37 15.96L12.65 20.28L12.6 20.26L12.55 20.28L12.53 20.33V3.67L12.55 3.72L12.6 3.74L12.65 3.72L7.37 8.04Q6.84 8.47 6.17 8.47Z",
} satisfies Record<string, string>;

export type IconName = keyof typeof paths | keyof typeof glyphs;

export function Icon({
  name,
  className,
}: {
  name: IconName;
  className?: string;
}) {
  const glyph = name in glyphs ? glyphs[name as keyof typeof glyphs] : null;
  const cls = glyph !== null ? "i glyph" : "i";
  return (
    <svg
      className={className ? `${cls} ${className}` : cls}
      viewBox="0 0 24 24"
      aria-hidden="true"
      focusable="false"
    >
      {glyph !== null ? <path d={glyph} /> : paths[name as keyof typeof paths]}
    </svg>
  );
}
