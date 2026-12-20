import { act, fireEvent, render, screen, within } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { KIND_INFO_SHEET } from "./KindInfo";
import { KindSwitch } from "./KindSwitch";

const en = resources.en.composer;

const open = () => {
  fireEvent.click(screen.getByRole("button", { name: en.kindInfoOpen }));
  return screen.getByRole("dialog", { name: en.kindInfoTitle });
};

const tab = (name: string) => screen.getByRole("tab", { name });

const panel = () => {
  const panels = screen.getAllByRole("tabpanel");
  expect(panels).toHaveLength(1);
  return panels[0];
};

const box = (node: string) =>
  panel().querySelector<SVGElement>(`.knode[data-node="${node}"]`)!;

const detail = (node: string) => box(node).getAttribute("aria-controls")!;

describe("KindInfo", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("opens on the (i) with Overview selected and the focus on it", () => {
    render(<KindSwitch kind="build" onChange={vi.fn()} />);
    const info = screen.getByRole("button", { name: en.kindInfoOpen });
    expect(info).toHaveAttribute("aria-expanded", "false");
    const dialog = open();
    expect(info).toHaveAttribute("aria-expanded", "true");
    expect(dialog).not.toHaveAttribute("aria-modal");
    const order = within(dialog).getByRole("tab", {
      name: en.kindInfoTabOrder,
    });
    expect(order).toHaveAttribute("aria-selected", "true");
    expect(order).toHaveFocus();
    expect(panel()).toHaveTextContent("Plan first in a spec session");
  });

  it("changes tabs by click and by the arrows", () => {
    render(<KindSwitch kind="build" onChange={vi.fn()} />);
    open();
    fireEvent.click(tab(en.kindInfoTabSpec));
    expect(tab(en.kindInfoTabSpec)).toHaveAttribute("aria-selected", "true");
    expect(panel()).toHaveAccessibleName(en.kindInfoTabSpec);
    fireEvent.keyDown(tab(en.kindInfoTabSpec), { key: "ArrowRight" });
    expect(tab(en.kindInfoTabOrch)).toHaveAttribute("aria-selected", "true");
    expect(tab(en.kindInfoTabOrch)).toHaveFocus();
    expect(panel()).toHaveAccessibleName(en.kindInfoTabOrch);
    fireEvent.keyDown(tab(en.kindInfoTabOrch), { key: "ArrowRight" });
    expect(tab(en.kindInfoTabOrder)).toHaveAttribute("aria-selected", "true");
    fireEvent.keyDown(tab(en.kindInfoTabOrder), { key: "ArrowLeft" });
    expect(tab(en.kindInfoTabOrch)).toHaveAttribute("aria-selected", "true");
    expect(panel()).toHaveAccessibleName(en.kindInfoTabOrch);
  });

  it("selects a box, Back and Escape clear it, a second Escape closes", () => {
    render(<KindSwitch kind="build" onChange={vi.fn()} />);
    const dialog = open();
    const area = () => document.getElementById(detail("onemodel"))!;
    const shown = () =>
      area().querySelector<HTMLElement>(':scope > :not([aria-hidden="true"])')!;

    fireEvent.click(box("onemodel"));
    expect(box("onemodel")).toHaveAttribute("aria-pressed", "true");
    expect(shown()).toHaveTextContent(en.kindInfoOrderOneModelWho);
    expect(shown()).toHaveTextContent("Pick the mode: Plan (read and propose");
    expect(shown().querySelector(".kd-station")).toBeNull();
    fireEvent.click(
      within(shown()).getByRole("button", { name: en.kindInfoBackLabel }),
    );
    expect(box("onemodel")).toHaveAttribute("aria-pressed", "false");
    expect(box("onemodel")).toHaveFocus();
    expect(shown()).toHaveTextContent("Plan first in a spec session");

    fireEvent.keyDown(box("inspection"), { key: "Enter" });
    expect(box("inspection")).toHaveAttribute("aria-pressed", "true");
    expect(shown()).toHaveTextContent(en.kindInfoOrderInspectionWhat);
    expect(shown()).toHaveTextContent(resources.en.course.station.inspection);
    expect(shown()).not.toHaveTextContent(en.kindInfoYou);
    fireEvent.keyDown(box("inspection"), { key: "Escape" });
    expect(box("inspection")).toHaveAttribute("aria-pressed", "false");
    expect(box("inspection")).toHaveFocus();
    expect(dialog).toBeInTheDocument();

    fireEvent.keyDown(box("inspection"), { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.getByRole("button", { name: en.kindInfoOpen })).toHaveFocus();
  });

  it("clears the selection on a tab change", () => {
    render(<KindSwitch kind="build" onChange={vi.fn()} />);
    open();
    fireEvent.click(box("shipping"));
    expect(box("shipping")).toHaveAttribute("aria-pressed", "true");
    fireEvent.click(tab(en.kindInfoTabSpec));
    fireEvent.click(tab(en.kindInfoTabOrder));
    expect(box("shipping")).toHaveAttribute("aria-pressed", "false");
    expect(
      panel().querySelectorAll('.knode[aria-pressed="true"]'),
    ).toHaveLength(0);
  });

  it("closes on a click outside and puts the focus back on the (i)", () => {
    render(<KindSwitch kind="build" onChange={vi.fn()} />);
    open();
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("dialog")).toBeNull();
    const info = screen.getByRole("button", { name: en.kindInfoOpen });
    expect(info).toHaveFocus();
    expect(info).toHaveAttribute("aria-expanded", "false");
  });

  it("keeps the focus on the (i) past the click's own focus change, unless a field takes it", () => {
    vi.useFakeTimers();
    try {
      render(
        <>
          <KindSwitch kind="build" onChange={vi.fn()} />
          <input aria-label="field" />
        </>,
      );
      const info = screen.getByRole("button", { name: en.kindInfoOpen });
      // A click on nothing focusable: the browser drops the focus to the
      // page after the mousedown that closed the panel.
      open();
      fireEvent.mouseDown(document.body);
      info.blur();
      expect(document.activeElement).toBe(document.body);
      act(() => vi.runAllTimers());
      expect(info).toHaveFocus();
      // A click into a field keeps the focus there.
      open();
      const field = screen.getByLabelText("field");
      fireEvent.mouseDown(field);
      field.focus();
      act(() => vi.runAllTimers());
      expect(field).toHaveFocus();
    } finally {
      vi.useRealTimers();
    }
  });

  it("is a modal bottom sheet on a narrow screen", () => {
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: q === KIND_INFO_SHEET,
      addEventListener() {},
      removeEventListener() {},
    }));
    const { container } = render(
      <KindSwitch kind="build" onChange={vi.fn()} />,
    );
    const dialog = open();
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(container).toHaveAttribute("inert");
    expect(container.contains(dialog)).toBe(false);

    const close = within(dialog).getByRole("button", {
      name: en.kindInfoClose,
    });
    const boxes = panel().querySelectorAll<SVGElement>(".knode");
    const last = boxes[boxes.length - 1];
    last.focus();
    fireEvent.keyDown(last, { key: "Tab" });
    expect(close).toHaveFocus();
    fireEvent.keyDown(close, { key: "Tab", shiftKey: true });
    expect(last).toHaveFocus();

    // A pointerdown in the sheet is not outside.
    fireEvent.pointerDown(dialog);
    expect(screen.getByRole("dialog")).toBe(dialog);

    fireEvent.click(document.querySelector(".kinfo-scrim")!);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(container).not.toHaveAttribute("inert");
    expect(screen.getByRole("button", { name: en.kindInfoOpen })).toHaveFocus();
  });

  it("closes with its view hidden, the app no longer inert", () => {
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: q === KIND_INFO_SHEET,
      addEventListener() {},
      removeEventListener() {},
    }));
    const { container, rerender } = render(
      <KindSwitch kind="build" onChange={vi.fn()} />,
    );
    open();
    expect(container).toHaveAttribute("inert");
    rerender(<KindSwitch kind="build" hidden onChange={vi.fn()} />);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(container).not.toHaveAttribute("inert");
    const info = screen.getByRole("button", { name: en.kindInfoOpen });
    expect(info).toHaveAttribute("aria-expanded", "false");
    expect(info).not.toHaveFocus();
    // Shown again, it stays closed and opens as before.
    rerender(<KindSwitch kind="build" onChange={vi.fn()} />);
    expect(screen.queryByRole("dialog")).toBeNull();
    open();
    fireEvent.click(document.querySelector(".kinfo-scrim")!);
    expect(info).toHaveFocus();
  });

  it("hears Escape with the focus dropped to the page", () => {
    render(<KindSwitch kind="build" onChange={vi.fn()} />);
    open();
    fireEvent.click(box("workshop"));
    (document.activeElement as HTMLElement).blur();
    expect(document.activeElement).toBe(document.body);
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(box("workshop")).toHaveAttribute("aria-pressed", "false");
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    (document.activeElement as HTMLElement).blur();
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.getByRole("button", { name: en.kindInfoOpen })).toHaveFocus();
  });

  it("leaves an Escape a later popup took to it", () => {
    render(<KindSwitch kind="build" onChange={vi.fn()} />);
    open();
    const taken = (e: KeyboardEvent) => e.preventDefault();
    document.body.addEventListener("keydown", taken);
    try {
      (document.activeElement as HTMLElement).blur();
      fireEvent.keyDown(document.body, { key: "Escape" });
      expect(screen.getByRole("dialog")).toBeInTheDocument();
    } finally {
      document.body.removeEventListener("keydown", taken);
    }
  });

  it("takes Tab from the page into the sheet", () => {
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: q === KIND_INFO_SHEET,
      addEventListener() {},
      removeEventListener() {},
    }));
    render(<KindSwitch kind="build" onChange={vi.fn()} />);
    const dialog = open();
    (document.activeElement as HTMLElement).blur();
    fireEvent.keyDown(document.body, { key: "Tab" });
    expect(
      within(dialog).getByRole("button", { name: en.kindInfoClose }),
    ).toHaveFocus();
  });

  it("keeps the focus in the panel as it turns from popover to sheet and back", () => {
    let narrow = false;
    const listeners = new Set<() => void>();
    vi.stubGlobal("matchMedia", (q: string) => ({
      get matches() {
        return q === KIND_INFO_SHEET && narrow;
      },
      addEventListener(_: string, fn: () => void) {
        listeners.add(fn);
      },
      removeEventListener(_: string, fn: () => void) {
        listeners.delete(fn);
      },
    }));
    const flip = (to: boolean) => {
      narrow = to;
      act(() => listeners.forEach((fn) => fn()));
    };
    const { container } = render(
      <KindSwitch kind="build" onChange={vi.fn()} />,
    );
    open();
    fireEvent.click(tab(en.kindInfoTabSpec));
    flip(true);
    let dialog = screen.getByRole("dialog");
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(container).toHaveAttribute("inert");
    expect(tab(en.kindInfoTabSpec)).toHaveAttribute("aria-selected", "true");
    expect(tab(en.kindInfoTabSpec)).toHaveFocus();
    flip(false);
    dialog = screen.getByRole("dialog");
    expect(dialog).not.toHaveAttribute("aria-modal");
    expect(container).not.toHaveAttribute("inert");
    expect(tab(en.kindInfoTabSpec)).toHaveFocus();
  });

  it("closes as the focus moves on out of the popover, not on a focus going nowhere", () => {
    render(
      <>
        <KindSwitch kind="build" onChange={vi.fn()} />
        <input aria-label="field" />
      </>,
    );
    const dialog = open();
    const close = within(dialog).getByRole("button", {
      name: en.kindInfoClose,
    });
    // Within the row: the (i) is inside.
    fireEvent.focusOut(close, {
      relatedTarget: screen.getByRole("button", { name: en.kindInfoOpen }),
    });
    expect(screen.getByRole("dialog")).toBe(dialog);
    fireEvent.focusOut(close, { relatedTarget: null });
    expect(screen.getByRole("dialog")).toBe(dialog);
    // Tab onto the field (jsdom's own focusout carries no relatedTarget).
    const field = screen.getByLabelText("field");
    field.focus();
    fireEvent.focusOut(close, { relatedTarget: field });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(field).toHaveFocus();
  });

  it("opens while the kind tabs are disabled", () => {
    render(<KindSwitch kind="build" disabled onChange={vi.fn()} />);
    expect(screen.getByRole("tab", { name: en.kindBuild })).toBeDisabled();
    expect(screen.getByRole("button", { name: en.kindInfoOpen })).toBeEnabled();
    expect(open()).toBeInTheDocument();
  });

  it("starts over at Overview without a selection when reopened", () => {
    render(<KindSwitch kind="spec" onChange={vi.fn()} />);
    open();
    fireEvent.click(tab(en.kindInfoTabOrch));
    fireEvent.click(box("review"));
    expect(box("review")).toHaveAttribute("aria-pressed", "true");
    fireEvent.click(screen.getByRole("button", { name: en.kindInfoClose }));
    expect(screen.queryByRole("dialog")).toBeNull();
    open();
    expect(tab(en.kindInfoTabOrder)).toHaveAttribute("aria-selected", "true");
    expect(
      panel().querySelectorAll('.knode[aria-pressed="true"]'),
    ).toHaveLength(0);
  });
});
