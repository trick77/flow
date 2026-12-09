// Test support: a stand-in for flowd's admit on a temporary unix socket. Each
// connection's request line is handed out in arrival order; the test answers
// it and waits for the caller to close it.

import { mkdtempSync, rmSync } from "node:fs";
import { createServer, type Server, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";

export interface AdmitCall {
  req: Record<string, unknown>;
  answer(line: string | object): void;
  // closed resolves once the caller closed the connection.
  closed: Promise<void>;
  isClosed(): boolean;
  // reportedDone: the caller wrote exactly the done line after the answer.
  reportedDone(): boolean;
}

export class FakeFlowd {
  readonly path: string;
  private readonly dir: string;
  private readonly server: Server;
  private readonly calls: AdmitCall[] = [];
  private waiters: ((c: AdmitCall) => void)[] = [];
  private readonly sockets = new Set<Socket>();

  private constructor(dir: string, server: Server) {
    this.dir = dir;
    this.path = join(dir, "f.sock");
    this.server = server;
  }

  static async start(): Promise<FakeFlowd> {
    // Short: a unix socket path is capped near 104 bytes on macOS.
    const dir = mkdtempSync(join(tmpdir(), "adm"));
    const server = createServer();
    const f = new FakeFlowd(dir, server);
    server.on("connection", (s) => f.accept(s));
    await new Promise<void>((resolve, reject) => {
      server.once("error", reject);
      server.listen(f.path, () => resolve());
    });
    return f;
  }

  private accept(s: Socket): void {
    this.sockets.add(s);
    let closed = false;
    const done = new Promise<void>((resolve) =>
      s.on("close", () => {
        closed = true;
        this.sockets.delete(s);
        resolve();
      }),
    );
    s.on("error", () => {});
    // As flowd: the caller's end of the stream ends the admit.
    s.on("end", () => s.destroy());
    s.setEncoding("utf8");
    let buf = "";
    let read = false;
    let rest = "";
    s.on("data", (chunk: string) => {
      if (read) {
        rest += chunk;
        return;
      }
      buf += chunk;
      const i = buf.indexOf("\n");
      if (i < 0) return;
      read = true;
      rest = buf.slice(i + 1);
      const call: AdmitCall = {
        req: JSON.parse(buf.slice(0, i)) as Record<string, unknown>,
        answer: (line) => {
          s.write(
            (typeof line === "string" ? line : JSON.stringify(line)) + "\n",
          );
        },
        closed: done,
        isClosed: () => closed,
        reportedDone: () => rest === '{"done":true}\n',
      };
      const w = this.waiters.shift();
      if (w !== undefined) w(call);
      else this.calls.push(call);
    });
  }

  // next is the next request, in arrival order.
  next(): Promise<AdmitCall> {
    const c = this.calls.shift();
    if (c !== undefined) return Promise.resolve(c);
    return new Promise((resolve) => this.waiters.push(resolve));
  }

  async stop(): Promise<void> {
    for (const s of this.sockets) s.destroy();
    await new Promise<void>((resolve) => this.server.close(() => resolve()));
    rmSync(this.dir, { recursive: true, force: true });
  }
}
