import {
  createContext,
  memo,
  useContext,
  useEffect,
  useId,
  useMemo,
  useState,
  type MouseEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";
import ReactMarkdown, { type Components, type Options } from "react-markdown";
import remarkGfm from "remark-gfm";

import { copyText } from "../pages/clipboard";
import { openPreview } from "../preview/openPreview";
import { SessionByShort, usePreviewSession } from "../preview/PreviewContext";
import { BARE_URL, parsePreviewUrl, trimUrl } from "../preview/previewLink";
import { useOpenPreview } from "../preview/useOpenPreview";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { Icon } from "../shell/Icon";
import { markCriteria, type CriteriaNode } from "./criteria";
import { markChanges } from "./planChanges";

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
  const session = usePreviewSession();
  const { follow } = useOpenPreview(session?.sessionId ?? "");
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
    // Told in the shown session's slot, whichever session's it opens.
    void follow(openPreview(target, link.port, link.to));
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

// LinkedText is plain text with its bare addresses as links (Link).
export function LinkedText({ text }: { text: string }) {
  const out: ReactNode[] = [];
  let last = 0;
  for (const m of text.matchAll(BARE_URL)) {
    const url = trimUrl(m[0]);
    if (url.length <= "https://".length) continue;
    out.push(
      text.slice(last, m.index),
      <Link key={m.index} href={url}>
        {url}
      </Link>,
    );
    last = m.index + url.length;
  }
  return (
    <>
      {out}
      {text.slice(last)}
    </>
  );
}

const HTTP = /^https?:\/\//i;

// MarkdownExtras lets a caller take over an inline code span or an image:
// the first that returns something wins, undefined falls through to the
// usual rendering. Consulted by Markdown's code (inline only) and img; a
// picture a caller renders itself is kept past the rewrite below for its img
// to see. No provider (the timeline's own): everything renders as always.
export interface MarkdownExtras {
  inlineCode?: (text: string) => ReactNode | undefined;
  image?: (src: string, alt: string) => ReactNode | undefined;
}

export const MarkdownExtras = createContext<MarkdownExtras | undefined>(
  undefined,
);

type ImageHook = (src: string, alt: string) => ReactNode | undefined;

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
  if (!className?.split(" ").includes("task-list-item")) {
    return <li className={className}>{children}</li>;
  }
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
// how it went, in its accessible name too. A code block's, a message's and a
// plan's; a message's carries loom's glyphs (message), a header's takes the
// header's button look (className).
export function CopyButton({
  text,
  label,
  message = false,
  className = "code-copy",
}: {
  text: string;
  label: string;
  message?: boolean;
  className?: string;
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
      className={`${className} ${copy}`}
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

// InlineCode is an inline code span: a caller's take on its text first, else
// the plain code. Fenced blocks never get here (pre renders their text).
function InlineCode({ children }: { children?: ReactNode }) {
  const extras = useContext(MarkdownExtras);
  if (typeof children === "string") {
    const made = extras?.inlineCode?.(children);
    if (made !== undefined) return <>{made}</>;
  }
  return <code>{children}</code>;
}

// Img is a Markdown picture: never an <img> of the agent's choosing (its text
// must not make the browser fetch an address), a caller's own figure first.
function Img({ src, alt }: { src?: unknown; alt?: string }) {
  const extras = useContext(MarkdownExtras);
  const address = typeof src === "string" ? src : "";
  const made = extras?.image?.(address, alt ?? "");
  if (made !== undefined) return <>{made}</>;
  const http = HTTP.test(address) ? address : undefined;
  return <WebLink href={http}>{alt || http}</WebLink>;
}

const components: Components = {
  a: ({ href, children }) => <WebLink href={href}>{children}</WebLink>,
  img: Img,
  code: InlineCode,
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

// takes is whether a caller renders this picture itself (a figure: a block,
// no paragraph around it).
function takes(n: Node, image?: ImageHook): boolean {
  return n.type === "image" && image?.(n.url ?? "", n.alt ?? "") !== undefined;
}

// splitTaken lifts such pictures out of the paragraph they sit in: one alone
// loses its paragraph, one among text splits the paragraph around it (a
// figure may not live in a paragraph).
function splitTaken(n: Node, image?: ImageHook): Node[] {
  if (n.type !== "paragraph" || image === undefined) return [n];
  const kids = n.children ?? [];
  if (!kids.some((c) => takes(c, image))) return [n];
  const out: Node[] = [];
  let text: Node[] = [];
  const flush = () => {
    if (text.length > 0) {
      out.push({ ...n, children: text });
      text = [];
    }
  };
  for (const c of kids) {
    if (takes(c, image)) {
      flush();
      out.push(c);
    } else {
      text.push(c);
    }
  }
  flush();
  return out;
}

function rewrite(
  parent: Node,
  source: string,
  depth: number,
  image?: ImageHook,
): void {
  if (depth > MAX_DEPTH) throw new Error("Markdown nested too deeply");
  parent.children = parent.children?.flatMap((n) => {
    rewrite(n, source, depth + 1, image);
    if (n.type !== "link" && n.type !== "image") return splitTaken(n, image);
    if (!HTTP.test(n.url ?? "")) {
      // A picture a caller renders itself stays for its img; every other one
      // leads nowhere in the browser and becomes its text.
      return takes(n, image) ? [n] : target(n);
    }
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

// The same plugin with a caller's image hook: it decides which pictures stay
// for the img renderer.
function agentTextWith(image: ImageHook): Plugin {
  const plugin: Plugin = function () {
    const data = this.data() as { micromarkExtensions?: unknown[] };
    (data.micromarkExtensions ??= []).push({
      disable: {
        null: ["setextUnderline", "htmlFlow", "htmlText", "definition"],
      },
    });
    return (tree: Node, file: { toString(): string }) =>
      rewrite(tree, file.toString(), 0, image);
  };
  return plugin;
}

// A single tilde is no strikethrough: "~4 min, ~5 min".
const plugins: Options["remarkPlugins"] = [
  [remarkGfm, { singleTilde: false }],
  agentText,
];

// acceptanceRows is the plugin that shows a plan's acceptance criteria as
// rows (criteria.ts), its check line labelled with label.
function acceptanceRows(label: string): Plugin {
  const plugin: Plugin = function () {
    return (tree: CriteriaNode) => markCriteria(tree, label);
  };
  return plugin;
}

// changeMarks is the plugin that marks the passages of changed lines
// (planChanges.ts).
function changeMarks(lines: ReadonlySet<number>): Plugin {
  const plugin: Plugin = function () {
    return (tree: CriteriaNode) => markChanges(tree, lines);
  };
  return plugin;
}

// pluginsFor is plugins, with the rewrite told which images a caller takes,
// a plan's criteria as rows when criteria holds the check's label, and the
// passages of changed lines marked.
function pluginsFor(
  image: ImageHook | undefined,
  criteria: string | undefined,
  changed: ReadonlySet<number> | undefined,
): Options["remarkPlugins"] {
  const base: NonNullable<Options["remarkPlugins"]> = [
    [remarkGfm, { singleTilde: false }],
    image === undefined ? agentText : agentTextWith(image),
  ];
  if (criteria === undefined && changed === undefined)
    return image === undefined ? plugins : base;
  // The marks last: a criterion's row keeps its own class beside theirs.
  return [
    ...base,
    ...(criteria === undefined ? [] : [acceptanceRows(criteria)]),
    ...(changed === undefined ? [] : [changeMarks(changed)]),
  ];
}

// A footnote has no way back: its "#" links are text.
const rehypeOptions: Options["remarkRehypeOptions"] = {
  footnoteBackContent: () => "",
};

// Markdown renders an agent's text, half-written text too; one it cannot
// render (nested too deeply) shows as written. Raw HTML in it is literal
// text. Memoized: an unchanged message is not parsed again. criteria: a
// plan, whose acceptance criteria show as rows. changed: the source lines
// whose passages are marked.
export const Markdown = memo(function Markdown({
  text,
  criteria = false,
  changed,
}: {
  text: string;
  criteria?: boolean;
  changed?: ReadonlySet<number>;
}) {
  const { t } = useTranslation("timeline");
  const extras = useContext(MarkdownExtras);
  const image = extras?.image;
  const label = criteria ? t("acCheck") : undefined;
  const remarkPlugins = useMemo(
    () => pluginsFor(image, label, changed),
    [image, label, changed],
  );
  return (
    <ErrorBoundary
      label="Markdown"
      resetKey={text}
      fallback={() => <div className="md-plain">{text}</div>}
    >
      <ReactMarkdown
        remarkPlugins={remarkPlugins}
        remarkRehypeOptions={rehypeOptions}
        components={components}
      >
        {text}
      </ReactMarkdown>
    </ErrorBoundary>
  );
});
