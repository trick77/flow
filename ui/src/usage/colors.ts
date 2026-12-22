import { claudeFamily } from "../composer/catalog";

// The model series' colours: fixed per model id, never by rank, so a model
// keeps its hue across ranges, measures and sort orders. A Claude family keeps
// one hue over all its releases.
const SLOTS: readonly (readonly [string, number])[] = [
  ["fable", 1],
  ["opus", 2],
  ["sonnet", 3],
  ["haiku", 4],
  ["deepseek/deepseek-flash", 5],
  ["xiaomi-token-plan-sgp/mimo-v2.6-pro", 6],
];

const OTHER = "var(--color-series-other)";

// matches is the model key of a known id whatever its provider; the key is
// provider/model, and an OpenCode model id carries its own slash. A Claude
// family's id matches every release of it.
function matches(key: string, id: string): boolean {
  if (key === id || key.endsWith(`/${id}`)) return true;
  const family = claudeFamily(id);
  return (
    family !== undefined &&
    claudeFamily(key.slice(key.indexOf("/") + 1)) === family
  );
}

function slotOf(key: string): number | undefined {
  return SLOTS.find(([id]) => matches(key, id))?.[1];
}

function series(slot: number): string {
  return `var(--color-series-${slot})`;
}

// seriesColors gives every model key a colour: a known model keeps its slot,
// an unknown one takes the lowest slot no present known model uses, in model
// key order; past the seven slots the rest share the quiet other colour.
export function seriesColors(
  modelKeys: readonly string[],
): Map<string, string> {
  const keys = [...new Set(modelKeys)].sort();
  const used = new Set<number>();
  // The provider that holds each known id's slot. A Claude family's releases
  // and its alias (a turn that reported no model rows) are one model: every
  // key of it from that provider shares the slot.
  const holder = new Map<string, string>();
  const out = new Map<string, string>();
  const rest: string[] = [];
  for (const key of keys) {
    const known = SLOTS.find(([id]) => matches(key, id));
    const provider = key.slice(0, key.indexOf("/"));
    const held = known && holder.get(known[0]);
    if (
      known &&
      (held === undefined ||
        (held === provider && claudeFamily(known[0]) !== undefined))
    ) {
      holder.set(known[0], provider);
      out.set(key, series(known[1]));
      used.add(known[1]);
    } else {
      // An unknown model, or a second provider of a known id: a free slot.
      rest.push(key);
    }
  }
  let next = 1;
  for (const key of rest) {
    while (used.has(next)) next += 1;
    if (next > 7) {
      out.set(key, OTHER);
      continue;
    }
    out.set(key, series(next));
    used.add(next);
  }
  return out;
}

// stackOrder is the chart's fixed stack, bottom to top: Sonnet, Haiku, Fable,
// Opus, DeepSeek, MiMo, then the other models by model key.
const STACK = [
  "sonnet",
  "haiku",
  "fable",
  "opus",
  "deepseek/deepseek-flash",
  "xiaomi-token-plan-sgp/mimo-v2.6-pro",
];

// stackOrder lists every present model key in the chart's fixed order; the
// keys of one known id, from several providers, stay adjacent by key.
export function stackOrder(modelKeys: readonly string[]): string[] {
  const keys = [...new Set(modelKeys)];
  const out: string[] = [];
  for (const id of STACK) {
    out.push(...keys.filter((key) => matches(key, id)).sort());
  }
  out.push(...keys.filter((key) => slotOf(key) === undefined).sort());
  return out;
}
