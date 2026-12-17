import { spawn } from "node:child_process";
import { once } from "node:events";
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

const FRONTEND_PATH = resolve("com.xsec.desktop/frontend/index.js");
const LOOPBACK_HOST = "127.0.0.1";
const HTTP_OK = 200;
const HTTP_NOT_FOUND = 404;
const HTTP_ERROR = 500;
const DEVTOOLS_TIMEOUT_MS = 20000;
const DEVTOOLS_POLL_MS = 80;
const CDP_TIMEOUT_MS = 15000;
const RM_MAX_RETRIES = 10;
const RM_RETRY_DELAY_MS = 100;
const STDERR_TAIL = 1000;

const CHROME_CANDIDATES = [
  process.env.CHROME_BIN,
  "/usr/bin/google-chrome",
  "/usr/bin/google-chrome-stable",
  "/usr/bin/chromium",
  "/usr/bin/chromium-browser",
  "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
];

const sleep = (ms: number) => new Promise((done) => setTimeout(done, ms));

function findChrome(): string {
  const binary = CHROME_CANDIDATES.find((item) => item && existsSync(item));
  if (!binary) throw new Error("Chrome or Chromium not found; set CHROME_BIN");
  return binary;
}

function readBody(request: import("node:http").IncomingMessage): Promise<{ method: string; params: unknown }> {
  return new Promise((resolveBody, rejectBody) => {
    const chunks: Buffer[] = [];
    request.on("data", (chunk: Buffer) => chunks.push(chunk));
    request.on("end", () => {
      try { resolveBody(JSON.parse(Buffer.concat(chunks).toString("utf8"))); }
      catch (error) { rejectBody(error); }
    });
    request.on("error", rejectBody);
  });
}

function pageMarkup(): string {
  return `<!doctype html><html><body><main id="root"></main><script type="module">
import { activate } from "/frontend/index.js";
let current = null;
let storedState = undefined;
const stateUpdates = [];
const dataListeners = new Map();
const encoder = new TextEncoder();
globalThis.__trafficTest = {
  mount(context, initialState) {
    if (current) current.dispose();
    storedState = initialState === undefined ? undefined : JSON.parse(JSON.stringify(initialState));
    stateUpdates.length = 0;
    dataListeners.clear();
    const host = {
      apiVersion: 2,
      context,
      getState() { return storedState; },
      setState(value, options) {
        storedState = value === undefined ? undefined : JSON.parse(JSON.stringify(value));
        stateUpdates.push({ value: storedState, dirty: Boolean(options?.dirty) });
      },
      async request(method, params) {
        const res = await fetch("/rpc", {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify({ method, params }),
        });
        const payload = await res.json();
        if (!res.ok) throw new Error(payload.error || "RPC failed");
        if (Array.isArray(payload.streamPackets)) {
          queueMicrotask(() => {
            for (const item of payload.streamPackets) {
              const bytes = encoder.encode(JSON.stringify(item.packet)).buffer;
              for (const fn of dataListeners.get(item.stream) || []) fn(bytes);
            }
          });
        }
        return payload.result;
      },
      onContext() { return { dispose() {} }; },
      onTheme() { return { dispose() {} }; },
      onData(stream, listener) {
        const set = dataListeners.get(stream) || new Set();
        set.add(listener);
        dataListeners.set(stream, set);
        return { dispose() { set.delete(listener); } };
      },
    };
    const root = document.getElementById("root");
    root.replaceChildren();
    current = activate(host);
    current.mount(root, context);
  },
  serialize() {
    const value = current?.serializeState?.();
    return value === undefined ? undefined : JSON.parse(JSON.stringify(value));
  },
  lastStateUpdate() { return stateUpdates.at(-1) ?? null; },
  dispose() { current?.dispose(); current = null; },
};
</script></body></html>`;
}

function startServer(handleRpc: (method: string, params: unknown) => Promise<unknown> | unknown) {
  const bundle = readFileSync(FRONTEND_PATH);
  const html = pageMarkup();
  const server = createServer(async (request, response) => {
    const pathname = new URL(request.url || "/", `http://${LOOPBACK_HOST}`).pathname;
    if (pathname === "/") {
      response.writeHead(HTTP_OK, { "content-type": "text/html; charset=utf-8", "cache-control": "no-store" });
      response.end(html);
      return;
    }
    if (pathname === "/frontend/index.js") {
      response.writeHead(HTTP_OK, { "content-type": "text/javascript; charset=utf-8", "cache-control": "no-store" });
      response.end(bundle);
      return;
    }
    if (pathname === "/rpc" && request.method === "POST") {
      try {
        const { method, params } = await readBody(request);
        const outcome = await handleRpc(method, params);
        const wrapped = outcome && typeof outcome === "object" && "__streamPackets" in (outcome as Record<string, unknown>)
          ? { result: (outcome as { result: unknown }).result, streamPackets: (outcome as { __streamPackets: unknown }).__streamPackets }
          : { result: outcome };
        response.writeHead(HTTP_OK, { "content-type": "application/json" });
        response.end(JSON.stringify(wrapped));
      } catch (error) {
        response.writeHead(HTTP_ERROR, { "content-type": "application/json" });
        response.end(JSON.stringify({ error: error instanceof Error ? error.message : String(error) }));
      }
      return;
    }
    response.writeHead(HTTP_NOT_FOUND).end();
  });
  return new Promise<typeof server>((done) => server.listen(0, LOOPBACK_HOST, () => done(server)));
}

