import { previewImageUrl } from "../api";
import {
  findLinks,
  findUrls,
  isImagePath,
  parseLabel,
  parsePreviewLink,
  type FoundLink,
} from "./previewLink";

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

  const A = "https://a.example/a.png";
  const B = "https://a.example/b.png";
  it.each<[string, FoundLink[]]>([
    [`See ${A}, [x] (${B}).`, [{ url: A }, { url: B }]],
    [
      `[${A}](${A}) [\`${B}\`](${B})`,
      [{ url: A }, { url: A }, { url: B }, { url: B }],
    ],
    [
      `- [Login · before](${A}), [ **\`after\`** ](<${B}>).`,
      [
        { url: A, title: "Login · before" },
        { url: B, title: "after" },
      ],
    ],
    [
      `[**a** [1] \\] **b**](${A}) [![Thumb](t.png)](${B})`,
      [
        { url: A, title: "**a** [1] ] **b**" },
        { url: B, title: "Thumb" },
      ],
    ],
    [`[open\n\nnext](${A}) [](${B})`, [{ url: A }, { url: B }]],
  ])("titles an address by its link's text: %s", (text, links) => {
    expect(findLinks(text)).toEqual(links);
  });

  it.each([
    ["/shots/a.PNG", true],
    ["/a.webp?v=1.html#top", true],
    ["/a.svg", false],
    ["/a.png.html", false],
    ["/a.html?shot=a.png", false],
  ])("tells an image by its path: %s", (to, image) => {
    expect(isImagePath(to)).toBe(image);
  });

  it("addresses an image on the API by its escaped path and its version", () => {
    const url =
      "/api/sessions/s%2F1/preview-image?path=%2Fweb%2Fa%2520b%26c.png";
    const to = "/web/a%20b&c.png?v=1#top";
    expect(previewImageUrl("s/1", to)).toBe(url);
    expect(previewImageUrl("s/1", to, "10:00&x")).toBe(`${url}&v=10%3A00%26x`);
  });
});
