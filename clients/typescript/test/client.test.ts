/**
 * Unit tests run against a small fake daemon. The integration tests start a
 * real quelord when QUELORD_BIN points at a built binary, and are skipped
 * otherwise:
 *
 *     go build -o /tmp/quelord ./cmd/quelord
 *     cd clients/typescript && npm ci && QUELORD_BIN=/tmp/quelord npm test
 */
import assert from "node:assert/strict";
import { type ChildProcess, spawn } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createServer, type IncomingHttpHeaders, type Server } from "node:http";
import { type AddressInfo, connect, createServer as createTcpServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, afterEach, before, beforeEach, describe, it } from "node:test";

import { Client, Deferred, Degraded, Denied, type Lease, type Priority, QuelorError } from "../src/index.js";

interface Reply {
  status: number;
  payload: unknown;
  headers: Record<string, string>;
  /** Send the start of the body and then nothing more. */
  stall: boolean;
}

/** Replies with whatever the test queued for the path. */
class FakeDaemon {
  readonly seen: { method: string; path: string; body: any; headers: IncomingHttpHeaders }[] = [];
  url = "";
  private readonly replies = new Map<string, Reply[]>();
  private readonly server: Server;

  constructor() {
    this.server = createServer((req, res) => {
      const chunks: Buffer[] = [];
      req.on("data", (c: Buffer) => chunks.push(c));
      req.on("end", () => {
        const path = req.url ?? "";
        const text = Buffer.concat(chunks).toString();
        this.seen.push({ method: req.method ?? "", path, body: text ? JSON.parse(text) : {}, headers: req.headers });
        const r = this.replies.get(path)?.shift();
        if (!r) return void res.writeHead(599).end();
        res.writeHead(r.status, { "Content-Type": "application/json", ...r.headers });
        const raw = typeof r.payload === "string" ? r.payload : JSON.stringify(r.payload);
        if (r.stall) res.write(raw);
        else res.end(raw);
      });
    });
  }

  async start(): Promise<void> {
    await new Promise<void>((resolve) => this.server.listen(0, "127.0.0.1", resolve));
    this.url = `http://127.0.0.1:${(this.server.address() as AddressInfo).port}`;
  }

  async stop(): Promise<void> {
    this.server.closeAllConnections();
    await new Promise((resolve) => this.server.close(resolve));
  }

  reply(path: string, status: number, payload: unknown, extra: Partial<Reply> = {}): void {
    const queue = this.replies.get(path) ?? [];
    queue.push({ status, payload, headers: {}, stall: false, ...extra });
    this.replies.set(path, queue);
  }
}

const ACQUIRE = "/v1/lease/acquire";
const RENEW = "/v1/lease/renew";
const SETTLE = "/v1/lease/settle";
const OBSERVE = "/v1/observe";

const LEASE = { id: "L1", unit_id: "u", declared: { slots: 1 }, expires_at: "2026-12-05T00:00:00.123456789Z" };
const ADMIT = { verdict: { kind: "ADMIT" }, decision_ref: "d1", lease: LEASE };
const DEFER = { verdict: { kind: "DEFER", reason: "insufficient:slots" }, decision_ref: "d2" };
const SETTLED = { lease_id: "L1", declared: { slots: 1 }, consumed: { slots: 1 }, delta: {}, duplicate: false };

/** ADMIT with some lease fields replaced. */
const admitWith = (fields: object) => ({ ...ADMIT, lease: { ...LEASE, ...fields } });

/** The error a promise rejects with, checked to be a `type`. */
async function rejection<T extends Error>(p: Promise<unknown>, type: new (...a: any[]) => T, note = ""): Promise<T> {
  try {
    await p;
  } catch (e) {
    assert.ok(e instanceof type, `${note}: expected ${type.name}, got ${e}`);
    return e;
  }
  assert.fail(`${note}: expected ${type.name}, but it resolved`);
}

