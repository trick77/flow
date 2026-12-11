import type { CourseStepId } from "../api/types.gen";
import type { Way } from "./model";

// A way between two steps that are not neighbours: a line below the course,
// on a lane of its own where it would cross another.
export interface Line {
  way: Way;
  from: number;
  to: number;
  lane: number;
  // dx shifts the end that lands, so lines landing on one step stay apart.
  dx: number;
}

export interface Placed {
  // eyes[i] is the way from step i+1 back to step i: the two form an eye,
  // forward over the top, back along the bottom.
  eyes: (Way | undefined)[];
  lines: Line[];
  lanes: number;
}

// place sorts the ways back onto the steps as shown: neighbours form an eye,
// the others run as lines below, the shortest nearest to the course.
export function place(ids: CourseStepId[], all: Way[]): Placed {
  const eyes: (Way | undefined)[] = ids.map(() => undefined);
  const lines: Line[] = [];
  for (const way of all) {
    const from = ids.indexOf(way.from);
    const to = ids.indexOf(way.to);
    if (from < 0 || to < 0 || to >= from) continue;
    if (from - to === 1) eyes[to] = way;
    else lines.push({ way, from, to, lane: 0, dx: 0 });
  }
  lines.sort((a, b) => a.from - a.to - (b.from - b.to) || a.to - b.to);
  const placed: Line[] = [];
  for (const l of lines) {
    // Two lines share a lane while neither runs under the other.
    while (
      placed.some((p) => p.lane === l.lane && p.to < l.from && l.to < p.from)
    )
      l.lane++;
    placed.push(l);
  }
  // Lines landing on one step spread over its mark, the nearest lane
  // rightmost: none then crosses another on its way up.
  for (const l of placed) {
    const here = placed.filter((p) => p.to === l.to);
    l.dx = here.length < 2 ? 6 : 6 - (12 * here.indexOf(l)) / (here.length - 1);
  }
  return {
    eyes,
    lines: placed,
    lanes: placed.reduce((n, l) => Math.max(n, l.lane + 1), 0),
  };
}
