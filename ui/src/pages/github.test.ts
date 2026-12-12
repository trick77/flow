import { ApiError } from "../api";
import type { GitHubRepo } from "../api/types.gen";
import {
  activeFlow,
  countdown,
  filterRepos,
  nextInterval,
  parseRepo,
  pollOutcome,
  repoClash,
  repoDir,
  repoKey,
  rowState,
  safeUrl,
  SLOW_DOWN_STEP_MS,
} from "./github";

describe("rowState", () => {
  it("maps each API state, and no GitHub App as unavailable", () => {
    const on = { available: true };
    expect(rowState({ ...on, state: "disconnected" })).toBe("disconnected");
    expect(rowState({ ...on, state: "pending" })).toBe("connecting");
    expect(rowState({ ...on, state: "connected" })).toBe("connected");
    expect(rowState({ ...on, state: "expired" })).toBe("reconnect");
    expect(rowState({ state: "disconnected", available: false })).toBe(
      "unavailable",
    );
  });
});

describe("pollOutcome", () => {
  it("reads the contract's states", () => {
    expect(pollOutcome({ state: "pending" })).toEqual({ kind: "pending" });
    expect(pollOutcome({ state: "expired" })).toEqual({ kind: "expired" });
    expect(pollOutcome({ state: "disconnected" })).toEqual({ kind: "denied" });
    expect(pollOutcome({ state: "connected", login: "octo-user" })).toEqual({
      kind: "connected",
      connection: { state: "connected", login: "octo-user", available: true },
    });
    expect(pollOutcome({ state: "pending", intervalSeconds: 10 })).toEqual({
      kind: "slowDown",
      intervalSeconds: 10,
    });
  });

  it("tells a server without a code from a denial, and ends a reconnect without one", () => {
    expect(pollOutcome({ state: "disconnected", noCode: true })).toEqual({
      kind: "ended",
    });
    expect(
      pollOutcome(
        { state: "connected", noCode: true, login: "octo-user" },
        undefined,
        true,
      ),
    ).toEqual({ kind: "ended" });
  });

  it("reads failures: 501, a lost answer, a refusal", () => {
    expect(
      pollOutcome(undefined, new ApiError("not_implemented", 501)),
    ).toEqual({ kind: "unavailable" });
    // A proxy's 502 page carries no code: the answer was lost, retried.
    expect(pollOutcome(undefined, new ApiError("internal", 502))).toEqual({
      kind: "retry",
    });
    // The server's own upstream: its code is over, no retry.
    expect(
      pollOutcome(undefined, new ApiError("upstream", 502, undefined, true)),
    ).toEqual({ kind: "failed", code: "upstream" });
  });
});

describe("nextInterval", () => {
  it("never shortens, lengthens on a slow-down", () => {
    expect(nextInterval(5000, { kind: "pending" })).toBe(5000);
    expect(nextInterval(5000, { kind: "slowDown" })).toBe(
      5000 + SLOW_DOWN_STEP_MS,
    );
    expect(nextInterval(15_000, { kind: "slowDown", intervalSeconds: 3 })).toBe(
      15_000,
    );
  });
});

describe("activeFlow", () => {
  it("converts the API's device code, its deadline by the local clock", () => {
    const now = Date.parse("2026-11-27T10:30:00Z"); // ahead of the server
    expect(
      activeFlow(
        {
          userCode: "ABCD-1234",
          verificationUri: "https://github.com/login/device",
          expiresAt: "2026-11-27T10:15:00Z",
          expiresInSeconds: 900,
          intervalSeconds: 5,
        },
        now,
      ),
    ).toEqual({
      userCode: "ABCD-1234",
      verificationUri: "https://github.com/login/device",
      expiresAt: now + 900_000,
      intervalMs: 5000,
    });
  });
});

describe("countdown", () => {
  it("rounds up and never goes negative", () => {
    expect(countdown(61_500)).toEqual({ minutes: 1, seconds: 2 });
    expect(countdown(-5)).toEqual({ minutes: 0, seconds: 0 });
  });
});

describe("safeUrl", () => {
  it("keeps http(s) only", () => {
    expect(safeUrl("https://github.com/login/device")).toBe(
      "https://github.com/login/device",
    );
    expect(safeUrl("javascript:alert(1)")).toBeNull();
    expect(safeUrl("not a url")).toBeNull();
  });
});

describe("repository lines", () => {
  it("reads every form as owner/name", () => {
    expect(repoKey(" Example-Org/Repo ")).toBe("example-org/repo");
    expect(repoKey("https://github.com/example-org/repo.git")).toBe(
      "example-org/repo",
    );
    expect(parseRepo("https://github.com/cli/cli.git")).toBe("cli/cli");
    expect(parseRepo(" Example-Org/Repo ")).toBe("Example-Org/Repo");
    expect(parseRepo("a/b/c")).toBeNull();
    expect(parseRepo("-a/b")).toBeNull();
  });

  it("names the directory as the server's layout.RepoDir does", () => {
    // The cases of TestRepoDir (backend/internal/layout/layout_test.go).
    const cases: Record<string, string | null> = {
      "trick77/Toolkit": "toolkit",
      "a/.github": null,
      "a/-x": null,
      ["a/" + "x".repeat(64)]: null,
      "a/b/c": null,
    };
    for (const [input, want] of Object.entries(cases)) {
      expect([input, repoDir(input)]).toEqual([input, want]);
    }
  });

  it("says why the server would refuse a repository in a project", () => {
    expect(repoClash("octo/.github", [])).toEqual({ kind: "badDir" });
    expect(repoClash("fork/App", ["octo/app"])).toEqual({
      kind: "sameDir",
      with: "octo/app",
    });
    // Itself is no clash, in any case.
    expect(repoClash("octo/app", ["Octo/App"])).toBeNull();
  });

  it("filters by name and description, prefix matches first", () => {
    const r = (fullName: string, description?: string): GitHubRepo => ({
      fullName,
      defaultBranch: "main",
      private: false,
      description,
    });
    const items = [
      r("example-org/web-api"),
      r("example-org/api"),
      r("octo-user/notes", "API notes"),
      r("octo-user/dotfiles"),
    ];
    expect(filterRepos(items, "API").map((x) => x.fullName)).toEqual([
      "example-org/api",
      "example-org/web-api",
      "octo-user/notes",
    ]);
  });
});
