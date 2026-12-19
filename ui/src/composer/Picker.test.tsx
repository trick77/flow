import { fireEvent, render, screen } from "@testing-library/react";

import { fitPopup, Picker } from "./Picker";

function picker(onChange = vi.fn()) {
  render(
    <>
      <button type="button">outside</button>
      <Picker
        label="Fruit"
        heading="Pick one"
        value="b"
        onChange={onChange}
        options={[
          { value: "a", label: "Apple", group: "Red" },
          { value: "b", label: "Berry", description: "small", group: "Red" },
          { value: "c", label: "Cherry", disabled: true, group: "Dark" },
          { value: "d", label: "Date", group: "Dark" },
        ]}
      >
        Berry
      </Picker>
    </>,
  );
  return onChange;
}

const button = () => screen.getByRole("button", { name: "Fruit" });
const item = (name: RegExp) => screen.getByRole("menuitemradio", { name });

describe("Picker", () => {
  it("opens on the checked option with headings and separators", () => {
    picker();
    expect(button()).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(button());
    expect(button()).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByRole("menu", { name: "Fruit" })).toBeInTheDocument();
    expect(item(/Berry/)).toHaveFocus();
    expect(item(/Berry/)).toHaveAttribute("aria-checked", "true");
    expect(screen.getByText("Pick one")).toBeInTheDocument();
    expect(screen.getByText("Red")).toBeInTheDocument();
    expect(screen.getByText("Dark")).toBeInTheDocument();
    expect(screen.getAllByRole("separator")).toHaveLength(1);
    expect(item(/Cherry/)).toBeDisabled();
  });

  it("moves over the enabled options and picks with a click", () => {
    const onChange = picker();
    fireEvent.keyDown(button(), { key: "ArrowDown" });
    expect(item(/Berry/)).toHaveFocus();
    fireEvent.keyDown(item(/Berry/), { key: "ArrowDown" });
    expect(item(/Date/)).toHaveFocus();
    fireEvent.keyDown(item(/Date/), { key: "ArrowDown" });
    expect(item(/Apple/)).toHaveFocus();
    fireEvent.keyDown(item(/Apple/), { key: "ArrowUp" });
    expect(item(/Date/)).toHaveFocus();
    fireEvent.click(item(/Date/));
    expect(onChange).toHaveBeenCalledWith("d");
    expect(screen.queryByRole("menu")).not.toBeInTheDocument();
    expect(button()).toHaveFocus();
  });

  it("closes on Escape and a click outside", () => {
    const onChange = picker();
    fireEvent.click(button());
    fireEvent.keyDown(item(/Berry/), { key: "Escape" });
    expect(screen.queryByRole("menu")).not.toBeInTheDocument();
    expect(button()).toHaveFocus();
    fireEvent.click(button());
    fireEvent.mouseDown(screen.getByRole("button", { name: "outside" }));
    expect(screen.queryByRole("menu")).not.toBeInTheDocument();
    expect(onChange).not.toHaveBeenCalled();
  });

  it("searches with the focus in the field, skipping disabled options", () => {
    const onChange = vi.fn();
    render(
      <Picker
        label="Fruit"
        heading="Pick one"
        value="a"
        onChange={onChange}
        search={{ label: "Find", placeholder: "Find", empty: "None" }}
        options={[
          { value: "a", label: "Apple" },
          { value: "c", label: "Cherry", disabled: true },
          { value: "d", label: "Date", description: "dried" },
        ]}
      >
        Apple
      </Picker>,
    );
    fireEvent.click(button());
    const field = screen.getByRole("combobox", { name: "Find" });
    expect(field).toHaveFocus();
    const opt = (name: RegExp) => screen.getByRole("option", { name });
    fireEvent.keyDown(field, { key: "ArrowDown" });
    expect(field).toHaveAttribute("aria-activedescendant", opt(/Date/).id);
    // The Enter that confirms an input method's candidate picks nothing.
    fireEvent.keyDown(field, { key: "Enter", keyCode: 229 });
    expect(onChange).not.toHaveBeenCalled();
    // The description is searched too.
    fireEvent.change(field, { target: { value: "dried" } });
    expect(screen.getAllByRole("option")).toHaveLength(1);
    fireEvent.change(field, { target: { value: "zzz" } });
    expect(screen.getByRole("status")).toHaveTextContent("None");
    fireEvent.change(field, { target: { value: "" } });
    fireEvent.click(opt(/Date/));
    expect(onChange).toHaveBeenCalledWith("d");
    expect(button()).toHaveFocus();
  });
});

describe("fitPopup", () => {
  const rect = (top: number, bottom: number) =>
    ({
      top,
      bottom,
      left: 0,
      right: 0,
      width: 0,
      height: bottom - top,
    }) as DOMRect;

  function place(buttonTop: number, buttonBottom: number) {
    const scroller = document.createElement("div");
    scroller.style.overflowY = "auto";
    const el = document.createElement("button");
    scroller.append(el);
    document.body.append(scroller);
    scroller.getBoundingClientRect = () => rect(50, 650);
    el.getBoundingClientRect = () => rect(buttonTop, buttonBottom);
    const got = fitPopup(el);
    scroller.remove();
    return got;
  }

  it.each([
    [100, 130, { placement: "down", maxHeight: 506 }],
    [500, 530, { placement: "up", maxHeight: 436 }],
    [200, 500, { placement: "down", maxHeight: 136 }],
  ])("places a button at %i-%i", (top, bottom, want) => {
    expect(place(top, bottom)).toEqual(want);
  });
});