async function launchChrome(profileDir: string) {
  const binary = findChrome();
  const child = spawn(binary, [
    "--headless=new", "--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage",
    "--no-first-run", "--no-default-browser-check", "--remote-debugging-port=0",
    "--remote-allow-origins=*", `--user-data-dir=${profileDir}`, "about:blank",
  ], { stdio: ["ignore", "ignore", "pipe"] });
  let stderr = "";
  child.stderr.on("data", (chunk: Buffer) => { stderr = (stderr + chunk.toString("utf8")).slice(-STDERR_TAIL); });
  const portFile = join(profileDir, "DevToolsActivePort");
  const deadline = Date.now() + DEVTOOLS_TIMEOUT_MS;
  while (Date.now() <= deadline) {
    if (existsSync(portFile)) {
      const [port, path] = readFileSync(portFile, "utf8").split("\n");
      if (port && path?.trim()) return { child, wsUrl: `ws://${LOOPBACK_HOST}:${port}${path.trim()}` };
    }
    if (child.exitCode !== null) break;
    await sleep(DEVTOOLS_POLL_MS);
  }
  child.kill();
  throw new Error(`Chrome failed to start: ${stderr.trim() || binary}`);
}

async function connectCdp(wsUrl: string) {
  const socket = new WebSocket(wsUrl);
  await new Promise<void>((resolveOpen, rejectOpen) => {
    socket.addEventListener("open", () => resolveOpen(), { once: true });
    socket.addEventListener("error", () => rejectOpen(new Error("CDP WebSocket error")), { once: true });
  });
  let seq = 0;
  const inflight = new Map<number, { resolve: (value: unknown) => void; reject: (error: Error) => void }>();
  socket.addEventListener("message", (event) => {
    const packet = JSON.parse(String(event.data));
    if (!packet.id || !inflight.has(packet.id)) return;
    const entry = inflight.get(packet.id)!;
    inflight.delete(packet.id);
    if (packet.error) entry.reject(new Error(packet.error.message || "CDP error"));
    else entry.resolve(packet.result);
  });
  const send = (method: string, params: Record<string, unknown> = {}, sessionId?: string) =>
    new Promise<Record<string, unknown>>((resolveCall, rejectCall) => {
      const id = ++seq;
      const timer = setTimeout(() => { inflight.delete(id); rejectCall(new Error(`CDP timeout: ${method}`)); }, CDP_TIMEOUT_MS);
      inflight.set(id, {
        resolve: (value) => { clearTimeout(timer); resolveCall(value as Record<string, unknown>); },
        reject: (error) => { clearTimeout(timer); rejectCall(error); },
      });
      socket.send(JSON.stringify(sessionId ? { id, method, params, sessionId } : { id, method, params }));
    });
  return { socket, send };
}

export async function openTrafficChrome(handleRpc: (method: string, params: unknown) => Promise<unknown> | unknown) {
  const profileDir = mkdtempSync(join(tmpdir(), "xsec-traffic-chrome-"));
  const server = await startServer(handleRpc);
  const address = server.address();
  if (!address || typeof address === "string") throw new Error("Server address unavailable");
  const { child, wsUrl } = await launchChrome(profileDir);
  const cdp = await connectCdp(wsUrl);
  const target = await cdp.send("Target.createTarget", { url: `http://${LOOPBACK_HOST}:${address.port}/` });
  const attached = await cdp.send("Target.attachToTarget", { targetId: target.targetId, flatten: true });
  const sessionId = String(attached.sessionId);
  await cdp.send("Runtime.enable", {}, sessionId);

  const evalPage = async <T = unknown>(expression: string): Promise<T> => {
    const outcome = await cdp.send("Runtime.evaluate", {
      expression, awaitPromise: true, returnByValue: true,
    }, sessionId);
    if (outcome.exceptionDetails) {
      const details = outcome.exceptionDetails as { exception?: { description?: string }; text?: string };
      throw new Error(details.exception?.description || details.text || "Page evaluation error");
    }
    return (outcome.result as { value?: T } | undefined)?.value as T;
  };

  const readyDeadline = Date.now() + CDP_TIMEOUT_MS;
  while (Date.now() <= readyDeadline) {
    if (await evalPage<boolean>("Boolean(globalThis.__trafficTest)")) break;
    await sleep(DEVTOOLS_POLL_MS);
  }
  if (!(await evalPage<boolean>("Boolean(globalThis.__trafficTest)"))) {
    throw new Error("Traffic test harness module did not initialize");
  }

  const close = async () => {
    await evalPage("globalThis.__trafficTest?.dispose?.()");
    const exited = child.exitCode !== null ? Promise.resolve() : once(child, "exit");
    await cdp.send("Browser.close");
    cdp.socket.close();
    await exited;
    await new Promise<void>((done) => server.close(() => done()));
    rmSync(profileDir, { recursive: true, force: true, maxRetries: RM_MAX_RETRIES, retryDelay: RM_RETRY_DELAY_MS });
  };

  return { evalPage, close };
}
