import { appendOutput, applyCR, splitEscape, stripAnsi } from "./ansi";

const ESC = "\x1b";

it("stripAnsi drops colors, cursor moves and titles, keeps tabs and line ends", () => {
  expect(stripAnsi(`${ESC}[1;32mok${ESC}[0m done`)).toBe("ok done");
  expect(stripAnsi(`${ESC}]0;title\x07text`)).toBe("text");
  expect(stripAnsi("a\tb\r\nc\x07\x08d")).toBe("a\tb\r\ncd");
});

it("splitEscape carries an OSC whose ESC \\ terminator is split, from its opener", () => {
  const [text, carry] = splitEscape(`ok\n${ESC}]0;npm test${ESC}`);
  expect(text).toBe("ok\n");
  expect(carry).toBe(`${ESC}]0;npm test${ESC}`);
  const [rest, none] = splitEscape(`${carry}\\done\n`);
  expect(none).toBe("");
  expect(stripAnsi(rest)).toBe("done\n");
  expect(splitEscape("plain")).toEqual(["plain", ""]);
});

it("applyCR keeps the text after a line's last carriage return", () => {
  expect(applyCR("10%\r50%\r100%\ndone")).toBe("100%\ndone");
  expect(applyCR("a\r\nb\r\n")).toBe("a\nb\n");
});

describe("appendOutput", () => {
  it("lets a chunk overwrite the kept text's open line", () => {
    let kept = appendOutput("", "build\nprogress 10%");
    kept = appendOutput(kept, "\rprogress 60%");
    expect(kept).toBe("build\nprogress 60%");
    kept = appendOutput(kept, "\rprogress 100%\nok\n");
    expect(kept).toBe("build\nprogress 100%\nok\n");
  });

  it("drops the oldest lines past the cap", () => {
    expect(appendOutput("aaaa\nbbbb\n", "cccc\n", 12)).toBe("bbbb\ncccc\n");
  });
});
