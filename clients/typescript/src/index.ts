/**
 * A small client for the quelord lease API. No runtime dependencies.
 *
 * The contract is the one the Go CLI and the Python client use:
 *
 * - ADMIT gives you a lease; run the work, then settle it.
 * - DEFER or SHED means do not run now. `Deferred` carries `wakeAt`.
 * - DENY is a definite refusal (bad token, unknown resource). `Denied`.
 * - Anything that is not an answer from the daemon (unreachable, 5xx,
 *   unreadable body, an admit with no lease) is `Degraded`. Degraded is never
 *   treated as an admit.
 *
 * All durations are in seconds, as in the Python client.
 */

export const VERSION = "0.1.0";

export const PRIORITIES = [
  "operator-directive",
  "release-critical",
  "change",
  "scheduled",
  "maintenance",
] as const;

export type Priority = (typeof PRIORITIES)[number];

/** Resource id to quantity. Quantities are whole numbers. */
export type Quantities = Record<string, number>;

/** Replies above this size are not read. The daemon's are far smaller. */
const MAX_REPLY = 1 << 20;

/** setTimeout fires at once when asked for more than 2^31-1 ms. */
const MAX_SLEEP_SECONDS = 2_147_483;

/** Base class. `reason` is the daemon's reason string when there is one. */
export class QuelorError extends Error {
  readonly reason: string;
  readonly decisionRef: string;

  constructor(reason: string, decisionRef = "") {
    super(reason);
    this.name = new.target.name;
    this.reason = reason;
    this.decisionRef = decisionRef;
  }
}

/** DEFER or SHED: do not run now. `wakeAt` is a hint and may be missing. */
export class Deferred extends QuelorError {
  readonly kind: "DEFER" | "SHED";
  readonly wakeAt: Date | undefined;

  constructor(reason: string, kind: "DEFER" | "SHED" = "DEFER", wakeAt?: Date, decisionRef = "") {
    super(reason, decisionRef);
    this.kind = kind;
    this.wakeAt = wakeAt;
  }
}

/** DENY: a definite refusal. Retrying the same request will not help. */
export class Denied extends QuelorError {}

/** No usable answer from the daemon. Never treat this as an admit. */
export class Degraded extends QuelorError {}

export interface ClientOptions {
  /** Who holds the leases. Required. */
  holder: string;
  /** Daemon URL. Defaults to `QUELOR_URL`. */
  url?: string;
  /** Bearer token. Defaults to `QUELOR_TOKEN`. */
  token?: string;
  /** Defaults to "default". */
  tenant?: string;
  /** Seconds allowed for each request, reply body included. Defaults to 10. */
  timeout?: number;
}

export interface AcquireOptions {
  priority?: Priority;
  coalesceKey?: string;
  /** Seconds to keep asking after a DEFER. Defaults to 0: ask once. */
  wait?: number;
  /** Seconds between asks when the daemon gives no wake time. Defaults to 5. */
  poll?: number;
}

export interface SettleOptions {
  exitCode?: number;
  httpStatus?: number;
  timedOut?: boolean;
  /** What the work really used. Defaults to `lease.consumed`. */
  consumed?: Quantities;
}

/** The daemon's reply to a settle, field names as on the wire. */
export interface SettleResult {
  lease_id: string;
  declared: Quantities;
  consumed: Quantities;
  delta: Quantities;
  duplicate: boolean;
  class?: string;
  rule_id?: string;
}

type Json = Record<string, unknown>;
type Kind = "ADMIT" | "DEFER" | "SHED" | "DENY";
interface Verdict {
  kind: Kind;
  reason: unknown;
  wakeAt: Date | undefined;
}
interface LeaseFields {
  id: string;
  unitId: string | undefined;
  declared: Quantities;
  expiresAt: Date | undefined;
}

/** A granted lease. Settle it exactly once; `withLease` does that for you. */
export class Lease {
  /** Set this before the work ends to report what it really used. */
  consumed: Quantities | undefined;
  settled = false;

  readonly #client: Client;

  constructor(
    client: Client,
    readonly id: string,
    readonly unitId: string,
    public declared: Quantities,
    public expiresAt: Date | undefined,
    readonly decisionRef: string,
  ) {
    this.#client = client;
  }

