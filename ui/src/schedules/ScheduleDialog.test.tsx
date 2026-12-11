import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { AgentCatalog, Schedule, SchedulePreview } from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { formatDateTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import { catalog as base, project, schedule } from "../test/schedules";
import { PARSE_DELAY_MS, PROMPT_MAX, ScheduleDialog } from "./ScheduleDialog";

const en = resources.en.schedules;
const ENSP = String.fromCharCode(0x2002);
const SEP = `${ENSP}${en.separator}${ENSP}`;

const catalog: AgentCatalog = {
  ...base,
  providers: [
    {
      ...base.providers[0],
      efforts: ["low", "high"],
      defaultEffort: "high",
      compositions: [
        {
          id: "orchestrated",
          available: true,
          orchestrator: { name: "orchestrator", model: "claude-opus-5-5" },
          subagents: [{ name: "search", model: "claude-haiku-5-5" }],
        },
      ],
    },
  ],
};

const projects = [
  project("pa", "flow", "trick77/flow"),
  project("pb", "ship", "trick77/ship"),
  project("pc", "rir-ip", "ipverse/rir-ip"),
  project("pd", "asn-ip", "ipverse/asn-ip"),
  project("pe", "notes"),
];

const preview = (over: Partial<SchedulePreview> = {}): SchedulePreview => ({
  interval: "once a day, early",
  template: "~ 5~7 * * *",
  cron: "12 6 * * *",
  timeZone: "Europe/Zurich",
  summary: "Daily at 06:12",
  nextRuns: [
    "2030-01-15T05:12:00Z",
    "2030-01-16T05:12:00Z",
    "2030-01-17T05:12:00Z",
  ],
  ...over,
});

const PARSE = "POST /api/schedules/parse";

function renderDialog(
  routes: Record<string, Answer | Answer[]>,
  edited?: Schedule,
) {
  const calls = routeFetch({
    "GET /api/agents": json(200, catalog),
    ...routes,
  });
  const onSaved = vi.fn<(s: Schedule) => void>();
  const onClose = vi.fn();
  render(
    <ScheduleDialog
      schedule={edited}
      projects={projects}
      onSaved={onSaved}
      onClose={onClose}
    />,
  );
  const sent = (method: string) => calls.filter((c) => c.method === method);
  return { calls, sent, onSaved, onClose };
}

// ready waits for the catalog: the pickers are there.
const ready = () => screen.findByRole("button", { name: /^Model: / });

const field = (label: string) => screen.getByLabelText(label);
const type = (label: string, value: string) =>
  fireEvent.change(field(label), { target: { value } });
const box = (name: RegExp) => screen.getByRole("checkbox", { name });
const names = () =>
  screen
    .getAllByRole("checkbox")
    .map((c) => c.closest("label")!.querySelector(".nm")!.textContent);
const save = (name: string = en.create) => screen.getByRole("button", { name });

// The When field rests on a timer. Only that timer is faked, and only while
// nothing is awaited: Testing Library's waits run on the real ones.
const fakeRest = () =>
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
const typeWhen = (value: string) => type(en.when, value);

// when types the When text and lets its rest pass: the text is read.
const when = (value: string) => {
  fakeRest();
  typeWhen(value);
  act(() => vi.advanceTimersByTime(PARSE_DELAY_MS));
  vi.useRealTimers();
};

describe("ScheduleDialog", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    window.localStorage.clear();
    act(() => resetCatalog());
  });

  it("filters the projects by name and repository and selects those shown", async () => {
    renderDialog({});
    const group = screen.getByRole("group", { name: en.projects });
    expect(names()).toEqual(["flow", "ship", "rir-ip", "asn-ip", "notes"]);
    expect(group.parentElement).toHaveTextContent("0 of 5 selected");
    expect(group).toHaveTextContent(en.pickOne);
    expect(
      box(/^rir-ip/)
        .closest("label")!
        .querySelector(".repo"),
    ).toHaveTextContent("ipverse/rir-ip");
    expect(box(/^notes/).closest("label")).toHaveTextContent(en.noRepo);

    fireEvent.click(box(/^ship/));
    expect(group.parentElement).toHaveTextContent("1 of 5 selected");

    // By owner: the repositories' names count too.
    fireEvent.change(screen.getByRole("textbox", { name: en.filterLabel }), {
      target: { value: "IPVERSE/" },
    });
    expect(names()).toEqual(["rir-ip", "asn-ip"]);
    fireEvent.click(
      within(group).getByRole("button", { name: "Select 2 shown" }),
    );
    expect(group.parentElement).toHaveTextContent("3 of 5 selected");
    // The line below names what is selected, hidden ones too.
    expect(group.querySelector(".sch-picker-sum")).toHaveTextContent(
      "ship, rir-ip, asn-ip",
    );

    // By project name.
    fireEvent.change(screen.getByRole("textbox", { name: en.filterLabel }), {
      target: { value: "asn" },
    });
    expect(names()).toEqual(["asn-ip"]);
    fireEvent.click(within(group).getByRole("button", { name: en.clearShown }));
    expect(group.parentElement).toHaveTextContent("2 of 5 selected");

    fireEvent.change(screen.getByRole("textbox", { name: en.filterLabel }), {
      target: { value: "zzz" },
    });
    expect(screen.queryAllByRole("checkbox")).toHaveLength(0);
    expect(within(group).getByText(en.noMatch)).toBeInTheDocument();
    expect(
      within(group).getByRole("button", { name: "Select 0 shown" }),
    ).toBeDisabled();

    // The filter cleared: the selected ones come first.
    fireEvent.change(screen.getByRole("textbox", { name: en.filterLabel }), {
      target: { value: "" },
    });
    expect(names()).toEqual(["ship", "rir-ip", "flow", "asn-ip", "notes"]);
    expect(box(/^ship/)).toBeChecked();
    expect(box(/^flow/)).not.toBeChecked();

    fireEvent.click(within(group).getByRole("button", { name: en.selectAll }));
    expect(group.parentElement).toHaveTextContent("5 of 5 selected");
    fireEvent.click(within(group).getByRole("button", { name: en.clear }));
    expect(group.parentElement).toHaveTextContent("0 of 5 selected");
    await ready();
  });

  it("offers models without compositions, and no mode while auto is the only one", async () => {
    renderDialog({});
    fireEvent.click(await ready());
    const models = within(screen.getByRole("menu")).getAllByRole(
      "menuitemradio",
    );
    expect(models).toHaveLength(2);
    expect(models[0]).toHaveTextContent("Opus 5.5");
    expect(models[1]).toHaveTextContent("Haiku 5.5");
    expect(screen.getByRole("menu")).not.toHaveTextContent(/orchestrated/i);
    fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" });

    // Plan never runs a schedule, which leaves auto: nothing to pick.
    expect(screen.queryByRole("button", { name: /^Mode: / })).toBeNull();
    expect(screen.queryByText(en.mode)).toBeNull();
  });

  it("reads the When text once it rests, with one request", async () => {
    const { sent } = renderDialog({ [PARSE]: json(200, preview()) });
    await ready();
    fakeRest();
    typeWhen("once");
    act(() => vi.advanceTimersByTime(PARSE_DELAY_MS - 1));
    typeWhen("once a day");
    act(() => vi.advanceTimersByTime(PARSE_DELAY_MS - 1));
    typeWhen("  once a day, early ");
    expect(screen.getByText(en.previewLoading)).toBeInTheDocument();
    act(() => vi.advanceTimersByTime(PARSE_DELAY_MS - 1));
    expect(sent("POST")).toHaveLength(0);
    act(() => vi.advanceTimersByTime(1));
    expect(sent("POST")).toHaveLength(1);
    expect(sent("POST")[0].body).toEqual({ interval: "once a day, early" });
    // Nothing more is read while the text stays.
    act(() => vi.advanceTimersByTime(10 * PARSE_DELAY_MS));
    expect(sent("POST")).toHaveLength(1);
    vi.useRealTimers();

    const slot = await screen.findByText(/Daily at 06:12/);
    expect(slot.closest(".sch-preview")).toHaveTextContent(
      `Daily at 06:12${SEP}Europe/Zurich`,
      { normalizeWhitespace: false },
    );
    const runs = preview().nextRuns.map((r) => formatDateTime(new Date(r)));
    expect(slot.closest(".sch-preview")).toHaveTextContent(
      `Next: ${runs.join(SEP)}`,
      { normalizeWhitespace: false },
    );
    expect(sent("POST")).toHaveLength(1);

    // Emptied: nothing to read, nothing shown.
    when(" ");
    expect(screen.queryByText(/Daily at 06:12/)).toBeNull();
    expect(sent("POST")).toHaveLength(1);
  });

  it("draws another slot on request", async () => {
    const { sent } = renderDialog({
      [PARSE]: [
        json(200, preview()),
        json(200, preview({ cron: "41 5 * * *", summary: "Daily at 05:41" })),
      ],
    });
    await ready();
    when("once a day, early");
    await screen.findByText(/Daily at 06:12/);
    fireEvent.click(screen.getByRole("button", { name: en.anotherSlot }));
    expect(await screen.findByText(/Daily at 05:41/)).toBeInTheDocument();
    expect(screen.queryByText(/Daily at 06:12/)).toBeNull();
    expect(sent("POST").map((c) => c.body)).toEqual([
      { interval: "once a day, early" },
      { interval: "once a day, early" },
    ]);
  });

  it("drops the answer to a text that was changed since", async () => {
    let late!: (r: Response) => void;
    const first = new Promise<Response>((res) => (late = res));
    const calls: unknown[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        if (String(input) === "/api/agents") return json(200, catalog);
        calls.push(JSON.parse(String(init?.body)));
        return calls.length === 1
          ? first
          : json(200, preview({ summary: "Weekly on Monday at 08:27" }));
      }),
    );
    render(
      <ScheduleDialog
        projects={projects}
        onSaved={vi.fn()}
        onClose={vi.fn()}
      />,
    );
    await ready();
    when("daily");
    await waitFor(() => expect(calls).toHaveLength(1));
    when("weekly");
    expect(await screen.findByText(/Weekly on Monday/)).toBeInTheDocument();
    await act(async () => late(json(200, preview())));
    expect(screen.queryByText(/Daily at 06:12/)).toBeNull();
    expect(screen.getByText(/Weekly on Monday/)).toBeInTheDocument();
  });

  it("says why a text could not be read, by its code", async () => {
    renderDialog({
      [PARSE]: [
        json(400, { code: "invalid_request", field: "interval" }),
        json(503, { code: "provider_unavailable", field: "interval" }),
        json(503, { code: "provider_unavailable" }),
        json(422, { code: "schedule_too_often", field: "interval" }),
        json(400, { code: "invalid_request", field: "timeZone" }),
      ],
    });
    await ready();
    const fails = async (text: string, sentence: string) => {
      when(text);
      const err = await screen.findByText(sentence);
      expect(err).toHaveClass("err");
      expect(field(en.when)).toBeInvalid();
      expect(save()).toBeDisabled();
    };
    await fails("gibberish", resources.en.errors.invalid_request);
    // No helper model on the server: its own sentence.
    await fails("daily", en.noHelper);
    await fails("daily at 6", resources.en.errors.provider_unavailable);
    await fails("every minute", resources.en.errors.schedule_too_often);
    // The profile's time zone cannot be used: its own sentence too.
    await fails("every day", en.invalidTimeZone);
  });

  it("creates with the text and the slot shown", async () => {
    const made = schedule({ id: "new" });
    const { sent, onSaved } = renderDialog({
      [PARSE]: json(200, preview()),
      "POST /api/schedules": json(201, made),
    });
    await ready();
    expect(save()).toBeDisabled();
    type(en.name, "  Versions ");
    fireEvent.click(box(/^ship/));
    fireEvent.click(box(/^flow/));
    type(en.prompt, " Check the versions. ");
    expect(screen.getByText(`19 / 4'000`)).toBeInTheDocument();
    expect(save()).toBeDisabled();
    when("once a day, early");
    await screen.findByText(/Daily at 06:12/);
    expect(save()).toBeEnabled();
    fireEvent.click(save());
    await waitFor(() => expect(onSaved).toHaveBeenCalledWith(made));
    const posts = sent("POST").filter((c) => c.url === "/api/schedules");
    expect(posts).toHaveLength(1);
    expect(posts[0].body).toEqual({
      name: "Versions",
      prompt: "Check the versions.",
      // In the projects' order, not the order picked.
      projectIds: ["pa", "pb"],
      provider: "claude",
      claudeAuth: "subscription_token",
      model: "claude-opus-5-5",
      effort: "high",
      mode: "auto",
      interval: "once a day, early",
      template: "~ 5~7 * * *",
      cron: "12 6 * * *",
    });
  });

  it("leaves the name out when empty and sends what was picked", async () => {
    const { sent, onSaved } = renderDialog({
      [PARSE]: json(200, preview()),
      "POST /api/schedules": json(201, schedule()),
    });
    fireEvent.click(await ready());
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Haiku 5.5/ }));
    fireEvent.click(screen.getByRole("button", { name: /^Effort: / }));
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Low/ }));
    fireEvent.click(box(/^notes/));
    type(en.prompt, "Do it.");
    when("once a day, early");
    await screen.findByText(/Daily at 06:12/);
    fireEvent.click(save());
    await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(1));
    const body = sent("POST").find((c) => c.url === "/api/schedules")!
      .body as Record<string, unknown>;
    expect(body).not.toHaveProperty("name");
    expect(body).toMatchObject({
      model: "claude-haiku-5-5",
      effort: "low",
      mode: "auto",
      projectIds: ["pe"],
    });
  });

  it("limits the prompt", async () => {
    renderDialog({ [PARSE]: json(200, preview()) });
    await ready();
    fireEvent.click(box(/^flow/));
    when("once a day, early");
    await screen.findByText(/Daily at 06:12/);
    type(en.prompt, "x".repeat(PROMPT_MAX));
    expect(screen.getByText(`4'000 / 4'000`)).not.toHaveClass("over");
    expect(save()).toBeEnabled();
    type(en.prompt, "x".repeat(PROMPT_MAX + 1));
    expect(screen.getByText(`4'001 / 4'000`)).toHaveClass("over");
    expect(field(en.prompt)).toBeInvalid();
    expect(save()).toBeDisabled();
  });

  it("puts a refused field's sentence under it", async () => {
    const { onSaved } = renderDialog({
      [PARSE]: json(200, preview()),
      "POST /api/schedules": [
        json(400, { code: "invalid_request", field: "projectIds" }),
        json(400, { code: "invalid_request", field: "cron" }),
        json(503, { code: "provider_unavailable", field: "interval" }),
        json(400, { code: "invalid_request", field: "timeZone" }),
        json(500, { code: "internal" }),
      ],
    });
    await ready();
    fireEvent.click(box(/^flow/));
    type(en.prompt, "Do it.");
    when("once a day, early");
    await screen.findByText(/Daily at 06:12/);

    fireEvent.click(save());
    expect(await screen.findByText(en.invalidProjects)).toHaveAttribute(
      "role",
      "alert",
    );
    // The form stays as it was, to be sent again.
    expect(save()).toBeEnabled();
    expect(field(en.prompt)).toHaveValue("Do it.");

    fireEvent.click(save());
    expect(await screen.findByText(en.invalidInterval)).toBeInTheDocument();
    expect(screen.queryByText(en.invalidProjects)).toBeNull();
    expect(field(en.when)).toBeInvalid();

    // The text itself refused at save: said like a failed read.
    fireEvent.click(save());
    expect(await screen.findByText(en.noHelper)).toBeInTheDocument();
    expect(save()).toBeDisabled();

    // The profile's time zone refused at save: under the When field too.
    when("once a day, late");
    await screen.findByText(/Daily at 06:12/);
    fireEvent.click(save());
    expect(await screen.findByText(en.invalidTimeZone)).toHaveClass("err");
    expect(field(en.when)).toBeInvalid();

    // No field: the failure in a line above the buttons.
    when("once a day");
    await screen.findByText(/Daily at 06:12/);
    fireEvent.click(save());
    expect(await screen.findByText(resources.en.errors.internal)).toHaveClass(
      "page-error",
    );
    expect(onSaved).not.toHaveBeenCalled();
  });

  it("edits: keeps the slot while the text stays, sends only what changed", async () => {
    const edited = schedule({
      name: "Versions",
      projectIds: ["pb", "gone"],
      model: "claude-haiku-5-5",
      effort: "low",
    });
    const saved = { ...edited, name: "Agent versions" };
    const { sent, onSaved } = renderDialog(
      { "PATCH /api/schedules/sc1": json(200, saved) },
      edited,
    );
    await screen.findByRole("button", { name: "Model: Haiku 5.5" });
    expect(screen.getByRole("dialog", { name: en.editTitle })).toBeVisible();
    expect(field(en.name)).toHaveValue("Versions");
    expect(field(en.prompt)).toHaveValue("Check the versions.");
    expect(field(en.when)).toHaveValue("once a day, early");
    expect(screen.getByRole("button", { name: "Effort: Low" })).toBeVisible();
    expect(screen.queryByRole("button", { name: /^Mode: / })).toBeNull();
    // Its projects first; the deleted one is not among them.
    expect(names()[0]).toBe("ship");
    expect(box(/^ship/)).toBeChecked();
    // Its own slot, with nothing read.
    const slot = screen.getByText(/Daily at 06:12/).closest(".sch-preview")!;
    expect(slot).toHaveTextContent(
      `Next: ${formatDateTime(new Date("2030-01-15T05:12:00Z"))}`,
    );

    // The text changed and put back: still its own slot, nothing read.
    fakeRest();
    typeWhen("once a day");
    typeWhen("once a day, early");
    act(() => vi.advanceTimersByTime(10 * PARSE_DELAY_MS));
    vi.useRealTimers();
    expect(screen.getByText(/Daily at 06:12/)).toBeInTheDocument();
    expect(sent("POST")).toHaveLength(0);

    type(en.name, "Agent versions");
    fireEvent.click(save(en.save));
    await waitFor(() => expect(onSaved).toHaveBeenCalledWith(saved));
    expect(sent("PATCH")).toHaveLength(1);
    // The deleted project leaves the list with the save.
    expect(sent("PATCH")[0].body).toEqual({
      name: "Agent versions",
      projectIds: ["pb"],
    });
  });

  it("edits: a new text or another slot goes with its slot", async () => {
    const edited = schedule();
    const drawn = preview({
      interval: "weekly",
      template: "~ 8~9 * * 1",
      cron: "27 8 * * 1",
      summary: "Weekly on Monday at 08:27",
    });
    const { sent, onSaved } = renderDialog(
      {
        [PARSE]: json(200, drawn),
        "PATCH /api/schedules/sc1": json(200, edited),
      },
      edited,
    );
    await ready();
    when("weekly");
    expect(save(en.save)).toBeDisabled();
    await screen.findByText(/Weekly on Monday/);
    type(en.prompt, "Check again.");
    fireEvent.click(save(en.save));
    await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(1));
    expect(sent("PATCH")[0].body).toEqual({
      prompt: "Check again.",
      interval: "weekly",
      template: "~ 8~9 * * 1",
      cron: "27 8 * * 1",
    });
  });

  it("edits: another slot of the same text is sent too", async () => {
    const edited = schedule();
    const drawn = preview({ cron: "41 5 * * *", summary: "Daily at 05:41" });
    const { sent, onSaved } = renderDialog(
      {
        [PARSE]: json(200, drawn),
        "PATCH /api/schedules/sc1": json(200, edited),
      },
      edited,
    );
    await ready();
    fireEvent.click(screen.getByRole("button", { name: en.anotherSlot }));
    await screen.findByText(/Daily at 05:41/);
    expect(sent("POST")[0].body).toEqual({ interval: "once a day, early" });
    fireEvent.click(save(en.save));
    await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(1));
    expect(sent("PATCH")[0].body).toEqual({
      interval: "once a day, early",
      template: "~ 5~7 * * *",
      cron: "41 5 * * *",
    });
  });

  it("says under the name that Flow writes one when it is left empty", async () => {
    renderDialog({});
    await ready();
    expect(field(en.name)).toHaveAccessibleDescription(en.nameHint);
  });

  it("edits: says the name Flow wrote under the empty field", async () => {
    const edited = schedule({ name: "Bump deps", nameSource: "helper" });
    renderDialog({}, edited);
    await ready();
    expect(field(en.name)).toHaveValue("");
    expect(field(en.name)).toHaveAccessibleDescription(
      en.nameHintWritten.replace("{{name}}", "Bump deps"),
    );
  });

  it("edits: an owner's name gets the plain hint", async () => {
    const edited = schedule({ name: "Mine", nameSource: "owner" });
    renderDialog({}, edited);
    await ready();
    expect(field(en.name)).toHaveValue("Mine");
    expect(field(en.name)).toHaveAccessibleDescription(en.nameHint);
  });

  it("offers no scratch project", async () => {
    const calls = routeFetch({ "GET /api/agents": json(200, catalog) });
    render(
      <ScheduleDialog
        projects={[
          ...projects,
          { ...project("ps", "scratch"), kind: "scratch" },
        ]}
        onSaved={vi.fn()}
        onClose={vi.fn()}
      />,
    );
    await ready();
    expect(calls.length).toBeGreaterThan(0);
    expect(screen.getAllByRole("checkbox")).toHaveLength(projects.length);
    expect(screen.queryByRole("checkbox", { name: /scratch/ })).toBeNull();
  });

  it("edits: a scratch project the schedule runs in stays, to be taken out", async () => {
    const edited = schedule({ projectIds: ["pa", "ps"] });
    routeFetch({ "GET /api/agents": json(200, catalog) });
    render(
      <ScheduleDialog
        schedule={edited}
        projects={[
          ...projects,
          { ...project("ps", "scratch"), kind: "scratch" },
        ]}
        onSaved={vi.fn()}
        onClose={vi.fn()}
      />,
    );
    await ready();
    expect(box(/scratch/)).toBeChecked();
    // Taken out it is gone: Select all cannot bring it back.
    fireEvent.click(box(/scratch/));
    expect(screen.queryByRole("checkbox", { name: /scratch/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: en.selectAll }));
    expect(screen.queryByRole("checkbox", { name: /scratch/ })).toBeNull();
    expect(screen.getAllByRole("checkbox")).toHaveLength(projects.length);
  });

  it("says why the list is empty when every project is a scratch one", async () => {
    routeFetch({ "GET /api/agents": json(200, catalog) });
    render(
      <ScheduleDialog
        projects={[{ ...project("ps", "scratch"), kind: "scratch" }]}
        onSaved={vi.fn()}
        onClose={vi.fn()}
      />,
    );
    expect(await screen.findByText(en.onlyScratch)).toBeInTheDocument();
  });

  it("edits: a rename elsewhere while open does not clear the name on save", async () => {
    const edited = schedule({ name: "Bump deps", nameSource: "helper" });
    const calls = routeFetch({
      "GET /api/agents": json(200, catalog),
      "PATCH /api/schedules/sc1": json(200, edited),
    });
    const props = { projects, onSaved: vi.fn(), onClose: vi.fn() };
    const { rerender } = render(
      <ScheduleDialog schedule={edited} {...props} />,
    );
    await ready();
    rerender(
      <ScheduleDialog
        schedule={{ ...edited, name: "Mine", nameSource: "owner" }}
        {...props}
      />,
    );
    fireEvent.change(field(en.prompt), { target: { value: "Another prompt" } });
    fireEvent.click(save(en.save));
    await waitFor(() =>
      expect(calls.filter((c) => c.method === "PATCH")).toHaveLength(1),
    );
    const sentBody = calls.find((c) => c.method === "PATCH")?.body as
      Record<string, unknown> | undefined;
    expect(sentBody).toBeDefined();
    expect(sentBody).not.toHaveProperty("name");
  });

  it("a refused name's error goes once the name is typed again", async () => {
    renderDialog({
      [PARSE]: json(200, preview()),
      "POST /api/schedules": json(400, {
        code: "invalid_request",
        field: "name",
      }),
    });
    await ready();
    fireEvent.click(box(/^flow/));
    type(en.prompt, "Do it.");
    when("once a day, early");
    await screen.findByText(/Daily at 06:12/);
    fireEvent.click(save());
    expect(await screen.findByText(en.invalidName)).toBeInTheDocument();
    fireEvent.change(field(en.name), { target: { value: "Clean" } });
    expect(screen.queryByText(en.invalidName)).toBeNull();
    expect(field(en.name)).toHaveAccessibleDescription(en.nameHint);
  });

  it.each(["prompt", "helper"] as const)(
    "edits: a name written from the %s shows empty and is not sent",
    async (nameSource) => {
      const edited = schedule({ name: "Check the versions", nameSource });
      const { sent, onSaved, onClose } = renderDialog(
        { "PATCH /api/schedules/sc1": json(200, edited) },
        edited,
      );
      await ready();
      expect(field(en.name)).toHaveValue("");
      expect(field(en.name)).toHaveAttribute("placeholder", en.namePlaceholder);
      // Nothing changed: the empty field is no change of the name.
      fireEvent.click(save(en.save));
      expect(onClose).toHaveBeenCalledTimes(1);
      expect(sent("PATCH")).toHaveLength(0);

      type(en.prompt, "Check again.");
      fireEvent.click(save(en.save));
      await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(1));
      expect(sent("PATCH")[0].body).toEqual({ prompt: "Check again." });
    },
  );

  it("edits: a name typed over one Flow wrote is sent", async () => {
    const edited = schedule({
      name: "Check the versions",
      nameSource: "helper",
    });
    const { sent, onSaved } = renderDialog(
      { "PATCH /api/schedules/sc1": json(200, edited) },
      edited,
    );
    await ready();
    type(en.name, " Versions ");
    fireEvent.click(save(en.save));
    await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(1));
    expect(sent("PATCH")[0].body).toEqual({ name: "Versions" });
  });

  it("edits: an owner's name shows, and cleared it is sent empty", async () => {
    const edited = schedule({ name: "Versions", nameSource: "owner" });
    const { sent, onSaved } = renderDialog(
      { "PATCH /api/schedules/sc1": json(200, edited) },
      edited,
    );
    await ready();
    expect(field(en.name)).toHaveValue("Versions");
    type(en.name, "");
    fireEvent.click(save(en.save));
    await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(1));
    expect(sent("PATCH")[0].body).toEqual({ name: "" });
  });

  it("edits: closes without a request when nothing changed", async () => {
    const { sent, onSaved, onClose } = renderDialog({}, schedule());
    await ready();
    fireEvent.click(save(en.save));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onSaved).not.toHaveBeenCalled();
    expect(sent("PATCH")).toHaveLength(0);
  });

  it("closes on Cancel and Escape", async () => {
    const { onClose } = renderDialog({});
    await ready();
    fireEvent.click(screen.getByRole("button", { name: en.cancel }));
    fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it("says when no agent can run it", async () => {
    routeFetch({
      "GET /api/agents": json(200, {
        ...catalog,
        providers: [{ ...catalog.providers[0], available: false }],
      }),
    });
    render(
      <ScheduleDialog
        projects={projects}
        onSaved={vi.fn()}
        onClose={vi.fn()}
      />,
    );
    expect(await screen.findByText(en.noAgent)).toBeInTheDocument();
    expect(save()).toBeDisabled();
  });
});
