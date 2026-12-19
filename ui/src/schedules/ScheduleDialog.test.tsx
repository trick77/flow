import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { Effort, Schedule, SchedulePreview } from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { resources } from "../i18n/resources";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import { catalog, project, schedule } from "../test/schedules";
import { PARSE_DELAY_MS, ScheduleDialog } from "./ScheduleDialog";

const en = resources.en.schedules;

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
  nextRuns: ["2030-01-15T05:12:00Z"],
  ...over,
});

const PARSE = "POST /api/schedules/parse";

// leveled is the catalog with an agent that names efforts: still no effort
// is offered, every schedule runs on its model's default.
const leveled = {
  ...catalog,
  providers: catalog.providers.map((p) => ({
    ...p,
    efforts: ["low", "medium", "high", "xhigh", "max"] as Effort[],
    defaultEffort: "high" as const,
  })),
};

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
  const props = { projects, onSaved, onClose };
  const { rerender } = render(<ScheduleDialog schedule={edited} {...props} />);
  const sent = (method: string) => calls.filter((c) => c.method === method);
  return { calls, sent, onSaved, onClose, rerender, props };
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

// when types the When text and lets its rest pass: the text is read.
const when = (value: string) => {
  fakeRest();
  type(en.when, value);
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
    fireEvent.click(box(/^ship/));
    fireEvent.change(screen.getByRole("textbox", { name: en.filterLabel }), {
      target: { value: "IPVERSE/" },
    });
    expect(names()).toEqual(["rir-ip", "asn-ip"]);
    fireEvent.click(
      within(group).getByRole("button", { name: "Select 2 shown" }),
    );
    expect(group.parentElement).toHaveTextContent("3 of 5 selected");
    await ready();
  });

  it("reads the When text once it rests, with one request", async () => {
    const { sent } = renderDialog({ [PARSE]: json(200, preview()) });
    await ready();
    fakeRest();
    type(en.when, "once");
    act(() => vi.advanceTimersByTime(PARSE_DELAY_MS - 1));
    type(en.when, "  once a day, early ");
    act(() => vi.advanceTimersByTime(PARSE_DELAY_MS - 1));
    expect(sent("POST")).toHaveLength(0);
    act(() => vi.advanceTimersByTime(1));
    expect(sent("POST")).toHaveLength(1);
    expect(sent("POST")[0].body).toEqual({ interval: "once a day, early" });
    vi.useRealTimers();
    expect(await screen.findByText(/Daily at 06:12/)).toBeInTheDocument();
  });

  it("drops the answer to a text that was changed since", async () => {
    let late!: (r: Response) => void;
    const first = new Promise<Response>((res) => (late = res));
    let posts = 0;
    renderDialog({
      [PARSE]: () => {
        posts++;
        return posts === 1
          ? (first as unknown as Response)
          : json(200, preview({ summary: "Weekly on Monday at 08:27" }));
      },
    });
    await ready();
    when("daily");
    await waitFor(() => expect(posts).toBe(1));
    when("weekly");
    expect(await screen.findByText(/Weekly on Monday/)).toBeInTheDocument();
    await act(async () => late(json(200, preview())));
    expect(screen.queryByText(/Daily at 06:12/)).toBeNull();
  });

  it("creates with the text and the slot shown, on the model's default effort", async () => {
    const made = schedule({ id: "new" });
    const { sent, onSaved } = renderDialog({
      "GET /api/agents": json(200, leveled),
      [PARSE]: json(200, preview()),
      "POST /api/schedules": json(201, made),
    });
    await ready();
    // The agent names efforts, yet none is offered.
    expect(screen.queryByRole("button", { name: /^Effort/ })).toBeNull();
    expect(screen.queryByText("Effort")).toBeNull();
    type(en.name, "  Versions ");
    fireEvent.click(box(/^ship/));
    fireEvent.click(box(/^flow/));
    type(en.prompt, " Check the versions. ");
    expect(save()).toBeDisabled();
    when("once a day, early");
    await screen.findByText(/Daily at 06:12/);
    fireEvent.click(save());
    await waitFor(() => expect(onSaved).toHaveBeenCalledWith(made));
    const posts = sent("POST").filter((c) => c.url === "/api/schedules");
    expect(posts).toHaveLength(1);
    expect(posts[0].body).toMatchObject({
      name: "Versions",
      prompt: "Check the versions.",
      // In the projects' order, not the order picked.
      projectIds: ["pa", "pb"],
      model: "claude-opus-5-5",
      mode: "auto",
      interval: "once a day, early",
      cron: "12 6 * * *",
    });
    // No effort sent: the server takes the model's default.
    expect(posts[0].body).not.toHaveProperty("effort");
  });

  it("keeps the form when a field is refused", async () => {
    const { onSaved } = renderDialog({
      [PARSE]: json(200, preview()),
      "POST /api/schedules": json(400, {
        code: "invalid_request",
        field: "projectIds",
      }),
    });
    await ready();
    fireEvent.click(box(/^flow/));
    type(en.prompt, "Do it.");
    when("once a day, early");
    await screen.findByText(/Daily at 06:12/);
    fireEvent.click(save());
    expect(await screen.findByText(en.invalidProjects)).toBeInTheDocument();
    expect(save()).toBeEnabled();
    expect(field(en.prompt)).toHaveValue("Do it.");
    expect(onSaved).not.toHaveBeenCalled();
  });

  it("edits: sends only what changed, without deleted projects", async () => {
    const edited = schedule({ name: "Versions", projectIds: ["pb", "gone"] });
    const saved = { ...edited, name: "Agent versions" };
    const { sent, onSaved } = renderDialog(
      { "PATCH /api/schedules/sc1": json(200, saved) },
      edited,
    );
    await ready();
    expect(field(en.name)).toHaveValue("Versions");
    expect(box(/^ship/)).toBeChecked();
    type(en.name, "Agent versions");
    fireEvent.click(save(en.save));
    await waitFor(() => expect(onSaved).toHaveBeenCalledWith(saved));
    expect(sent("POST")).toHaveLength(0);
    expect(sent("PATCH")).toHaveLength(1);
    expect(sent("PATCH")[0].body).toEqual({
      name: "Agent versions",
      projectIds: ["pb"],
    });
  });

  // editLeveled opens a schedule stored with an effort, on a catalog whose
  // agent names efforts.
  const editLeveled = async () => {
    const edited = schedule({ effort: "max" });
    const { sent } = renderDialog(
      {
        "GET /api/agents": json(200, leveled),
        "PATCH /api/schedules/sc1": json(200, edited),
      },
      edited,
    );
    await ready();
    expect(screen.queryByRole("button", { name: /^Effort/ })).toBeNull();
    return sent;
  };

  it("edits: a stored effort goes back to default with any change", async () => {
    const sent = await editLeveled();
    type(en.prompt, "Another prompt");
    fireEvent.click(save(en.save));
    await waitFor(() => expect(sent("PATCH")).toHaveLength(1));
    expect(sent("PATCH")[0].body).toEqual({
      prompt: "Another prompt",
      effort: "default",
    });
  });

  it("edits: another model runs on its default effort too", async () => {
    const sent = await editLeveled();
    fireEvent.click(screen.getByRole("button", { name: /^Model: / }));
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Haiku/ }));
    fireEvent.click(save(en.save));
    await waitFor(() => expect(sent("PATCH")).toHaveLength(1));
    expect(sent("PATCH")[0].body).toEqual({
      provider: "claude",
      model: "claude-haiku-5-5",
      effort: "default",
    });
  });

  it("edits: a rename elsewhere while open does not clear the name on save", async () => {
    const edited = schedule({ name: "Bump deps", nameSource: "helper" });
    const { sent, rerender, props } = renderDialog(
      { "PATCH /api/schedules/sc1": json(200, edited) },
      edited,
    );
    await ready();
    rerender(
      <ScheduleDialog
        schedule={{ ...edited, name: "Mine", nameSource: "owner" }}
        {...props}
      />,
    );
    type(en.prompt, "Another prompt");
    fireEvent.click(save(en.save));
    await waitFor(() => expect(sent("PATCH")).toHaveLength(1));
    expect(sent("PATCH")[0].body).not.toHaveProperty("name");
  });

  it("closes on a click beside it, not on a drag across its edge either way", async () => {
    const { onClose } = renderDialog({});
    await ready();
    type(en.prompt, "Check the open PRs");
    const prompt = field(en.prompt);
    const scrim = screen.getByRole("dialog").parentElement!;
    // A browser sends a drag's click to the two ends' common ancestor, the
    // scrim.
    const drag = (from: Element, to: Element) => {
      fireEvent.pointerDown(from);
      fireEvent.mouseDown(from);
      fireEvent.pointerUp(to);
      fireEvent.mouseUp(to);
      fireEvent.click(scrim);
    };
    drag(prompt, scrim);
    expect(onClose).not.toHaveBeenCalled();
    drag(scrim, prompt);
    expect(onClose).not.toHaveBeenCalled();
    expect(prompt).toHaveValue("Check the open PRs");
    drag(scrim, scrim);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("closes on Cancel and Escape", async () => {
    const { onClose } = renderDialog({});
    await ready();
    fireEvent.click(screen.getByRole("button", { name: en.cancel }));
    fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(2);
  });
});
