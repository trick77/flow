// The sidecar's reader of shell command lines, for the guards (guard.ts) and
// the pull request a tool row shows (tools.ts). Not a shell: no expansion, no
// heredocs, no comments.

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

export interface Part {
  text: string;
  // subst is true when the part was cut at a command substitution opening
  // (`$(` or an opening backquote) right after its last word.
  subst: boolean;
}

// commandParts splits a command line at ;, &, |, newlines, parentheses and
// backquotes, quoted ones too: an apostrophe in a heredoc or a comment must
// never hide the commands after it. A part with such a character inside quotes
// (`X="a;b" git push`) comes whole as well, after the others.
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
    } else if (/[;&|\n()]/.test(c)) {
      cut(i, i + 1, false);
    }
  }
  cut(line.length, line.length, false);
  return out;
}
