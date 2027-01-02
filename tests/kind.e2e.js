// Run explicitly with node --test tests/kind.e2e.js. This creates a real cluster.
const assert = require("node:assert/strict");
const { execFileSync, spawn } = require("node:child_process");
const { randomBytes } = require("node:crypto");
const { once } = require("node:events");
const { mkdtempSync, rmSync } = require("node:fs");
const { createServer } = require("node:net");
const { tmpdir } = require("node:os");
const { join } = require("node:path");
const { test } = require("node:test");
const { setTimeout: sleep } = require("node:timers/promises");

const clusterConfig = `
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
- role: control-plane
- role: worker
`;

const probePod = `
apiVersion: v1
kind: Pod
metadata:
  name: probe
spec:
  terminationGracePeriodSeconds: 1
  containers:
  - name: probe
    image: busybox:1.37.0
    command: ["sleep", "3600"]
    readinessProbe:
      exec:
        command: ["test", "-f", "/tmp/ready"]
      periodSeconds: 1
      failureThreshold: 1
`;

async function freePort() {
  const server = createServer().listen(0, "127.0.0.1");
  await once(server, "listening");
  const { port } = server.address();
  server.close();
  return port;
}

// Never accept an empty or stale snapshot as evidence of deletion.
function checkMap(map, context, worker, health) {
  assert.equal(map.context, context);
  assert.equal(map.staleSince, undefined);
  assert.ok(map.nodes.some(n => n.name === worker && n.ready), "missing ready worker");
  assert.ok(map.pods.some(p => p.namespace === "kube-system"), "missing system pods");
  const pods = map.pods.filter(p => p.namespace === "default" && p.name === "probe");
  if (health === "absent") {
    assert.equal(pods.length, 0);
  } else {
    assert.equal(pods.length, 1);
    const [pod] = pods;
    assert.equal(pod.node, worker);
    assert.equal(pod.phase, "Running");
    assert.equal(pod.readyCondition, health === "Ready" ? "True" : "False");
    assert.equal(pod.health, health);
  }
}

test("live pod placement, readiness changes and deletion", async t => {
  const dir = mkdtempSync(join(tmpdir(), "kutopo-kind-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const env = { ...process.env, KUBECONFIG: join(dir, "config") };
  const cluster = "kutopo-" + randomBytes(6).toString("hex");
  const worker = cluster + "-worker";
  const context = "kind-" + cluster;
  const binary = join(dir, "kutopo");
  const run = (command, args, input) => execFileSync(command, args, {
    env, input, encoding: "utf8", timeout: 300_000, stdio: ["pipe", "pipe", "inherit"],
  }).trim();
  const kubectl = (...args) => run("kubectl", ["--context", context, ...args]);

  run("go", ["build", "-o", binary, "."]);
  let app;
  try {
    run("kind", ["create", "cluster", "--name", cluster, "--kubeconfig", env.KUBECONFIG,
      "--wait", "120s", "--config", "-"], clusterConfig);
    kubectl("wait", "--for=condition=Ready", "nodes", "--all", "--timeout=120s");
    const port = await freePort();
    app = spawn(binary, ["--context", context, "--port", String(port)], { env, stdio: "inherit" });

    // Keep the same server and informers for the entire lifecycle.
    async function expectMap(health) {
      const deadline = Date.now() + 45_000;
      let lastError;
      do {
        assert.equal(app.exitCode ?? app.signalCode, null, "kutopo exited before " + health);
        try {
          const res = await fetch(`http://127.0.0.1:${port}/api/topology`, {
            signal: AbortSignal.timeout(3000),
          });
          assert.equal(res.status, 200);
          const map = await res.json();
          checkMap(map, context, worker, health);
          t.diagnostic(`${worker} / default/probe: ${health}`);
          return;
        } catch (error) {
          lastError = error;
          await sleep(500);
        }
      } while (Date.now() < deadline);
      throw new Error(`Timed out waiting for default/probe to be ${health}: ${lastError.message}`,
        { cause: lastError });
    }

    await expectMap("absent");
    run("kubectl", ["--context", context, "create", "-f", "-"], probePod);
    kubectl("wait", "--for=jsonpath={.status.phase}=Running", "pod/probe", "--timeout=120s");
    kubectl("wait", "--for=condition=Ready=false", "pod/probe", "--timeout=45s");
    assert.equal(kubectl("get", "pod/probe", "-o", "jsonpath={.spec.nodeName}"), worker);
    await expectMap("NotReady");
    kubectl("exec", "probe", "--", "touch", "/tmp/ready");
    kubectl("wait", "--for=condition=Ready", "pod/probe", "--timeout=45s");
    await expectMap("Ready");
    kubectl("exec", "probe", "--", "rm", "/tmp/ready");
    kubectl("wait", "--for=condition=Ready=false", "pod/probe", "--timeout=45s");
    await expectMap("NotReady");
    kubectl("delete", "pod/probe", "--timeout=45s");
    await expectMap("absent");
  } catch (error) {
    if (app) {
      try {
        t.diagnostic(kubectl("get", "pod/probe", "-o", "wide", "--request-timeout=5s"));
      } catch { /* Keep the original failure if the cluster is unreachable. */ }
    }
    throw error;
  } finally {
    app?.kill();
    run("kind", ["delete", "cluster", "--name", cluster, "--kubeconfig", env.KUBECONFIG]);
  }
});
