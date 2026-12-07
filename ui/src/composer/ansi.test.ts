import { appendOutput, applyCR, splitEscape, stripAnsi } from "./ansi";

const ESC = "\x1b";

describe("stripAnsi", () => {
  it("drops colors, cursor moves and titles", () => {
    expect(stripAnsi(`${ESC}[1;32mok${ESC}[0m done`)).toBe("ok done");
    expect(stripAnsi(`${ESC}[2K${ESC}[1Gline`)).toBe("line");
    expect(stripAnsi(`${ESC}]0;title\x07text`)).toBe("text");
    expect(stripAnsi(`${ESC}]8;;http://x${ESC}\\link${ESC}]8;;${ESC}\\`)).toBe(
      "link",
    );
    expect(stripAnsi(`${ESC}(Bplain`)).toBe("plain");
  });

  it("keeps tabs, newlines and carriage returns, drops other controls", () => {
    expect(stripAnsi("a\tb\r\nc\x07\x08d")).toBe("a\tb\r\ncd");
  });
});

describe("splitEscape", () => {
  it("carries an unfinished sequence to the next chunk", () => {
    expect(splitEscape(`red ${ESC}[3`)).toEqual(["red ", `${ESC}[3`]);
    expect(splitEscape(`x${ESC}`)).toEqual(["x", ESC]);
    expect(splitEscape(`${ESC}]0;tit`)).toEqual(["", `${ESC}]0;tit`]);
  });

  it("carries an OSC whose ESC \\ terminator is split, from its opener", () => {
    const [text, carry] = splitEscape(`ok\n${ESC}]0;npm test${ESC}`);
    expect(text).toBe("ok\n");
    expect(carry).toBe(`${ESC}]0;npm test${ESC}`);
    expect(stripAnsi(text)).not.toContain("]0;npm test");
    const [rest, none] = splitEscape(`${carry}\\done\n`);
    expect(none).toBe("");
    expect(stripAnsi(rest)).toBe("done\n");
  });

  it("carries a CSI split between two chunks", () => {
    const [text, carry] = splitEscape(`a${ESC}[3`);
    expect([text, carry]).toEqual(["a", `${ESC}[3`]);
    const [rest] = splitEscape(`${carry}1mred`);
    expect(stripAnsi(text + rest)).toBe("ared");
  });

  it("carries nothing after a complete sequence", () => {
    expect(splitEscape(`${ESC}[31mred`)).toEqual([`${ESC}[31mred`, ""]);
    expect(splitEscape("plain")).toEqual(["plain", ""]);
  });
});

describe("applyCR", () => {
  it("keeps the text after a line's last carriage return", () => {
    expect(applyCR("10%\r50%\r100%\ndone")).toBe("100%\ndone");
  });

  it("reads \\r\\n as a line break", () => {
    expect(applyCR("a\r\nb\r\n")).toBe("a\nb\n");
  });

  it("keeps a carriage return that ends the text", () => {
    expect(applyCR("one\rtwo\r")).toBe("two\r");
  });
});

describe("appendOutput", () => {
  it("lets a chunk overwrite the kept text's open line", () => {
    let kept = appendOutput("", "build\nprogress 10%");
    kept = appendOutput(kept, "\rprogress 60%");
    expect(kept).toBe("build\nprogress 60%");
    kept = appendOutput(kept, "\rprogress 100%\nok\n");
    expect(kept).toBe("build\nprogress 100%\nok\n");
  });

  it("keeps a line whose \\r\\n is split across chunks", () => {
    const kept = appendOutput(appendOutput("", "line\r"), "\nnext");
    expect(kept).toBe("line\nnext");
  });

  it("drops the oldest lines past the cap", () => {
    expect(appendOutput("aaaa\nbbbb\n", "cccc\n", 12)).toBe("bbbb\ncccc\n");
    expect(appendOutput("aaaa\nbbbb\n", "cccc\n", 6)).toBe("cccc\n");
    expect(appendOutput("", "x".repeat(20), 8)).toBe("x".repeat(8));
  });
});
