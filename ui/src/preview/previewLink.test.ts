import {
  fileLabel,
  findUrls,
  parseLabel,
  parsePreviewLink,
  shortId,
} from "./previewLink";

const SHORT = "0123456789ab";

describe("previewLink", () => {
  it("takes the id's last 12 hex digits, lower-cased", () => {
    expect(shortId("0190A1B2-C3D4-7E5F-8A9B-0123456789AB")).toBe(SHORT);
    expect(shortId("s1")).toBe("");
  });

  it("reads preview-<short>-<port>, refuses other labels", () => {
    expect(parseLabel(`preview-${SHORT}-5173`)).toEqual({
      short: SHORT,
      port: 5173,
    });
    expect(parseLabel(`preview-${SHORT}-70000`)).toBeNull();
    expect(parseLabel("preview-0123-5173")).toBeNull();
  });

  it("reads the session's port and the path it lands on", () => {
    expect(
      parsePreviewLink(
        `https://preview-${SHORT}-5173.dev.example.com:8443/app?x=1#y`,
        SHORT,
      ),
    ).toEqual({
      port: 5173,
      to: "/app?x=1#y",
      url: `https://preview-${SHORT}-5173.dev.example.com:8443/app?x=1#y`,
    });
  });

  it("refuses another session's host and other addresses", () => {
    expect(
      parsePreviewLink("https://preview-ffffffffffff-5173.example.com/", SHORT),
    ).toBeNull();
    expect(parsePreviewLink("https://example.com/", SHORT)).toBeNull();
    expect(
      parsePreviewLink(`https://preview-${SHORT}-5173.example.com/`, ""),
    ).toBeNull();
  });

  it("finds each address in text, without the sentence's punctuation", () => {
    expect(
      findUrls("See https://a.example/x. And (http://b.example/y), done."),
    ).toEqual(["https://a.example/x", "http://b.example/y"]);
    const url = "https://a.example/x.html";
    expect(findUrls(`Does [${url}](${url}) fit?`)).toEqual([url, url]);
  });

  it("labels a file by its last two segments, decoded", () => {
    expect(fileLabel("/repo/docs/my%20page.html?v=2")).toBe(
      "docs/my page.html",
    );
  });
});
