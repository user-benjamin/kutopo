// Run the embedded console with its vendored DataSet and a minimal DOM.
// No browser, cluster or npm packages needed.
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const { test } = require("node:test");
const vm = require("node:vm");
const { DataSet } = require("../static/vis-network.min.js");

const html = readFileSync(join(__dirname, "../static/index.html"), "utf8");
const script = html.match(/<script>([\s\S]*?)<\/script>/)[1];
const node = { name: "worker", ready: true };
const pod = {
  name: "api", namespace: "prod", node: "worker", phase: "Running", health: "Ready",
  readyCondition: "True", readyContainers: 1, totalContainers: 1, restarts: 0,
};
const empty = { nodes: [], pods: [] };
const populated = { nodes: [node], pods: [pod] };

function consoleUI() {
  const elements = {};
  function element() {
    const classes = new Set();
    return {
      classList: { add: c => classes.add(c), remove: c => classes.delete(c), contains: c => classes.has(c) },
      style: {}, children: [], prepend(row) { this.children.unshift(row); }, addEventListener() {},
    };
  }
  const context = vm.createContext({
    document: { getElementById: id => elements[id] ??= element(), createElement: element },
    getComputedStyle: () => ({ getPropertyValue: name => name }),
    vis: { DataSet, Network: class { on() {} fit() {} } },
    setInterval() {},
    fetch: async () => ({ ok: true, json: async () => context.snapshot }),
  });
  // Drive polls explicitly so tests can change the response between renders.
  vm.runInContext(script.replace(/^poll\(\);$/m, ""), context);
  return {
    elements, ...vm.runInContext("({ nodesDS, edgesDS, showPanel, setView })", context),
    async poll(snapshot) {
      context.snapshot = { context: "test", fetchedAt: new Date().toISOString(), ...snapshot };
      await context.poll();
    },
  };
}

test("empty startup and removal clear the map, sidebar and open details", async () => {
  const ui = consoleUI();
  await ui.poll(empty);
  assert.equal(ui.elements.counts.textContent, "0 nodes · 0 pods");
  await ui.poll(populated);
  ui.showPanel("pod:prod/api");
  assert.ok(ui.elements.panel.classList.contains("open"));
  await ui.poll({ nodes: [node], pods: [] });
  assert.deepEqual(ui.nodesDS.getIds(), ["node:worker"]);
  assert.equal(ui.edgesDS.length, 0);
  assert.doesNotMatch(ui.elements.tree.innerHTML, /prod\/api/);
  assert.ok(!ui.elements.panel.classList.contains("open"));
  await ui.poll(empty);
  assert.equal(ui.nodesDS.length, 0);
  assert.equal(ui.elements.banner.style.display, "none");
});

test("a lost node returns to the cluster view and preserves its stale pods", async () => {
  const ui = consoleUI();
  await ui.poll(populated);
  ui.setView({ mode: "node", node: "worker" });
  ui.showPanel("pod:prod/api");
  const waiting = { ...pod, name: "waiting", node: "", phase: "Pending", health: "Pending" };
  await ui.poll({ nodes: [], pods: [{ ...pod, stale: true, health: "Stale" }, waiting] });
  assert.match(ui.elements.tree.innerHTML, /Missing node: worker/);
  assert.match(ui.elements.tree.innerHTML, /Unscheduled/);
  assert.match(ui.elements.panel.innerHTML, /Stale/);
  assert.equal(ui.edgesDS.get("e:pod:prod/api").from, "group:worker");
  assert.equal(ui.edgesDS.get("e:pod:prod/waiting").from, "group:");
  await ui.poll(populated);
  assert.equal(ui.nodesDS.get("group:worker"), null);
  assert.equal(ui.edgesDS.get("e:pod:prod/api").from, "node:worker");
  assert.doesNotMatch(ui.elements.panel.innerHTML, /Stale/);
});

test("retry a failed render and update watch warnings even with identical objects", async () => {
  const ui = consoleUI();
  ui.nodesDS.update = () => { throw Error("render failed"); };
  await ui.poll(populated);
  assert.equal(ui.elements.banner.style.display, "block");
  assert.match(ui.elements.banner.textContent, /map refresh failed: render failed/);
  delete ui.nodesDS.update;
  await ui.poll(populated);
  assert.equal(ui.nodesDS.length, 2);
  assert.equal(ui.elements.banner.style.display, "none");
  await ui.poll({ ...populated, staleSince: new Date().toISOString() });
  assert.match(ui.elements.banner.textContent, /watch stream degraded/);
  assert.equal(ui.elements.banner.style.display, "block");
  await ui.poll(populated);
  assert.equal(ui.elements.banner.style.display, "none");
});

test("readiness changes update the map, legend, tree, panel and ticker without a phase change", async () => {
  const ui = consoleUI();
  const { elements, nodesDS } = ui;
  await ui.poll(populated);
  ui.showPanel("pod:prod/api");
  assert.equal(nodesDS.get("pod:prod/api").color.background, "--status-good");
  await ui.poll({ nodes: [node], pods: [{ ...pod, health: "NotReady", readyCondition: "False" }] });
  assert.equal(nodesDS.get("pod:prod/api").color.background, "--status-warning");
  assert.match(elements.tree.innerHTML, /title="Not Ready"/);
  assert.match(elements.legend.innerHTML, /Not Ready <span class="count">1/);
  assert.match(elements.panel.innerHTML, /phase<\/dt><dd>Running/);
  assert.match(elements.panel.innerHTML, /pod ready<\/dt><dd>False/);
  assert.match(elements.panel.innerHTML, /containers<\/dt><dd>1\/1 ready/);
  assert.match(elements.ticker.children[0].innerHTML, /Ready → Not Ready/);
  await ui.poll(populated);
  assert.equal(nodesDS.get("pod:prod/api").color.background, "--status-good");
  assert.match(elements.ticker.children[0].innerHTML, /Not Ready → Ready/);
});

test("surface current failures and distinguish previous exits from current state", async () => {
  const ui = consoleUI();
  const containers = [
    { name: "setup", init: true, state: "Terminated", reason: "Completed", exitCode: 0, restarts: 0 },
    { name: "app", state: "Waiting", reason: "CrashLoopBackOff", restarts: 2,
      lastExit: { reason: "OOMKilled <test>", code: 137 } },
  ];
  for (const health of ["CrashLoopBackOff", "ImagePullBackOff", "ErrImagePull"]) {
    containers[1].reason = health;
    await ui.poll({ nodes: [node], pods: [{ ...pod, health, containers, readyCondition: "False", restarts: 2 }] });
    ui.showPanel("pod:prod/api");
    assert.equal(ui.nodesDS.get("pod:prod/api").color.background, "--status-critical");
    assert.ok(ui.elements.legend.innerHTML.includes(health));
    assert.ok(ui.elements.panel.innerHTML.includes("Waiting · " + health));
    assert.match(ui.elements.panel.innerHTML, /setup \(init\)/);
    assert.match(ui.elements.panel.innerHTML, /Completed · exit 0/);
    assert.match(ui.elements.panel.innerHTML, /OOMKilled &lt;test&gt; · exit 137/);
  }
  await ui.poll({ nodes: [node], pods: [{ ...pod, health: "unrecognized" }] });
  assert.equal(ui.nodesDS.get("pod:prod/api").title, "Unknown");
});
