import {
  createContext,
  memo,
  useContext,
  useEffect,
  useId,
  useState,
  type MouseEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";
import ReactMarkdown, { type Components, type Options } from "react-markdown";
import remarkGfm from "remark-gfm";

import { clear, show } from "../notify";
import { copyText } from "../pages/clipboard";
import { openPreview } from "../preview/openPreview";
import { SessionByShort, usePreviewSession } from "../preview/PreviewContext";
import { BARE_URL, parsePreviewUrl, trimUrl } from "../preview/previewLink";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { Icon } from "../shell/Icon";

// Link opens an address in a new tab. A preview host of the session, or of
// another listed one (a started session's report names its own), opens through openPreview instead, on a click and a middle click: signed
// in, landing on its path. A failed open says why in a notice. Outside
// a session (no PreviewProvider) every link is a plain one.
// A preview link sends a referrer (rel without noreferrer): a navigation the
// browser makes itself (the context menu's "Open in new tab", a copied
// address) then carries Flow's origin as Referer, which the preview host's
// site rule admits; with neither Origin nor Referer it refuses a cross-site
// navigation before looking at the cookie.
function Link({ href, children }: { href: string; children: ReactNode }) {
  const { t } = useTranslation("preview");
  const session = usePreviewSession();
  const byShort = useContext(SessionByShort);
  const link = session ? parsePreviewUrl(href) : null;
  const target =
    link === null
      ? undefined
      : link.short === session?.short
        ? session.sessionId
        : byShort?.(link.short);
  const open = (e: MouseEvent<HTMLAnchorElement>) => {
    if (!session || !link || target === undefined) return;
    e.preventDefault();
    // The shown session's opens share one notice slot: another open takes the
    // old failure down.
    const slot = `preview-open-${session.sessionId}`;
    clear(slot);
    void openPreview(target, link.port, link.to).then((r) => {
      if (r === "opened") return;
      show(slot, {
        title: t("actionFailed", { ns: "notify" }),
        body:
          r === "blocked"
            ? t("popupBlocked")
            : `${t("openFailed")} ${t(r, { ns: "errors" })}`,
        icon: "alert",
        error: true,
      });
    });
  };
  // The middle button: auxclick, not click.
  const onAuxClick = (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.button === 1) open(e);
  };
  return (
    <a
      href={href}
      target="_blank"
      rel={target ? "noopener" : "noopener noreferrer"}
      onClick={target ? open : undefined}
      onAuxClick={target ? onAuxClick : undefined}
    >
      {children}
    </a>
  );
}

const HTTP = /^https?:\/\//i;

// Inside a link's own text, which must not hold a second link.
const InLink = createContext(false);

// The id of the task list item around a checkbox, which names it.
const TaskItem = createContext<string | undefined>(undefined);

function WebLink({ href, children }: { href?: string; children?: ReactNode }) {
  const inLink = useContext(InLink);
  if (inLink || href === undefined || !HTTP.test(href)) return <>{children}</>;
  return (
    <InLink.Provider value={true}>
      <Link href={href}>{children}</Link>
    </InLink.Provider>
  );
}

function ListItem({
  className,
  children,
}: {
  className?: string;
  children?: ReactNode;
}) {
  const id = useId();
  if (className !== "task-list-item") return <li>{children}</li>;
  return (
    <TaskItem.Provider value={id}>
      <li id={id} className={className}>
        {children}
      </li>
    </TaskItem.Provider>
  );
}

function Checkbox({ checked }: { checked?: boolean }) {
  const item = useContext(TaskItem);
  return (
    <input
      type="checkbox"
      checked={checked ?? false}
      disabled
      readOnly
      aria-labelledby={item}
    />
  );
}

// CopyButton copies text, an icon alone: a check or an x says for a moment
// how it went, in its accessible name too. A code block's and a message's;
// a message's carries loom's glyphs (message).
export function CopyButton({
  text,
  label,
  message = false,
}: {
  text: string;
  label: string;
  message?: boolean;
}) {
  const { t } = useTranslation("timeline");
  const [copy, setCopy] = useState<"idle" | "copied" | "failed">("idle");
  useEffect(() => {
    if (copy === "idle") return;
    const id = setTimeout(() => setCopy("idle"), 1500);
    return () => clearTimeout(id);
  }, [copy]);
  const name =
    copy === "copied"
      ? t("codeCopied")
      : copy === "failed"
        ? t("codeCopyFailed")
        : label;
  return (
    <button
      type="button"
      className={`code-copy ${copy}`}
      aria-label={name}
      title={name}
      onClick={() =>
        void copyText(text).then((ok) => setCopy(ok ? "copied" : "failed"))
      }
    >
      <Icon
        key={copy}
        className={copy !== "idle" ? "swap" : undefined}
        name={
          copy === "failed"
            ? "x"
            : copy === "copied"
              ? message
                ? "msg-check"
                : "check"
              : message
                ? "msg-copy"
                : "copy"
        }
      />
    </button>
  );
}

// CodeBlock is a fenced block with its language and a copy button. The
// button copies the block's text alone, without the fence, and stays visible:
// a touch screen has no hover to reveal it.
function CodeBlock({ lang, code }: { lang: string; code: string }) {
  const { t } = useTranslation("timeline");
  return (
    <div className="code-wrap">
      <div className="code-bar">
        {lang !== "" && <span className="code-lang">{lang}</span>}
        <CopyButton text={code} label={t("codeCopyLabel")} />
      </div>
      <pre>
        <code>{code}</code>
      </pre>
    </div>
  );
}

const H5: Components["h3"] = ({ children }) => <h5>{children}</h5>;

