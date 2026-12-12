import { fireEvent, render, screen } from "@testing-library/react";

import { MainSession, OpenSession, SessionLink } from "./SessionLink";

describe("SessionLink", () => {
  it("opens the session in place on a plain click, leaves a modified one to the browser", () => {
    const open = vi.fn<(id: string) => void>();
    render(
      <OpenSession.Provider value={open}>
        <SessionLink id="s2" className="card-title">
          Other
        </SessionLink>
      </OpenSession.Provider>,
    );
    const link = screen.getByRole("link", { name: "Other" });
    expect(fireEvent.click(link, { ctrlKey: true })).toBe(true);
    expect(fireEvent.click(link, { button: 1 })).toBe(true);
    expect(open).not.toHaveBeenCalled();
    // fireEvent returns false when the handler prevented the default.
    expect(fireEvent.click(link)).toBe(false);
    expect(open).toHaveBeenCalledWith("s2");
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
});