  /** Extend the lease, reserving `delta` more when it is given. */
  renew(delta?: Quantities): Promise<Lease> {
    return this.#client.renew(this, delta);
  }

  settle(options: SettleOptions = {}): Promise<SettleResult> {
    return this.#client.settle(this, options);
  }
}

/** A quelord client for one holder. */
export class Client {
  readonly url: string;
  readonly holder: string;
  readonly tenant: string;
  readonly timeout: number;
  readonly #token: string;

  constructor(options: ClientOptions) {
    const env = globalThis.process?.env ?? {};
    this.url = (options.url || env.QUELOR_URL || "").trim().replace(/\/+$/, "");
    if (!this.url) throw new TypeError("url is required (or set QUELOR_URL)");
    let parsed: URL;
    try {
      parsed = new URL(this.url);
    } catch {
      throw new TypeError("url is not a valid URL");
    }
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
      throw new TypeError("url must start with http:// or https://");
    }
    if (parsed.username || parsed.password) {
      throw new TypeError("url must not contain credentials; use token");
    }
    this.holder = (options.holder ?? "").trim();
    if (!this.holder) throw new TypeError("holder is required");
    this.#token = (options.token ?? env.QUELOR_TOKEN ?? "").trim();
    if (!/^[!-~]*$/.test(this.#token)) {
      throw new TypeError("token must be printable ASCII with no whitespace");
    }
    this.tenant = options.tenant ?? "default";
    this.timeout = options.timeout ?? 10;
    if (!(this.timeout > 0 && this.timeout <= MAX_SLEEP_SECONDS)) {
      throw new RangeError("timeout must be a positive number of seconds");
    }
  }

  /**
   * Lease `demands` for `unit`. With `wait` above 0, keep asking after a DEFER
   * until admitted or out of time. A degraded answer is thrown at once and
   * never retried into an admit.
   */
  async acquire(unit: string, demands: Quantities, options: AcquireOptions = {}): Promise<Lease> {
    const { priority, coalesceKey, wait = 0, poll = 5 } = options;
    if (!unit) throw new TypeError("unit is required");
    const amounts = Object.values(demands);
    if (amounts.length === 0 || !amounts.every((n) => Number.isSafeInteger(n) && n > 0)) {
      throw new RangeError("demands must be non-empty, positive whole numbers");
    }
    if (priority !== undefined && !PRIORITIES.includes(priority)) {
      throw new RangeError(`unknown priority ${JSON.stringify(priority)}`);
    }
    if (!(wait >= 0) || !(poll > 0)) throw new RangeError("wait must be >= 0 and poll > 0");

    const envelope: Json = { unit_id: unit, tenant_id: this.tenant, holder_id: this.holder, demands };
    if (priority) envelope.priority = priority;
    if (coalesceKey) envelope.coalesce_key = coalesceKey;

    const deadline = Date.now() / 1000 + wait;
    for (;;) {
      const out = await this.#post("/v1/lease/acquire", { envelope });
      const verdict = parseVerdict(out);
      const ref = decisionRef(out);
      if (verdict.kind === "ADMIT") {
        const lease = parseLease(out.lease, ref);
        return new Lease(this, lease.id, lease.unitId ?? unit, lease.declared, lease.expiresAt, ref);
      }
      const refusal = this.#refusal(verdict, ref);
      const now = Date.now() / 1000;
      const left = deadline - now;
      if (verdict.kind !== "DEFER" || left <= 0) throw refusal;
      const untilWake = verdict.wakeAt ? verdict.wakeAt.getTime() / 1000 - now : 0;
      await sleep(Math.min(untilWake > 0 ? untilWake : poll, left, MAX_SLEEP_SECONDS));
    }
  }

  /**
   * Acquire a lease, run `work`, and settle whatever happens: exit code 0 when
   * `work` returns, 1 when it throws. The error `work` threw always wins over a
   * failure to settle. The lease is not renewed for you.
   */
  async withLease<T>(
    unit: string,
    demands: Quantities,
    work: (lease: Lease) => T | Promise<T>,
    options: AcquireOptions = {},
  ): Promise<T> {
    const lease = await this.acquire(unit, demands, options);
    let failed = true;
    try {
      const result = await work(lease);
      failed = false;
      return result;
    } finally {
      if (!lease.settled) {
        const settling = lease.settle({ exitCode: failed ? 1 : 0 });
        await (failed ? settling.catch(() => undefined) : settling);
      }
    }
  }

