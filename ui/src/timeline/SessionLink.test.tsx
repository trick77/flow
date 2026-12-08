import { fireEvent, render, screen } from "@testing-library/react";

import { MainSession, OpenSession, SessionLink } from "./SessionLink";

describe("SessionLink", () => {
  it("is a plain link without a provider", () => {
    render(<SessionLink id="a/b">Other</SessionLink>);
    const link = screen.getByRole("link", { name: "Other" });
    expect(link).toHaveAttribute("href", "/session/a%2Fb");
    // Nothing intercepts the click: the browser follows the link.
    expect(fireEvent.click(link)).toBe(true);
  });

  function withOpener() {
    const open = vi.fn<(id: string) => void>();
    render(
      <OpenSession.Provider value={open}>
        <SessionLink id="s2" className="card-title">
          Other
        </SessionLink>
      </OpenSession.Provider>,
    );
    const link = screen.getByRole("link", { name: "Other" });
    expect(link).toHaveClass("card-title");
    return { open, link };
  }

  it("opens the session in place on a plain left click", () => {
    const { open, link } = withOpener();
    // fireEvent returns false when the handler prevented the default.
    expect(fireEvent.click(link)).toBe(false);
    expect(open).toHaveBeenCalledWith("s2");
  });

  it("leaves a modified or middle click to the browser", () => {
    const { open, link } = withOpener();
    expect(fireEvent.click(link, { ctrlKey: true })).toBe(true);
    expect(fireEvent.click(link, { metaKey: true })).toBe(true);
    expect(fireEvent.click(link, { shiftKey: true })).toBe(true);
    expect(fireEvent.click(link, { button: 1 })).toBe(true);
    expect(open).not.toHaveBeenCalled();
  });

  it("links a child at its main session's address and opens the child", () => {
    const open = vi.fn<(id: string) => void>();
    render(
      <OpenSession.Provider value={open}>
        <MainSession.Provider value={(id) => (id === "kid" ? "lead" : id)}>
          <SessionLink id="kid">Kid</SessionLink>
        </MainSession.Provider>
      </OpenSession.Provider>,
    );
    const link = screen.getByRole("link", { name: "Kid" });
    expect(link).toHaveAttribute("href", "/session/lead");
    fireEvent.click(link);
    expect(open).toHaveBeenCalledWith("kid");
  });

  it("links an unlisted session unless only a listed one is linked", () => {
    render(
      <MainSession.Provider value={() => undefined}>
        <SessionLink id="a">Other</SessionLink>
        <SessionLink id="b" listedOnly>
          Gone
        </SessionLink>
      </MainSession.Provider>,
    );
    expect(screen.getByRole("link")).toHaveAttribute("href", "/session/a");
    expect(screen.getByText("Gone").tagName).toBe("SPAN");
  });
});
