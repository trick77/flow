import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { useState } from "react";

import { updateProfile } from "../api";
import type { Profile } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import { SettingRow } from "./SettingRow";

const en = resources.en.settings;

// NameRow is a git name row as the Settings page wires one: it saves only
// its own field and shows what the server answered.
function NameRow() {
  const [saved, setSaved] = useState("Jan");
  return (
    <SettingRow
      label="Git name"
      value={saved === "" ? en.notSet : saved}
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
      {({ draft, set, inputId, invalid }) => (
        <input
          id={inputId}
          className="input"
          value={draft}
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

  it("restores the stored value on Cancel", async () => {
    const calls = await renderRow();
    fireEvent.change(open(), { target: { value: "Someone else" } });
    fireEvent.click(within(row()).getByRole("button", { name: en.cancel }));
    expect(open()).toHaveValue("Jan");
    expect(calls).toHaveLength(0);
  });

  it("stays open with the draft and the refusal at its field", async () => {
    await renderRow(json(400, { code: "invalid_request", field: "gitName" }));
    const input = open();
    fireEvent.change(input, { target: { value: "Bad" } });
    await save();
    expect(input).toHaveValue("Bad");
    expect(input).toHaveAttribute("aria-invalid", "true");
    expect(within(row()).getByRole("alert")).toHaveTextContent(
      "That name is refused.",
    );
  });
});
