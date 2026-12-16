import { markdownToSpeech } from "./speech";

describe("markdownToSpeech", () => {
  it("drops code blocks whole, a diagram's too", () => {
    expect(
      markdownToSpeech(
        "Before.\n\n```go\nfunc main() {}\n```\n\n~~~~mermaid\ngraph TD\n~~~\nA-->B\n~~~~\nAfter.",
      ),
    ).toBe("Before.\n\nAfter.");
  });

  it("drops an empty block and an unclosed one", () => {
    expect(markdownToSpeech("One.\n```\n```\nTwo.\n```sh\nmake")).toBe(
      "One.\n\nTwo.",
    );
  });

  it("keeps the words of inline code, links and emphasis", () => {
    expect(
      markdownToSpeech(
        "**Fixed** the _flaky_ test in `run_test.go`, see [the PR](https://x.y/1) ~~not~~ ![chart](a.png).",
      ),
    ).toBe("Fixed the flaky test in run_test.go, see the PR not chart.");
  });

  it("keeps generics and autolinks, drops HTML tags", () => {
    expect(
      markdownToSpeech(
        "Returns `Option<String>` or Vec<u8>.<br>See <https://x.y/z> <details><summary>more</summary></details>",
      ),
    ).toBe("Returns Option<String> or Vec<u8>.See https://x.y/z more");
  });

  it("keeps snake_case names whole", () => {
    expect(markdownToSpeech("Set max_open_conns and BACKEND_ADDR.")).toBe(
      "Set max_open_conns and BACKEND_ADDR.",
    );
  });

  it("drops headings, quotes, list markers, rules and table borders", () => {
    expect(
      markdownToSpeech(
        "## Plan\n\n> quoted\n\n- [x] one\n2. two\n\n---\n\n| a | b |\n|---|:-:|\n| 1 | 2 |",
      ),
    ).toBe("Plan\n\nquoted\n\none\ntwo\n\na, b\n\n1, 2");
  });
});