  async renew(lease: Lease, delta?: Quantities): Promise<Lease> {
    const body: Json = { lease_id: lease.id, holder_id: this.holder };
    if (delta && Object.keys(delta).length > 0) body.delta = wholeNumbers(delta, "delta");
    const out = await this.#post("/v1/lease/renew", body);
    const verdict = parseVerdict(out);
    const ref = decisionRef(out);
    if (verdict.kind !== "ADMIT") throw this.#refusal(verdict, ref);
    const renewed = parseLease(out.lease, ref);
    if (renewed.id !== lease.id) throw new Degraded("renew answered for another lease", ref);
    lease.expiresAt = renewed.expiresAt ?? lease.expiresAt;
    if (Object.keys(renewed.declared).length > 0) lease.declared = renewed.declared;
    return lease;
  }

  async settle(lease: Lease, options: SettleOptions = {}): Promise<SettleResult> {
    const { exitCode, httpStatus, timedOut, consumed = lease.consumed } = options;
    const body: Json = { lease_id: lease.id, holder_id: this.holder };
    if (consumed && Object.keys(consumed).length > 0) body.consumed = wholeNumbers(consumed, "consumed");
    if (exitCode !== undefined || httpStatus || timedOut) {
      const outcome: Json = { exit_code: exitCode ?? 0 };
      if (httpStatus) outcome.http_status = httpStatus;
      if (timedOut) outcome.timed_out = true;
      body.outcome = outcome;
    }
    const out = await this.#post("/v1/lease/settle", body);
    if (out.lease_id !== lease.id) throw new Degraded("unreadable settle response");
    lease.settled = true;
    return out as unknown as SettleResult;
  }

  /** Report an upstream status (for example a 429) so quelord backs off. */
  async observe(resource: string, httpStatus: number, retryAfterSeconds?: number): Promise<void> {
    const body: Json = { holder_id: this.holder, resource, http_status: httpStatus };
    if (retryAfterSeconds !== undefined) body.retry_after_seconds = retryAfterSeconds;
    const { status, statusText } = await this.#send("/v1/observe", body);
    if (status !== 204) throw new Degraded(this.#safe(`http ${status}: ${statusText}`));
  }

  /** Text for an error: whatever the peer echoed, without the token. */
  #safe(text: unknown): string {
    const s = typeof text === "string" ? text : (JSON.stringify(text) ?? "");
    return this.#token ? s.replaceAll(this.#token, "***") : s;
  }

  #refusal(verdict: Verdict, ref: string): Deferred | Denied {
    const reason = this.#safe(verdict.reason ?? "");
    if (verdict.kind === "DEFER" || verdict.kind === "SHED") {
      return new Deferred(reason, verdict.kind, verdict.wakeAt, ref);
    }
    return new Denied(reason, ref);
  }

  async #send(path: string, body: Json): Promise<{ status: number; statusText: string; text: string }> {
    const payload = JSON.stringify(body);
    const headers: Record<string, string> = {
      "Content-Type": "application/json",
      "User-Agent": `quelor-typescript/${VERSION}`,
    };
    if (this.#token) headers.Authorization = `Bearer ${this.#token}`;
    try {
      const resp = await fetch(this.url + path, {
        method: "POST",
        headers,
        body: payload,
        // A followed redirect could carry the bearer token elsewhere.
        redirect: "manual",
        // Covers the reply body too, so a stalled reply cannot hang the caller.
        signal: AbortSignal.timeout(this.timeout * 1000),
      });
      return { status: resp.status, statusText: resp.statusText, text: await readText(resp) };
    } catch (e) {
      const err = e as Error & { cause?: { message?: string } };
      throw new Degraded(this.#safe(`unreachable: ${err.cause?.message || err.message}`));
    }
  }

  /** The body of a 200. A DENY on a 401 throws Denied; all else is Degraded. */
  async #post(path: string, body: Json): Promise<Json> {
    const { status, statusText, text } = await this.#send(path, body);
    const out = parseObject(text);
    if (status === 200) {
      if (!out) throw new Degraded("unreadable response");
      return out;
    }
    const verdict = out?.verdict;
    if (status === 401 && isObject(verdict) && verdict.kind === "DENY") {
      throw new Denied(this.#safe(verdict.reason ?? ""), decisionRef(out as Json));
    }
    throw new Degraded(this.#safe(`http ${status}: ${this.#safe(out?.error || statusText)}`));
  }
}

function sleep(seconds: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, seconds * 1000));
}

