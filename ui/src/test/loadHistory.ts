import type { SystemHistory } from "../api/types.gen";

// loadHistory is an hour's history in minute buckets, the last of cpu in the
// bucket holding now.
export function loadHistory(cpu: readonly number[]): SystemHistory {
  const to = Date.parse("2027-01-01T12:00:00Z");
  const at = (minutes: number) => new Date(to - minutes * 60_000).toISOString();
  return {
    from: at(60),
    to: at(0),
    stepSeconds: 60,
    points: cpu.map((v, i) => ({
      at: at(cpu.length - i),
      cpuAvg: v,
      cpuMax: v,
      memAvg: 0,
      memMax: 0,
      memLimit: 0,
      processesAvg: 0,
      processesMax: 0,
      processLimit: 0,
    })),
  };
}
