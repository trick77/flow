import i18n from ".";

describe("i18n", () => {
  it("runs English under the en-CH locale", () => {
    expect(i18n.language).toBe("en-CH");
    expect(document.documentElement.lang).toBe("en-CH");
  });
});