function isObject(v: unknown): v is Json {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

function wholeNumbers(q: Quantities, name: string): Quantities {
  if (!Object.values(q).every((n) => Number.isSafeInteger(n))) {
    throw new RangeError(`${name} must be whole numbers`);
  }
  return q;
}

async function readText(resp: Response): Promise<string> {
  if (!resp.body) return "";
  const decoder = new TextDecoder();
  let text = "";
  let size = 0;
  for await (const chunk of resp.body as unknown as AsyncIterable<Uint8Array>) {
    size += chunk.byteLength;
    if (size > MAX_REPLY) throw new Error("reply is too large");
    text += decoder.decode(chunk, { stream: true });
  }
  return text + decoder.decode();
}

/** The JSON object in `text`, or undefined if it is not one or is ambiguous. */
function parseObject(text: string): Json | undefined {
  try {
    const out: unknown = JSON.parse(text);
    return isObject(out) && !hasRepeatedField(text) ? out : undefined;
  } catch {
    return undefined;
  }
}

/**
 * Whether any object in `text`, which must be valid JSON, repeats a field.
 * JSON.parse keeps the last one, so a DENY could be read as an ADMIT.
 */
function hasRepeatedField(text: string): boolean {
  const open: Set<string>[] = [];
  let lastString = "";
  for (let i = 0; i < text.length; i++) {
    switch (text[i]) {
      case '"': {
        const start = i++;
        while (text[i] !== '"') i += text[i] === "\\" ? 2 : 1;
        lastString = text.slice(start, i + 1);
        break;
      }
      case "{":
      case "[":
        open.push(new Set());
        break;
      case "}":
      case "]":
        open.pop();
        break;
      case ":": {
        // Outside a string, a colon always follows a field name.
        const field = JSON.parse(lastString) as string;
        const fields = open[open.length - 1]!;
        if (fields.has(field)) return true;
        fields.add(field);
        break;
      }
    }
  }
  return false;
}

function decisionRef(out: Json): string {
  return typeof out.decision_ref === "string" ? out.decision_ref : "";
}

function parseVerdict(out: Json): Verdict {
  const v = out.verdict;
  if (isObject(v)) {
    const { kind, reason } = v;
    if (kind === "ADMIT" || kind === "DEFER" || kind === "SHED" || kind === "DENY") {
      return { kind, reason, wakeAt: parseTime(v.wake_at) };
    }
  }
  throw new Degraded("response has no verdict");
}

function parseLease(lease: unknown, ref: string): LeaseFields {
  // The id must be printable with no whitespace.
  if (!isObject(lease) || typeof lease.id !== "string" || !/^[^\p{C}\p{Z}]+$/u.test(lease.id)) {
    throw new Degraded("admit-without-lease", ref);
  }
  const unitId = lease.unit_id;
  const declared = lease.declared ?? {};
  const expiresAt = parseTime(lease.expires_at);
  if (
    (unitId !== undefined && typeof unitId !== "string") ||
    !isObject(declared) ||
    !Object.values(declared).every((n) => Number.isSafeInteger(n)) ||
    (lease.expires_at != null && !expiresAt)
  ) {
    throw new Degraded("malformed lease", ref);
  }
  return { id: lease.id, unitId, declared: declared as Quantities, expiresAt };
}

function parseTime(v: unknown): Date | undefined {
  if (typeof v !== "string") return undefined;
  const m = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?(Z|[+-]\d\d:\d\d)$/.exec(v);
  if (!m) return undefined;
  // Go emits up to nine fractional digits; Date takes three.
  const t = new Date(`${m[1]}.${(m[2] ?? "").slice(0, 3).padEnd(3, "0")}${m[3]}`);
  return Number.isNaN(t.getTime()) ? undefined : t;
}