describe("client", () => {
  let d: FakeDaemon;
  beforeEach(async () => {
    d = new FakeDaemon();
    await d.start();
  });
  afterEach(() => d.stop());

  const client = (extra: object = {}) => new Client({ url: d.url, holder: "agent", token: "", timeout: 5, ...extra });
  const held = (extra: object = {}): Promise<Lease> => {
    d.reply(ACQUIRE, 200, ADMIT);
    return client(extra).acquire("u", { slots: 1 });
  };

  it("admits, runs the work and settles", async () => {
    d.reply(ACQUIRE, 200, ADMIT);
    d.reply(SETTLE, 200, SETTLED);
    let lease: Lease | undefined;
    const result = await client({ token: "t0k" }).withLease(
      "u",
      { slots: 1 },
      async (l) => {
        lease = l;
        assert.equal(l.id, "L1");
        assert.equal(l.decisionRef, "d1");
        assert.equal(l.expiresAt?.toISOString(), "2026-12-05T00:00:00.123Z");
        l.consumed = { slots: 1 };
        return "done";
      },
      { priority: "maintenance", coalesceKey: "k" },
    );
    assert.equal(result, "done");
    assert.equal(lease?.settled, true);
    assert.deepEqual(d.seen[0]?.body, {
      envelope: {
        unit_id: "u",
        tenant_id: "default",
        holder_id: "agent",
        demands: { slots: 1 },
        priority: "maintenance",
        coalesce_key: "k",
      },
    });
    assert.equal(d.seen[0]?.headers.authorization, "Bearer t0k");
    assert.equal(d.seen[1]?.path, SETTLE);
    assert.deepEqual(d.seen[1]?.body, {
      lease_id: "L1",
      holder_id: "agent",
      consumed: { slots: 1 },
      outcome: { exit_code: 0 },
    });
  });

  it("settles failed work as a failure and rethrows its error", async () => {
    const boom = new Error("boom");
    d.reply(ACQUIRE, 200, ADMIT);
    d.reply(SETTLE, 200, SETTLED);
    const p = client().withLease("u", { slots: 1 }, () => {
      throw boom;
    });
    assert.equal(await rejection(p, Error), boom);
    assert.deepEqual(d.seen[1]?.body.outcome, { exit_code: 1 });
  });

  it("never hides the work's error behind a failed settle", async () => {
    const boom = new Error("work failed");
    d.reply(ACQUIRE, 200, ADMIT);
    d.reply(SETTLE, 500, {});
    const p = client().withLease("u", { slots: 1 }, async () => {
      throw boom;
    });
    assert.equal(await rejection(p, Error), boom);
    assert.equal(d.seen.length, 2);
  });

  it("reports a failed settle when the work succeeded", async () => {
    d.reply(ACQUIRE, 200, ADMIT);
    d.reply(SETTLE, 500, {});
    await rejection(client().withLease("u", { slots: 1 }, () => "ok"), Degraded);
  });

  it("does not settle a lease the work already settled", async () => {
    d.reply(ACQUIRE, 200, ADMIT);
    d.reply(SETTLE, 200, SETTLED);
    await client().withLease("u", { slots: 1 }, (l) => l.settle({ httpStatus: 429, timedOut: true }));
    assert.equal(d.seen.length, 2);
    assert.deepEqual(d.seen[1]?.body.outcome, { exit_code: 0, http_status: 429, timed_out: true });
  });

  it("throws Deferred with the wake time", async () => {
    d.reply(ACQUIRE, 200, { ...DEFER, verdict: { ...DEFER.verdict, wake_at: "2026-12-05T01:02:03Z" } });
    const e = await rejection(client().acquire("u", { slots: 1 }), Deferred);
    assert.equal(e.name, "Deferred");
    assert.equal(e.kind, "DEFER");
    assert.equal(e.reason, "insufficient:slots");
    assert.equal(e.decisionRef, "d2");
    assert.equal(e.wakeAt?.toISOString(), "2026-12-05T01:02:03.000Z");
  });

  it("keeps asking after a DEFER while there is time", async () => {
    d.reply(ACQUIRE, 200, DEFER);
    d.reply(ACQUIRE, 200, DEFER);
    d.reply(ACQUIRE, 200, ADMIT);
    const lease = await client().acquire("u", { slots: 1 }, { wait: 30, poll: 0.01 });
    assert.equal(lease.id, "L1");
    assert.equal(d.seen.length, 3);
  });

  it("gives up with the last DEFER when time runs out", async () => {
    for (let i = 0; i < 50; i++) d.reply(ACQUIRE, 200, DEFER);
    await rejection(client().acquire("u", { slots: 1 }, { wait: 0.1, poll: 0.03 }), Deferred);
    assert.ok(d.seen.length > 1);
  });

  it("does not spin when the wake time is further off than a timer can reach", async (t) => {
    const delays: number[] = [];
    t.mock.method(globalThis, "setTimeout", (fn: () => void, ms: number) => {
      delays.push(ms);
      queueMicrotask(fn);
    });
    // Answer without the network, whose own timers would be recorded too.
    const replies = [{ ...DEFER, verdict: { ...DEFER.verdict, wake_at: "2999-01-01T00:00:00Z" } }, ADMIT];
    t.mock.method(globalThis, "fetch", async () => new Response(JSON.stringify(replies.shift())));
    await client().acquire("u", { slots: 1 }, { wait: Infinity });
    assert.equal(delays.length, 1);
    assert.ok(delays[0]! > 2_000_000_000 && delays[0]! < 2 ** 31, `slept ${delays[0]} ms`);
  });

  it("does not retry a SHED", async () => {
    d.reply(ACQUIRE, 200, { verdict: { kind: "SHED", reason: "superseded" } });
    const e = await rejection(client().acquire("u", { slots: 1 }, { wait: 60 }), Deferred);
    assert.equal(e.kind, "SHED");
    assert.equal(d.seen.length, 1);
  });

  it("throws Denied for a DENY, also on a 401", async () => {
    for (const status of [200, 401]) {
      d.reply(ACQUIRE, status, { verdict: { kind: "DENY", reason: "unauthenticated-holder" } });
      const e = await rejection(client().acquire("u", { slots: 1 }, { wait: 60 }), Denied, `${status}`);
      assert.equal(e.reason, "unauthenticated-holder");
    }
    assert.equal(d.seen.length, 2);
  });

  it("never admits or retries on a degraded answer", async () => {
    const cases: [number, unknown][] = [
      [500, { error: "boom" }],
      [200, "not json"],
      [200, "[]"],
      [200, { verdict: { kind: "MAYBE" } }],
      [200, { verdict: { kind: "ADMIT" } }],
      [201, ADMIT],
      [202, ADMIT],
      [401, ADMIT],
      [401, DEFER],
      [401, { error: "unauthenticated" }],
      [201, { verdict: { kind: "DENY" } }],
      [200, "[".repeat(300_000) + "]".repeat(300_000)],
      [200, { ...ADMIT, padding: "x".repeat(1 << 20) }],
    ];
    for (const [status, payload] of cases) {
      d.seen.length = 0;
      d.reply(ACQUIRE, status, payload);
      const note = `${status} ${JSON.stringify(payload).slice(0, 60)}`;
      await rejection(client().acquire("u", { slots: 1 }, { wait: 60 }), Degraded, note);
      assert.equal(d.seen.length, 1, note);
    }
  });

  it("treats a repeated field as degraded, however it is spelled", async () => {
    const ok = JSON.stringify(ADMIT);
    for (const raw of [
      `{"verdict":{"kind":"DENY"},${ok.slice(1)}`,
      ok.replace('"kind":"ADMIT"', '"kind":"DENY","kind":"ADMIT"'),
      ok.replace('"kind":"ADMIT"', '"k\\u0069nd":"DENY","kind":"ADMIT"'),
      ok.replace('"id":"L1"', '"id":"L0","id":"L1"'),
    ]) {
      for (const status of [200, 401]) {
        d.reply(ACQUIRE, status, raw);
        await rejection(client().acquire("u", { slots: 1 }), Degraded, `${status} ${raw}`);
      }
    }
  });

  it("does not mistake field-like text or separate objects for a repeated field", async () => {
    d.reply(ACQUIRE, 200, {
      ...ADMIT,
      note: 'a "kind": "x", {"kind": 1} \\',
      list: [{ kind: 1 }, { kind: 2 }, "kind"],
      kind: "\\",
    });
    assert.equal((await client().acquire("u", { slots: 1 })).id, "L1");
  });

  it("is degraded when unreachable", async () => {
    const port = await freePort();
    const c = new Client({ url: `http://127.0.0.1:${port}`, holder: "a", timeout: 5 });
    const e = await rejection(c.acquire("u", { slots: 1 }, { wait: 30 }), Degraded);
    assert.match(e.reason, /^unreachable: /);
  });

  it("is degraded when a reply stalls or is cut off", async () => {
    for (const status of [200, 401, 500]) {
      d.reply(ACQUIRE, status, "{", { stall: true });
      await rejection(client({ timeout: 0.3 }).acquire("u", { slots: 1 }), Degraded, `${status}`);
    }
  });

  it("does not follow redirects", async () => {
    const other = new FakeDaemon();
    await other.start();
    try {
      const calls: [string, (l: Lease, c: Client) => Promise<unknown>][] = [
        [ACQUIRE, (_, c) => c.acquire("u", { slots: 1 })],
        [RENEW, (l) => l.renew()],
        [SETTLE, (l) => l.settle()],
        [OBSERVE, (_, c) => c.observe("slots", 429)],
      ];
      for (const [path, call] of calls) {
        for (const status of [301, 302, 303, 307, 308]) {
          const lease = await held();
          d.reply(path, status, {}, { headers: { Location: `${other.url}/x` } });
          other.reply("/x", 200, ADMIT);
          await rejection(call(lease, client({ token: "t0k" })), Degraded, `${path} ${status}`);
        }
      }
      assert.deepEqual(other.seen, []);
    } finally {
      await other.stop();
    }
  });

  it("rejects a lease id it could not use", async () => {
    for (const id of [null, "", 7, true, ["L1"], "L 1", "L1\n", "\tL1", "L\x00", "L\x7f", "L\u00a0", "L\u2028"]) {
      d.reply(ACQUIRE, 200, admitWith({ id }));
      await rejection(client().acquire("u", { slots: 1 }), Degraded, JSON.stringify(id));
    }
  });

  it("rejects malformed lease fields", async () => {
    for (const fields of [
      { unit_id: 3 },
      { declared: [] },
      { declared: "x" },
      { declared: { slots: "1" } },
      { declared: { slots: null } },
      { declared: { slots: 1.5 } },
      { expires_at: 5 },
      { expires_at: "soon" },
      { expires_at: "2026-13-45T00:00:00Z" },
    ]) {
      d.reply(ACQUIRE, 200, admitWith(fields));
      await rejection(client().acquire("u", { slots: 1 }), Degraded, JSON.stringify(fields));
    }
  });

  it("renews in place", async () => {
    const lease = await held();
    d.reply(RENEW, 200, admitWith({ expires_at: "2027-01-01T02:00:00+02:00", declared: { slots: 3 } }));
    assert.equal(await lease.renew({ slots: 2 }), lease);
    assert.equal(lease.expiresAt?.toISOString(), "2027-01-01T00:00:00.000Z");
    assert.deepEqual(lease.declared, { slots: 3 });
    assert.deepEqual(d.seen[1]?.body, { lease_id: "L1", holder_id: "agent", delta: { slots: 2 } });
  });

  it("leaves the lease alone when a renew is refused or unusable", async () => {
    const later = { expires_at: "2027-01-01T00:00:00Z", declared: { slots: 9 } };
    const replies: [unknown, new (...a: any[]) => QuelorError][] = [
      [DEFER, Deferred],
      [{ verdict: { kind: "ADMIT" } }, Degraded],
      [admitWith({ id: "L2", ...later }), Degraded],
      [admitWith({ id: null, ...later }), Degraded],
      [admitWith({ ...later, declared: "x" }), Degraded],
      [admitWith({ ...later, expires_at: "soon" }), Degraded],
    ];
    for (const [payload, type] of replies) {
      const lease = await held();
      const before = [lease.id, lease.expiresAt, lease.declared];
      d.reply(RENEW, 200, payload);
      await rejection(lease.renew(), type, JSON.stringify(payload));
      assert.deepEqual([lease.id, lease.expiresAt, lease.declared], before);
    }
  });

  it("counts a lease as settled only on a 200 for that lease", async () => {
    const cases: [number, unknown, new (...a: any[]) => QuelorError][] = [
      [200, { ...SETTLED, lease_id: "L2" }, Degraded],
      [200, { lease_id: null }, Degraded],
      [201, SETTLED, Degraded],
      [401, SETTLED, Degraded],
      [401, { ...SETTLED, verdict: { kind: "DENY" } }, Denied],
    ];
    for (const [status, payload, type] of cases) {
      const lease = await held();
      d.reply(SETTLE, status, payload);
      await rejection(lease.settle(), type, `${status}`);
      assert.equal(lease.settled, false);
    }
  });

  it("observes, accepting only a 204", async () => {
    d.reply(OBSERVE, 204, "");
    d.reply(OBSERVE, 202, "");
    await client().observe("slots", 429, 30);
    assert.deepEqual(d.seen[0]?.body, {
      holder_id: "agent",
      resource: "slots",
      http_status: 429,
      retry_after_seconds: 30,
    });
    await rejection(client().observe("slots", 429), Degraded);
  });

  it("keeps an echoed token out of error text", async () => {
    for (const [status, payload] of [
      [500, { error: "bad s3cr3t" }],
      [500, { error: { nested: "s3cr3t" } }],
      [401, { verdict: { kind: "DENY", reason: "bad s3cr3t" } }],
      [200, { verdict: { kind: "DENY", reason: "bad s3cr3t" } }],
      [200, { verdict: { kind: "DEFER", reason: "bad s3cr3t" } }],
    ] as [number, unknown][]) {
      d.reply(ACQUIRE, status, payload);
      const e = await rejection(client({ token: "s3cr3t" }).acquire("u", { slots: 1 }), QuelorError);
      assert.ok(!`${e.stack} ${e.message} ${e.reason}`.includes("s3cr3t"), e.message);
      assert.ok(e.reason.includes("***"));
    }
  });

  it("refuses bad arguments before sending anything", async () => {
    const c = client();
    for (const [unit, demands, options] of [
      ["", { s: 1 }, {}],
      ["u", {}, {}],
      ["u", { s: 0 }, {}],
      ["u", { s: 1.5 }, {}],
      ["u", { s: NaN }, {}],
      ["u", { s: 1 }, { priority: "urgent" as Priority }],
      ["u", { s: 1 }, { wait: -1 }],
      ["u", { s: 1 }, { wait: NaN }],
      ["u", { s: 1 }, { poll: 0 }],
    ] as const) {
      const e = await rejection(c.acquire(unit, demands, options), Error, JSON.stringify([unit, demands, options]));
      assert.ok(!(e instanceof QuelorError));
    }
    assert.equal(d.seen.length, 0);
    const lease = await held();
    await rejection(lease.settle({ consumed: { slots: "lots" as unknown as number } }), RangeError);
    await rejection(lease.renew({ slots: 0.5 }), RangeError);
    assert.equal(d.seen.length, 1);
  });
});

