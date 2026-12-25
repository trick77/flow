import { findUrls, parseLabel, parsePreviewLink } from "./previewLink";

const SHORT = "0123456789ab";

describe("previewLink", () => {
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

  it("finds each address in text, without the sentence's punctuation", () => {
    const url = "https://a.example/x.html";
    expect(findUrls(`Does [${url}](${url}) fit?`)).toEqual([url, url]);
  });
});
