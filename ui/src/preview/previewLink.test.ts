import {
  fileLabel,
  findUrls,
  parseLabel,
  parsePreviewLink,
  shortId,
  trimUrl,
} from "./previewLink";

const SHORT = "0123456789ab";

describe("shortId", () => {
  it("is the id's last 12 hex digits, lower-cased", () => {
    expect(shortId("0190A1B2-C3D4-7E5F-8A9B-0123456789AB")).toBe(SHORT);
  });
  it("is empty for an id that does not end in them", () => {
    expect(shortId("s1")).toBe("");
    expect(shortId("0190a1b2-c3d4-7e5f-8a9b-0123456789az")).toBe("");
  });
});

describe("parseLabel", () => {
  it("reads preview-<short>-<port>", () => {
    expect(parseLabel(`preview-${SHORT}-5173`)).toEqual({
      short: SHORT,
      port: 5173,
    });
    expect(parseLabel(`preview-${SHORT}-0`)).toEqual({ short: SHORT, port: 0 });
  });
  it("refuses other labels", () => {
    expect(parseLabel(`preview-${SHORT}-05173`)).toBeNull();
    expect(parseLabel(`preview-${SHORT}-70000`)).toBeNull();
    expect(parseLabel("preview-0123-5173")).toBeNull();
    expect(parseLabel("flow-0123456789ab-5173")).toBeNull();
    expect(parseLabel("example")).toBeNull();
  });
});

describe("parsePreviewLink", () => {
  it("reads the session's port and the path it lands on", () => {
    expect(
      parsePreviewLink(
        `https://preview-${SHORT}-5173.dev.example.com:8443/app?x=1`,
        SHORT,
      ),
    ).toEqual({
      port: 5173,
      to: "/app?x=1",
      url: `https://preview-${SHORT}-5173.dev.example.com:8443/app?x=1`,
    });
  });
  it("reads a preview host below the app host", () => {
    expect(
      parsePreviewLink(
        `https://preview-${SHORT}-5173.flow.example.com/x?y#z`,
        SHORT,
      ),
    ).toMatchObject({ port: 5173, to: "/x?y#z" });
  });
  it("keeps the fragment", () => {
    expect(
      parsePreviewLink(
        `https://preview-${SHORT}-5173.example.com/#/settings`,
        SHORT,
      )?.to,
    ).toBe("/#/settings");
    expect(
      parsePreviewLink(
        `https://preview-${SHORT}-0.example.com/web/docs.html#install`,
        SHORT,
      )?.to,
    ).toBe("/web/docs.html#install");
  });

  it("refuses another session's host and other addresses", () => {
    expect(
      parsePreviewLink("https://preview-ffffffffffff-5173.example.com/", SHORT),
    ).toBeNull();
    expect(parsePreviewLink("https://example.com/", SHORT)).toBeNull();
    expect(parsePreviewLink("not a url", SHORT)).toBeNull();
    expect(
      parsePreviewLink(`https://preview-${SHORT}-5173.example.com/`, ""),
    ).toBeNull();
  });
});

describe("trimUrl and findUrls", () => {
  it("cuts the sentence's punctuation off", () => {
    expect(trimUrl("https://a.example/x.")).toBe("https://a.example/x");
    expect(trimUrl("https://a.example/x),")).toBe("https://a.example/x");
    expect(trimUrl("https://a.example/f(1))")).toBe("https://a.example/f(1)");
  });
  it("finds each address in text", () => {
    expect(
      findUrls("See https://a.example/x. And (http://b.example/y), done."),
    ).toEqual(["https://a.example/x", "http://b.example/y"]);
  });
});

describe("fileLabel", () => {
  it("is the last two segments, decoded", () => {
    expect(fileLabel("/repo/docs/my%20page.html?v=2")).toBe(
      "docs/my page.html",
    );
    expect(fileLabel("/index.html")).toBe("index.html");
    expect(fileLabel("/")).toBe("/");
  });
});
