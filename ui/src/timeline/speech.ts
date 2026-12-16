// markdownToSpeech is an answer as read aloud: its words without the markdown.
// A code block (a diagram's source included) read out is noise, so it goes
// whole; inline code keeps its text, a link its label.
export function markdownToSpeech(md: string): string {
  return (
    md
      .replace(/\r\n/g, "\n")
      // A fenced block: the opening fence, the body, the first line that
      // closes it with the same character, at least as many; an unclosed one
      // runs to the end. A quote's or a list's prefix may stand before either.
      .replace(
        /^[ \t>]*((`|~)\2{2,})[^\n]*(?:\n[\s\S]*?)??(?:\n[ \t>]*\1\2*[ \t]*(?=\n|$)|(?![\s\S]))/gm,
        "",
      )
      // A table's separator row, then its cell borders.
      .replace(/^(?=[^\n]*\|)[ \t|:-]*-[ \t|:-]*$/gm, "")
      .replace(/^[ \t]*\|/gm, "")
      .replace(/\|[ \t]*$/gm, "")
      .replace(/[ \t]*\|[ \t]*/g, ", ")
      .replace(/^[ \t]*([-*_])([ \t]*\1){2,}[ \t]*$/gm, "")
      .replace(/^[ \t]*#{1,6}[ \t]+/gm, "")
      .replace(/^[ \t]*>[ \t]?/gm, "")
      .replace(/^[ \t]*[-*+][ \t]+(\[[ xX]\][ \t]+)?/gm, "")
      .replace(/^[ \t]*\d+[.)][ \t]+/gm, "")
      .replace(/!\[([^\]]*)\]\([^)]*\)/g, "$1")
      .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
      // An autolink keeps its address; of HTML only the tags an answer
      // writes go, so Option<String> or Vec<u8> stay whole.
      .replace(/<((?:https?|mailto):[^>\s]+)>/g, "$1")
      .replace(
        /<\/?(?:br|hr|p|div|span|b|i|em|strong|code|pre|kbd|sub|sup|details|summary|img|a)\b[^>]*>/gi,
        "",
      )
      .replace(/`+([^`]+?)`+/g, "$1")
      .replace(/(\*\*|__)(\S(?:.*?\S)?)\1/g, "$2")
      .replace(/\*(\S(?:.*?\S)?)\*/g, "$1")
      // An underscore only as emphasis, not inside a snake_case name.
      .replace(/(^|[^\w])_(\S(?:.*?\S)?)_(?![\w])/g, "$1$2")
      .replace(/~~(.+?)~~/g, "$1")
      .replace(/^[ \t]+|[ \t]+$/gm, "")
      .replace(/\n{3,}/g, "\n\n")
      .trim()
  );
}
