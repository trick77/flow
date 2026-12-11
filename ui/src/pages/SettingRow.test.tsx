import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { useState } from "react";

import { updateProfile } from "../api";
import type { Profile } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import { SettingRow } from "./SettingRow";

const en = resources.en.settings;
const errors = resources.en.errors;

// NameRow is a git name row as the Settings page wires one: it saves only
// its own field and shows what the server answered.
function NameRow() {
  const [saved, setSaved] = useState("Jan");
  return (
    <SettingRow
      label="Git name"
      value={saved === "" ? en.notSet : saved}
      tone={saved === "" ? "muted" : undefined}
      hint="Used for commits."
      saved={saved}
      dirty={(d) => d.trim() !== saved}
      save={(d) =>
        updateProfile({ gitName: d }).then((p) => setSaved(p.gitName))
      }
      slot="test-gitName-save"
      fieldError={(f) =>
        f.field === "gitName" ? "That name is refused." : undefined
      }
    >
      {({ draft, set, inputId, hintId, invalid }) => (
        <input
          id={inputId}
          className="input"
          value={draft}
          aria-describedby={hintId}
          aria-invalid={invalid === "gitName" || undefined}
          onChange={(e) => set(e.target.value)}
        />
      )}
    </SettingRow>
  );
}

async function renderRow(patch: Answer | Answer[] = []) {
  const calls = routeFetch({ "PATCH /api/profile": patch });
  await act(async () => {
    render(
      <>
        <NameRow />
        <Notifications />
      </>,
    );
  });
  return calls;
}

const row = () => screen.getByRole("group", { name: "Git name" });
const head = () => within(row()).getByRole("button", { expanded: false });
const open = () => {
  fireEvent.click(within(row()).getByRole("button", { name: /^Git name/ }));
  return within(row()).getByLabelText("Git name");
};
const save = () =>
  act(async () => {
    fireEvent.click(within(row()).getByRole("button", { name: en.save }));
  });

afterEach(() => {
  vi.unstubAllGlobals();
  act(() => resetNotices());
});

describe("SettingRow", () => {
  it("shows the value in one line, the editor closed", async () => {
    await renderRow();
    expect(head()).toHaveTextContent("Jan");
    expect(head()).toHaveAttribute("aria-expanded", "false");
    expect(within(row()).queryByRole("textbox")).toBeNull();
    expect(screen.queryByText("Used for commits.")).toBeNull();
  });

  it("opens the editor with the stored value and its hint on a click", async () => {
    await renderRow();
    const input = open();
    const toggle = within(row()).getByRole("button", { name: /^Git name/ });
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(
      document.getElementById(toggle.getAttribute("aria-controls")!),
    ).toContainElement(input);
    expect(input).toHaveValue("Jan");
    expect(input).toHaveAccessibleDescription("Used for commits.");
    expect(within(row()).getByRole("button", { name: en.save })).toBeDisabled();
  });

  it("saves only its field and closes", async () => {
    const calls = await renderRow(
      json(200, { gitName: "Jan Muster" } as Profile),
    );
    fireEvent.change(open(), { target: { value: "Jan Muster" } });
    await save();
    expect(calls).toEqual([
      {
        method: "PATCH",
        url: "/api/profile",
        body: { gitName: "Jan Muster" },
      },
    ]);
    expect(head()).toHaveTextContent("Jan Muster");
    expect(within(row()).queryByRole("textbox")).toBeNull();
  });

  it("restores the stored value on Cancel and closes", async () => {
    const calls = await renderRow();
    fireEvent.change(open(), { target: { value: "Someone else" } });
    fireEvent.click(within(row()).getByRole("button", { name: en.cancel }));
    expect(within(row()).queryByRole("textbox")).toBeNull();
    expect(head()).toHaveTextContent("Jan");
    expect(open()).toHaveValue("Jan");
    expect(calls).toHaveLength(0);
  });

  it("keeps the draft when closed by its header", async () => {
    await renderRow();
    fireEvent.change(open(), { target: { value: "Draft" } });
    fireEvent.click(within(row()).getByRole("button", { name: /^Git name/ }));
    expect(within(row()).queryByRole("textbox")).toBeNull();
    expect(open()).toHaveValue("Draft");
  });

  it("stays open with the refusal at its field, a notice for any other failure", async () => {
    await renderRow([
      json(400, { code: "invalid_request", field: "gitName" }),
      json(500, { code: "internal" }),
    ]);
    const input = open();
    fireEvent.change(input, { target: { value: "Bad" } });
    await save();
    expect(input).toBeInTheDocument();
    expect(input).toHaveValue("Bad");
    expect(input).toHaveAttribute("aria-invalid", "true");
    expect(within(row()).getByRole("alert")).toHaveTextContent(
      "That name is refused.",
    );
    // An edit takes the refusal down.
    fireEvent.change(input, { target: { value: "Bad again" } });
    expect(screen.queryByRole("alert")).toBeNull();
    await save();
    expect(input).toBeInTheDocument();
    expect(within(row()).queryByRole("alert")).toBeNull();
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
  });

  it("holds Cancel and the header while a save runs", async () => {
    let release: (r: Response) => void = () => {};
    await renderRow(
      () =>
        new Promise<Response>((r) => {
          release = r;
        }) as unknown as Response,
    );
    fireEvent.change(open(), { target: { value: "Bad" } });
    await save();
    const toggle = within(row()).getByRole("button", { name: /^Git name/ });
    const cancel = within(row()).getByRole("button", { name: en.cancel });
    expect(toggle).toBeDisabled();
    expect(cancel).toBeDisabled();
    fireEvent.click(cancel);
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    await act(async () => {
      release(json(500, { code: "internal" }));
    });
    // The failure lands on the row still open, its draft kept.
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
    expect(within(row()).getByLabelText("Git name")).toHaveValue("Bad");
    expect(cancel).toBeEnabled();
    expect(toggle).toBeEnabled();
  });

  it("sends nothing on Enter while nothing changed", async () => {
    const calls = await renderRow();
    const input = open();
    await act(async () => {
      fireEvent.submit(input.closest("form")!);
    });
    expect(calls).toHaveLength(0);
  });
});