describe("client options", () => {
  const url = "http://127.0.0.1:1";

  it("refuses unusable options without echoing secrets", () => {
    for (const options of [
      { url, holder: " " },
      { url: "nonsense", holder: "a" },
      { url: "ftp://host", holder: "a" },
      { url: "http://me:hunter2@host", holder: "a" },
      { url, holder: "a", timeout: 0 },
      ...["s3c ret", "s3c\tret", "s3c\nret", "s3c\x00ret", "s3c\x7fret", "s3cr\u00e9t", "s3c\u2028ret"].map(
        (token) => ({ url, holder: "a", token }),
      ),
    ]) {
      assert.throws(
        () => new Client(options),
        (e: Error) => !/s3c|hunter2/.test(e.message),
        JSON.stringify(options),
      );
    }
  });

  it("reads the URL and token from the environment", () => {
    const { QUELOR_URL, QUELOR_TOKEN } = process.env;
    try {
      delete process.env.QUELOR_URL;
      assert.throws(() => new Client({ holder: "a" }), /url is required/);
      process.env.QUELOR_URL = `${url}//`;
      process.env.QUELOR_TOKEN = "bad token";
      assert.throws(() => new Client({ holder: "a" }), /printable ASCII/);
      assert.equal(new Client({ holder: "a", token: "" }).url, url);
    } finally {
      restore("QUELOR_URL", QUELOR_URL);
      restore("QUELOR_TOKEN", QUELOR_TOKEN);
    }
  });
});