const components: Components = {
  a: ({ href, children }) => <WebLink href={href}>{children}</WebLink>,
  // Never an <img>: the agent's text must not make the browser fetch an
  // address.
  img: ({ src, alt }) => {
    const address = typeof src === "string" && HTTP.test(src) ? src : undefined;
    return <WebLink href={address}>{alt || address}</WebLink>;
  },
  pre: ({ node }) => {
    const code = node?.children[0];
    if (code?.type !== "element") return null;
    const text = code.children
      .map((c) => (c.type === "text" ? c.value : ""))
      .join("");
    const names = code.properties.className;
    const lang = Array.isArray(names)
      ? String(names[0]).replace(/^language-/, "")
      : "";
    return <CodeBlock lang={lang} code={text.replace(/\n$/, "")} />;
  },
  table: ({ children }) => (
    <div className="tbl">
      <table>{children}</table>
    </div>
  ),
  li: ({ className, children }) => (
    <ListItem className={className}>{children}</ListItem>
  ),
  input: ({ checked }) => <Checkbox checked={checked} />,
  // The page's own headings stand above the text's.
  h1: ({ children }) => <h3>{children}</h3>,
  // The footnotes' generated heading is no text of the agent's.
  h2: ({ id, children }) =>
    id === "footnote-label" ? null : <h4>{children}</h4>,
  h3: H5,
  h4: H5,
  h5: H5,
  h6: H5,
};

type Plugin = Extract<
  NonNullable<Options["remarkPlugins"]>[number],
  (...args: never[]) => unknown
>;

// What the plugin below reads of a parsed node.
interface Node {
  type: string;
  value?: string;
  url?: string;
  alt?: string | null;
  children?: Node[];
  position?: { start: { offset?: number } };
}

// Deeper than any text meant to be read. React and the browser walk the
// tree recursively: a far deeper one runs out of stack.
const MAX_DEPTH = 100;

const textNode = (value: string): Node => ({ type: "text", value });

function plainText(n: Node): string {
  if (n.type === "image") return n.alt || (n.url ?? "");
  return n.value ?? n.children?.map(plainText).join("") ?? "";
}

// bareLinks ends a bare address where findUrls does; what the parser took
// along stays text, in which another address is a link of its own.
function bareLinks(link: Node): Node[] {
  const raw = plainText(link);
  if (raw.search(BARE_URL) !== 0) return [link];
  const out: Node[] = [];
  let last = 0;
  for (const m of raw.matchAll(BARE_URL)) {
    const url = trimUrl(m[0]);
    if (url.length <= "https://".length) continue;
    if (m.index > last) out.push(textNode(raw.slice(last, m.index)));
    out.push({ type: "link", url, children: [textNode(url)] });
    last = m.index + url.length;
  }
  if (last < raw.length) out.push(textNode(raw.slice(last)));
  return out;
}

// target shows a link or an image that leads nowhere in the browser (a file
// of the sandbox) as its text and what it names.
function target(n: Node): Node[] {
  const url = n.url ?? "";
  const text = plainText(n);
  const image = n.type === "image";
  const label = image ? (n.alt ? [textNode(n.alt)] : []) : (n.children ?? []);
  if (url === "" || text === url || `mailto:${text}` === url) {
    return label.length > 0 ? label : [textNode(url)];
  }
  if (text === "") return [textNode(url)];
  return [...label, textNode(` (${url})`)];
}

function rewrite(parent: Node, source: string, depth: number): void {
  if (depth > MAX_DEPTH) throw new Error("Markdown nested too deeply");
  parent.children = parent.children?.flatMap((n) => {
    rewrite(n, source, depth + 1);
    if (n.type !== "link" && n.type !== "image") return [n];
    if (!HTTP.test(n.url ?? "")) return target(n);
    if (n.type === "image") return [n];
    // A bare address has no bracket of its own; one found after parsing
    // has no position.
    const at = n.position?.start.offset;
    const bare = at === undefined || !"[<".includes(source.charAt(at));
    return bare ? bareLinks(n) : [n];
  });
}

// agentText reads Markdown as agents mean it. Off: HTML (tags are text, the
// Markdown between them is not), reference definitions ("[WARN]: failed"
// would vanish) and underlined headings (a list's first "-" would flash its
// intro as a heading while it streams).
const agentText: Plugin = function () {
  const data = this.data() as { micromarkExtensions?: unknown[] };
  (data.micromarkExtensions ??= []).push({
    disable: {
      null: ["setextUnderline", "htmlFlow", "htmlText", "definition"],
    },
  });
  return (tree: Node, file: { toString(): string }) =>
    rewrite(tree, file.toString(), 0);
};

// A single tilde is no strikethrough: "~4 min, ~5 min".
const plugins: Options["remarkPlugins"] = [
  [remarkGfm, { singleTilde: false }],
  agentText,
];

// A footnote has no way back: its "#" links are text.
const rehypeOptions: Options["remarkRehypeOptions"] = {
  footnoteBackContent: () => "",
};

// Markdown renders an agent's text, half-written text too; one it cannot
// render (nested too deeply) shows as written. Raw HTML in it is literal
// text. Memoized: an unchanged message is not parsed again.
export const Markdown = memo(function Markdown({ text }: { text: string }) {
  return (
    <ErrorBoundary
      label="Markdown"
      resetKey={text}
      fallback={() => <div className="md-plain">{text}</div>}
    >
      <ReactMarkdown
        remarkPlugins={plugins}
        remarkRehypeOptions={rehypeOptions}
        components={components}
      >
        {text}
      </ReactMarkdown>
    </ErrorBoundary>
  );
});
