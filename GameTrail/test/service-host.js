const { spawn, spawnSync } = require("node:child_process");
const { once } = require("node:events");
const fs = require("node:fs");
const path = require("node:path");
const os = require("node:os");
const { setTimeout: delay } = require("node:timers/promises");

let builtHost;
const hosts = new WeakMap();

function hostPath() {
  const configured = process.env.GAMETRAIL_TEST_HOST || process.env.GAMETRAIL_TEST_EXE;
  if (configured) return path.resolve(configured);
  if (builtHost) return builtHost;

  const directory = fs.mkdtempSync(path.join(os.tmpdir(), "gametrail-go-test-"));
  const executable = path.join(directory, process.platform === "win32" ? "GameTrail-host.exe" : "GameTrail-host");
  const result = spawnSync("go", ["build", "-tags", "purego", "-o", executable, "."], {
    cwd: path.resolve(__dirname, ".."),
    env: {
      ...process.env,
      GOOS: process.platform === "win32" ? "windows" : process.platform,
      GOARCH: process.arch === "x64" ? "amd64" : process.arch,
    },
    encoding: "utf8",
    windowsHide: true,
  });
  if (result.status !== 0) {
    fs.rmSync(directory, { recursive: true, force: true });
    throw new Error("Go host build failed: " + (result.stderr || result.error));
  }
  builtHost = executable;
  process.on("exit", () => {
    try { fs.rmSync(directory, { recursive: true, force: true }); } catch {}
  });
  return executable;
}

function spawnHost(options = {}) {
  // Capture the address from this exact child, never from an arbitrary data file.
  const child = spawn(hostPath(), ["--service"], {
    ...options,
    cwd: options.cwd || path.resolve(__dirname, ".."),
    stdio: ["ignore", "pipe", "inherit"],
    windowsHide: true,
  });
  let resolveReady, rejectReady;
  const ready = new Promise((resolve, reject) => { resolveReady = resolve; rejectReady = reject; });
  ready.catch(() => {});
  const exited = once(child, "exit");
  exited.catch(() => {});
  const state = { ready, exited, address: null, stopping: null };
  hosts.set(child, state);
  let output = "";
  child.stdout.on("data", bytes => {
    output = (output + bytes.toString()).slice(-16384);
    const match = output.match(/(?:^|\n)GameTrail listening on (http:\/\/127\.0\.0\.1:(\d+))\r?\n/);
    if (match && Number(match[2]) > 0 && Number(match[2]) <= 65535) {
      state.address = match[1];
      resolveReady(state.address);
    }
  });
  child.once("error", rejectReady);
  child.once("exit", () => rejectReady(new Error("Go host exited before reporting its address")));
  return child;
}

function hostReady(child) {
  const state = hosts.get(child);
  if (!state) throw new Error("Unknown test host");
  return state.ready;
}

async function stopHost(child) {
  const state = hosts.get(child);
  if (!state) throw new Error("Unknown test host");
  if (state.stopping) return state.stopping;
  state.stopping = (async () => {
    if (child.exitCode !== null || child.signalCode !== null) return;
    const address = state.address;
    const request = (route, method = "POST") => fetch(address + route, {
      method,
      ...(method === "POST" ? { headers: { "Content-Type": "application/json" }, body: "{}" } : {}),
      redirect: "error",
      signal: AbortSignal.timeout(1500),
    });
    if (address) {
      await request("/api/stop").catch(() => {});
      const deadline = Date.now() + 5000;
      while (Date.now() < deadline && child.exitCode === null) {
        const snapshot = await request("/api/state", "GET").then(response => response.json()).catch(() => null);
        if (!snapshot || snapshot.job?.status !== "running") break;
        await delay(50);
      }
      await request("/api/quit").catch(() => {});
      await Promise.race([state.exited, delay(3000)]);
    }
    if (child.exitCode === null && child.signalCode === null) {
      if (process.platform === "win32") {
        spawnSync("taskkill", ["/PID", String(child.pid), "/T", "/F"], { windowsHide: true, stdio: "ignore" });
      } else child.kill("SIGTERM");
      await Promise.race([state.exited, delay(5000)]);
    }
    if (child.exitCode === null && child.signalCode === null) throw new Error("Go test host did not exit");
  })();
  return state.stopping;
}

module.exports = { spawnHost, hostPath, hostReady, stopHost };
