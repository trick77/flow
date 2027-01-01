// The sidecar's reader of shell command lines, for the guards (guard.ts) and
// the pull request a tool row shows (tools.ts). Not a shell: no expansion.

// joinLines takes a backslash before a newline out with it, as the shell does:
// the command goes on in the next line. An escaped backslash before one joins
// nothing.
export function joinLines(command: string): string {
  return command.replace(/\\([^])/g, (m, c: string) => (c === "\n" ? "" : m));
}

// shellWords are the words of one simple command, quotes taken off and escapes
// resolved. A quote that is not closed is dropped and the text after it read
// plain: a part cut out of a quoted string (the end of `sh -c "x; git push"`)
// still shows its words.
export function shellWords(part: string): string[] {
  const out: string[] = [];
  let word: string | undefined;
  for (let i = 0; i < part.length; i++) {
    const c = part[i];
    if (/\s/.test(c)) {
      if (word !== undefined) out.push(word);
      word = undefined;
      continue;
    }
    word ??= "";
    if (c === "\\" && i + 1 < part.length) {
      word += part[++i];
      continue;
    }
    if (c !== '"' && c !== "'") {
      word += c;
      continue;
    }
    const end = closing(part, i);
    if (end < 0) continue;
    const text = part.slice(i + 1, end);
    word += c === '"' ? text.replace(/\\(["\\$`])/g, "$1") : text;
    i = end;
  }
  if (word !== undefined) out.push(word);
  return out;
}

// closing is the index of the quote that closes the one at i, -1 when none
// does. A backslash escapes inside double quotes only.
function closing(s: string, i: number): number {
  for (let j = i + 1; j < s.length; j++) {
    if (s[j] === "\\" && s[i] === '"') j++;
    else if (s[j] === s[i]) return j;
  }
  return -1;
}

// inRedirection reports whether the character at i belongs to the redirection
// before it (`2>&1`, `>|file`, `<&3`) or begins one (`&>file`) and separates
// no commands.
function inRedirection(s: string, i: number): boolean {
  if (s.startsWith("&>", i) && s[i - 1] !== "&") return true;
  const op = s.slice(Math.max(0, i - 1), i + 1);
  return (op === ">&" || op === "<&" || op === ">|") && s[i - 2] !== "\\";
}

// SUBST stands in a command's text for a command substitution in it: a word
// the reader does not know.
const SUBST = "_";

// commandTexts reads a command line as the shell does and returns the text of
// each simple command, those in substitutions, subshells and backquotes too:
// what stands in quotes, a comment or a heredoc's body is no command, but a
// substitution in double quotes or in an unquoted heredoc runs. Undefined when
// it does not read to its end (a quote, a bracket or a heredoc left open) or
// not surely: the caller then takes commandParts, which hides nothing. Text a
// command runs itself (`sh -c "…"`) is the caller's to look for.
export function commandTexts(command: string): string[] | undefined {
  const r = new Reader(command);
  try {
    r.commands(false);
    return r.out;
  } catch {
    return undefined; // Unread, or brackets nested past the stack
  }
}

class Unread extends Error {}

interface Heredoc {
  end: string;
  // `<<-`: leading tabs are taken off each line.
  tabs: boolean;
  // Its word was not quoted: substitutions in the body run.
  expands: boolean;
}

class Reader {
  readonly out: string[] = [];
  private i = 0;
  // The heredocs whose bodies follow the next newline.
  private heredocs: Heredoc[] = [];

  constructor(private readonly s: string) {}

  // commands reads simple commands to the end, or in a bracket to the one that
  // closes it, which it takes.
  commands(bracket: boolean): void {
    const s = this.s;
    let text = "";
    // Whether a word is open at i: a `#` in it begins no comment.
    let word = false;
    const cut = (): void => {
      // A pattern's `)` in a case would be read as the bracket's end.
      if (bracket && /(^|\s)case\s/.test(text)) throw new Unread();
      if (text.trim() !== "") this.out.push(text);
      text = "";
    };
    while (this.i < s.length) {
      const c = s[this.i];
      const open: boolean = word;
      word = !/[\s;&|()]/.test(c);
      if (s.startsWith("${", this.i)) {
        text += this.parameter();
      } else if (c === "\\") {
        word = open || s[this.i + 1] !== "\n";
        if (s[this.i + 1] !== "\n") text += s.slice(this.i, this.i + 2);
        this.i += 2;
      } else if (c === "'" || (c === "$" && s[this.i + 1] === "'")) {
        text += this.single(c === "$");
      } else if (c === '"') {
        this.i++;
        text += this.expanded('"');
      } else if (this.atSubstitution()) {
        this.substitution();
        // One in the command's place may expand to nothing or to a wrapper:
        // what follows it is then the command.
        if (text.trim() !== "") text += SUBST;
      } else if (c === "#" && !open) {
        const end = s.indexOf("\n", this.i);
        this.i = end < 0 ? s.length : end;
      } else if (s.startsWith("<<<", this.i)) {
        text += "<<<";
        this.i += 3;
      } else if (s.startsWith("<<", this.i)) {
        this.heredoc();
        text += ` <<${SUBST} `;
      } else if (c === "(") {
        cut();
        this.i++;
        this.commands(true);
      } else if (c === ")") {
        cut();
        this.i++;
        if (bracket) return;
      } else if (c === "\n") {
        cut();
        this.i++;
        this.bodies();
      } else {
        if (/[;&|]/.test(c) && !inRedirection(s, this.i)) cut();
        else text += c;
        this.i++;
      }
    }
    if (bracket || this.heredocs.length > 0) throw new Unread();
    cut();
  }

  // expanded takes text in which only substitutions run: to the closing quote,
  // or with none to the end (a heredoc's body).
  expanded(quote: '"' | ""): string {
    const from = this.i;
    let text: string = quote;
    while (this.i < this.s.length) {
      const c = this.s[this.i];
      if (c === quote) {
        this.oneLine(this.s.slice(from, this.i));
        this.i++;
        return text + quote;
      }
      if (c === "\\") {
        if (this.s[this.i + 1] !== "\n") {
          text += this.s.slice(this.i, this.i + 2);
        }
        this.i += 2;
      } else if (this.s.startsWith("${", this.i)) {
        text += this.parameter();
      } else if (this.atSubstitution()) {
        this.substitution();
        text += SUBST;
      } else {
        text += c;
        this.i++;
      }
    }
    if (quote !== "") throw new Unread();
    return text;
  }

  // parameter takes a plain `${…}`; one with quotes, blanks or an expansion of
  // its own is not read.
  private parameter(): string {
    const m = /^\$\{[^\s'"`\\(){}$]*\}/.exec(
      this.s.slice(this.i, this.i + 1000),
    );
    if (m === null) throw new Unread();
    this.i += m[0].length;
    return m[0];
  }

  // single takes a single-quoted string, or one of `$'…'` with its escapes.
  private single(escapes: boolean): string {
    const from = this.i + (escapes ? 2 : 1);
    let j = from;
    while (j < this.s.length && this.s[j] !== "'") {
      j += escapes && this.s[j] === "\\" ? 2 : 1;
    }
    if (j >= this.s.length) throw new Unread();
    const text = this.s.slice(from, j);
    this.oneLine(text);
    this.i = j + 1;
    return `'${text.replaceAll("'", "")}'`;
  }

  // oneLine refuses a newline in quotes between a heredoc's word and its body:
  // where the body begins is then not sure.
  private oneLine(text: string): void {
    if (this.heredocs.length > 0 && text.includes("\n")) throw new Unread();
  }

  private atSubstitution(): boolean {
    return this.s[this.i] === "`" || this.s.startsWith("$(", this.i);
  }

  // substitution takes the `$(…)` or the backquoted command at i.
  private substitution(): void {
    if (this.s[this.i] === "$") {
      this.i += 2;
      this.commands(true);
      return;
    }
    let j = this.i + 1;
    while (j < this.s.length && this.s[j] !== "`") {
      j += this.s[j] === "\\" ? 2 : 1;
    }
    if (j >= this.s.length) throw new Unread();
    const inner = this.s.slice(this.i + 1, j).replace(/\\([\\`$])/g, "$1");
    this.nested(inner, (r) => r.commands(false));
    this.i = j + 1;
  }

  private nested(s: string, read: (r: Reader) => void): void {
    const r = new Reader(s);
    read(r);
    for (const t of r.out) this.out.push(t);
  }

  // heredoc takes `<<` or `<<-` and its word.
  private heredoc(): void {
    this.i += 2;
    const tabs = this.s[this.i] === "-";
    if (tabs) this.i++;
    const m =
      /^[ \t]*((?:'[^'\n]*'|"[^"\n]*"|\\[^\n]|[^\s;&|<>()'"\\`$])+)/.exec(
        this.s.slice(this.i, this.i + 1000),
      );
    if (m === null) throw new Unread();
    this.i += m[0].length;
    this.heredocs.push({
      end: m[1].replace(/['"\\]/g, ""),
      tabs,
      expands: !/['"\\]/.test(m[1]),
    });
  }

  // bodies takes the bodies of the heredocs opened in the line just ended.
  private bodies(): void {
    const open = this.heredocs;
    this.heredocs = [];
    for (const h of open) {
      let body = "";
      for (;;) {
        let line = this.line();
        // As in the shell, a line ending in a backslash goes on in the next,
        // before the closing word is looked for.
        while (h.expands && /(?:^|[^\\])(?:\\\\)*\\$/.test(line)) {
          line = line.slice(0, -1) + this.line();
        }
        if (h.tabs) line = line.replace(/^\t+/, "");
        if (line === h.end) break;
        body += line + "\n";
      }
      if (h.expands) this.nested(body, (r) => void r.expanded(""));
    }
  }

  // line takes the next line of a heredoc, which must be there.
  private line(): string {
    if (this.i >= this.s.length) throw new Unread();
    const end = this.s.indexOf("\n", this.i);
    const line = this.s.slice(this.i, end < 0 ? undefined : end);
    this.i = end < 0 ? this.s.length : end + 1;
    return line;
  }
}

export interface Part {
  text: string;
  // subst is true when the part was cut at a command substitution opening
  // (`$(` or an opening backquote) right after its last word.
  subst: boolean;
}

// commandParts splits a command line at ;, &, |, newlines, parentheses and
// backquotes, quoted ones too but none in a redirection: an apostrophe in a
// heredoc or a comment must never hide the commands after it. A part with such
// a character inside quotes (`X="a;b" git push`) comes whole as well, after the
// others.
export function commandParts(command: string): Part[] {
  const line = joinLines(command);
  return [
    ...split(line, false),
    ...split(line, true).filter((p) => /[;&|\n()`]/.test(p.text)),
  ];
}

function split(line: string, quotes: boolean): Part[] {
  const out: Part[] = [];
  let from = 0;
  let backquotes = 0;
  const cut = (to: number, next: number, subst: boolean): void => {
    const text = line.slice(from, to);
    out.push({ text, subst: subst && /\S\s*$/.test(text) });
    from = next;
  };
  for (let i = 0; i < line.length; i++) {
    const c = line[i];
    if (quotes && c === "\\") {
      i++;
    } else if (quotes && (c === '"' || c === "'")) {
      const end = closing(line, i);
      if (end >= 0) i = end;
    } else if (c === "$" && line[i + 1] === "(") {
      cut(i, i + 2, true);
      i++;
    } else if (c === "`") {
      cut(i, i + 1, backquotes++ % 2 === 0);
    } else if (/[;&|\n()]/.test(c) && !inRedirection(line, i)) {
      cut(i, i + 1, false);
    }
  }
  cut(line.length, line.length, false);
  return out;
}