function restore(name: string, value: string | undefined): void {
  if (value === undefined) delete process.env[name];
  else process.env[name] = value;
}

async function freePort(): Promise<number> {
  const s = createTcpServer();
  await new Promise<void>((resolve) => s.listen(0, "127.0.0.1", resolve));
  const { port } = s.address() as AddressInfo;
  await new Promise((resolve) => s.close(resolve));
  return port;
}

const bin = process.env.QUELORD_BIN;

describe("against a real quelord", { skip: bin ? false : "set QUELORD_BIN to a built quelord to run" }, () => {
  let dir: string;
  let daemon: ChildProcess;
  let c: Client;

  before(async () => {
    const port = await freePort();
    dir = mkdtempSync(join(tmpdir(), "quelor-"));
    const config = join(dir, "q.yaml");
    writeFileSync(
      config,
      `listen: 127.0.0.1:${port}\nresources:\n  - id: runner_slots\n    capacity_model: lease\n    capacity: 1\n`,
    );
    daemon = spawn(bin!, ["-config", config], { stdio: "ignore" });
    c = new Client({ url: `http://127.0.0.1:${port}`, holder: "ci", token: "" });
    for (let i = 0; i < 200 && !(await listening(port)); i++) {
      await new Promise((resolve) => setTimeout(resolve, 50));
    }
  });

  after(async () => {
    const exited = new Promise((resolve) => daemon.once("exit", resolve));
    if (daemon.kill()) await exited;
    rmSync(dir, { recursive: true, force: true });
  });

  it("holds a slot exclusively and frees it", async () => {
    await c.withLease("a", { runner_slots: 1 }, async (lease) => {
      await rejection(c.acquire("b", { runner_slots: 1 }), Deferred);
      await lease.renew();
      assert.ok(lease.expiresAt! > new Date());
      lease.consumed = { runner_slots: 1 };
    });
    const b = await c.acquire("b", { runner_slots: 1 });
    const out = await b.settle({ exitCode: 0 });
    assert.equal(out.lease_id, b.id);
    assert.equal(out.duplicate, false);
    assert.equal((await b.settle({ exitCode: 0 })).duplicate, true);
  });

  it("is denied an unknown resource", async () => {
    await rejection(c.acquire("x", { nope: 1 }), Denied);
  });

  it("is admitted once a waited-for slot is free", async () => {
    const a = await c.acquire("a", { runner_slots: 1 });
    const freed = new Promise((resolve) => setTimeout(resolve, 200)).then(() => a.settle({ exitCode: 0 }));
    const b = await c.acquire("b", { runner_slots: 1 }, { wait: 10, poll: 0.05 });
    await freed;
    await b.settle({ exitCode: 0 });
  });

  it("reports an upstream 429", async () => {
    await c.observe("runner_slots", 429, 1);
  });
});

function listening(port: number): Promise<boolean> {
  return new Promise((resolve) => {
    const s = connect(port, "127.0.0.1");
    s.once("connect", () => (s.destroy(), resolve(true)));
    s.once("error", () => resolve(false));
  });
}
