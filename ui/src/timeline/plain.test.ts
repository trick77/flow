import type { TypedEvent } from "../contract/events.gen";
import { mk } from "../test/flowEvents";
import { foldEvents, type FoldItem, type TimelineItem } from "./fold";
import { plainItems } from "./plain";
import { emptyStream, reduceStream } from "./state";

const group = (key: string, latest: boolean, more: Partial<FoldItem> = {}) =>
  ({
    type: "fold",
    key,
    seq: 1,
    running: false,
    latest,
    rows: [{ key: `row:${key}` }],
    ...more,
  }) as unknown as FoldItem;
const other = (type: string, key: string) =>
  ({ type, key }) as unknown as TimelineItem;
const keys = (items: TimelineItem[]) =>
  items.map((i) =>
    i.type === "fold" ? i.rows.map((r) => r.key).join("+") : i.key,
  );

describe("plainItems", () => {
  it("drops markers and results and joins the groups they cut", () => {
    const items = [
      group("a", false, { selfStarted: true }),
      other("marker", "m"),
      group("b", false),
      other("result", "r"),
      group("c", true, { durationMs: 5 }),
    ];
    const out = plainItems(items);
    expect(keys(out)).toEqual(["row:a+row:b+row:c"]);
    expect(out[0]).toMatchObject({
      key: "a",
      selfStarted: true,
      latest: true,
      durationMs: 5,
    });
  });

  it("keeps groups apart that a text or a turn's end parts", () => {
    const items = [
      group("a", false),
      other("text", "t"),
      group("b", true),
      other("marker", "m"),
      group("c", true),
    ];
    expect(keys(plainItems(items))).toEqual(["row:a", "t", "row:b", "row:c"]);
  });

  it("leaves a command the owner ran on its own between the agent's groups", () => {
    const shell = group("shell:x", false, {
      rows: [{ key: "ls", type: "tool", origin: "user" }] as never,
    });
    const items = [group("a", false), shell, shell, group("b", true)];
    expect(keys(plainItems(items))).toEqual(["row:a", "ls", "ls", "row:b"]);
  });

  it("keeps a group's key when a course step cuts it around a running call", () => {
    const mkTool = (id: string, seq: number) =>
      mk(
        "tool.started",
        { toolId: id, name: "Bash", kind: "bash", command: id },
        { seq, turn: "t" },
      );
    const before = [
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
      mkTool("one", 2),
      mk("tool.finished", { toolId: "one", status: "ok" } as never, {
        seq: 3,
        turn: "t",
      }),
      mkTool("two", 4),
    ];
    const cut = mk(
      "course.updated",
      {
        steps: [{ id: "units", state: "running", round: 1 }],
        spans: [{ step: "units", seq: 4, at: "2026-11-26T12:00:00Z" }],
      } as never,
      { seq: 5 },
    );
    const items = (events: TypedEvent[]) =>
      foldEvents(reduceStream(emptyStream, { type: "events", events })).items;
    const [whole] = plainItems(items(before));
    const after = items([...before, cut]);
    expect(after.filter((i) => i.type === "fold")).toHaveLength(2);
    const joinedItems = plainItems(after);
    expect(joinedItems).toHaveLength(1);
    expect(joinedItems[0].key).toBe(whole.key);
  });

  it("hands out the same group while its parts are the same", () => {
    const a = group("a", false);
    const b = group("b", true);
    const [one] = plainItems([a, other("marker", "m"), b]);
    const [same] = plainItems([a, b, other("text", "t")]);
    expect(same).toBe(one);
    const [grown] = plainItems([a, group("b", true, { running: true })]);
    expect(grown).not.toBe(one);
  });
});
