import { finding } from "../test/signals";
import { foldFindings } from "./parts";

const loom = [
  finding({
    repo: "trick77/loom",
    image: "ghcr.io/trick77/loom",
    vulnId: "CVE-2026-133245",
    level: "now",
    ecosystem: "npm",
    package: "parse5",
    version: "7.3.0",
    fixedIn: "8.1.1",
    running: "0.15.15",
  }),
  finding({
    repo: "trick77/loom",
    image: "ghcr.io/trick77/loom-sandbox",
    vulnId: "CVE-2026-133245",
    level: "now",
    ecosystem: "npm",
    package: "parse5",
    version: "7.3.0",
    fixedIn: "8.1.1",
    running: "0.15.15",
  }),
  finding({
    repo: "trick77/loom",
    image: "ghcr.io/trick77/loom-sidecars",
    vulnId: "CVE-2026-133245",
    level: "now",
    ecosystem: "npm",
    package: "parse5",
    version: "7.3.0",
    fixedIn: "8.1.1",
    running: "0.15.15",
  }),
];

describe("foldFindings", () => {
  it("folds the same finding over three images into one row", () => {
    const rows = foldFindings(loom);
    expect(rows).toHaveLength(1);
    expect(rows[0].affected).toEqual([
      { image: "ghcr.io/trick77/loom", productId: "pr1", running: "0.15.15" },
      {
        image: "ghcr.io/trick77/loom-sandbox",
        productId: "pr1",
        running: "0.15.15",
      },
      {
        image: "ghcr.io/trick77/loom-sidecars",
        productId: "pr1",
        running: "0.15.15",
      },
    ]);
  });

  it("keeps a different version or fixedIn as its own row", () => {
    const base = loom[0];
    const rows = foldFindings([
      base,
      { ...base, image: "ghcr.io/trick77/loom-sandbox", version: "7.3.1" },
      { ...base, image: "ghcr.io/trick77/loom-sidecars", fixedIn: "8.1.2" },
    ]);
    expect(rows).toHaveLength(3);
    expect(rows.map((r) => r.version)).toEqual(["7.3.0", "7.3.1", "7.3.0"]);
    expect(rows.map((r) => r.fixedIn)).toEqual(["8.1.1", "8.1.1", "8.1.2"]);
  });

  it("lets now win over a first soon", () => {
    const base = finding({
      vulnId: "CVE-1",
      package: "p",
      version: "1.0.0",
      fixedIn: "1.0.1",
      level: "soon",
    });
    const rows = foldFindings([
      base,
      { ...base, image: "ghcr.io/trick77/other", level: "now" },
    ]);
    expect(rows).toHaveLength(1);
    expect(rows[0].level).toBe("now");
  });

  it("unions triggers in first-appearance order", () => {
    const base = finding({
      vulnId: "CVE-1",
      package: "p",
      version: "1.0.0",
      fixedIn: "1.0.1",
      triggers: ["cvss-high"],
    });
    const rows = foldFindings([
      base,
      {
        ...base,
        image: "ghcr.io/trick77/other",
        triggers: ["kev", "cvss-high"],
      },
    ]);
    expect(rows[0].triggers).toEqual(["cvss-high", "kev"]);
  });

  it("counts an exact duplicate once", () => {
    const base = loom[0];
    const rows = foldFindings([base, { ...base }]);
    expect(rows).toHaveLength(1);
    expect(rows[0].affected).toEqual([
      { image: "ghcr.io/trick77/loom", productId: "pr1", running: "0.15.15" },
    ]);
  });

  it("keeps distinct keys and the order of first appearance", () => {
    const a = loom[0];
    const b = { ...a, vulnId: "CVE-2026-999999", package: "vite" };
    const rows = foldFindings([b, a, { ...b, image: "ghcr.io/trick77/other" }]);
    expect(rows).toHaveLength(2);
    expect(rows[0].vulnId).toBe("CVE-2026-999999");
    expect(rows[1].vulnId).toBe("CVE-2026-133245");
    expect(rows[0].key).not.toBe(rows[1].key);
  });
});
