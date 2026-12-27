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
  const handlers = {};
  const timers = new Set();
  function element() {
    const classes = new Set();
    return {
      classList: { add: c => classes.add(c), remove: c => classes.delete(c), contains: c => classes.has(c) },
      style: {}, children: [], prepend(row) { this.children.unshift(row); }, addEventListener(type, fn) { this["on" + type] = fn; },
    };
  }
  const context = vm.createContext({
    window: element(),
    document: { getElementById: id => elements[id] ??= element(), createElement: element },
    getComputedStyle: () => ({ getPropertyValue: name => name }),
    vis: { DataSet, Network: class {
      on(event, fn) { handlers[event] = fn; }
      setSize() {}
      redraw() {}
      fit({ nodes }) { this.fitted = nodes; }
    } },
    setTimeout(fn) { timers.add(fn); return fn; },
    clearTimeout(fn) { timers.delete(fn); },
    setInterval() {},
    fetch: async () => ({ ok: true, json: async () => context.snapshot }),
  });
  // Drive polls explicitly so tests can change the response between renders.
  vm.runInContext(script.replace(/^poll\(\);$/m, ""), context);
  return {
    elements, ...vm.runInContext("({ nodesDS, edgesDS, network, showPanel, setView })", context),
    click(id, event = "click") { handlers[event]({ nodes: id ? [id] : [] }); },
    flushTimers() {
      for (const fn of [...timers]) {
        timers.delete(fn);
        fn();
      }
    },
    async poll(snapshot) {
      context.snapshot = { context: "test", fetchedAt: new Date().toISOString(), ...snapshot };
      await context.poll();
    },
  };
}

test("node details wait for a single click and never override a later action", async () => {
  const ui = consoleUI();
  await ui.poll(populated);
  const open = () => ui.elements.panel?.classList.contains("open");
  ui.click("node:worker");
  assert.ok(!open());
  ui.flushTimers();
  assert.ok(open());
  ui.click(null);
  assert.ok(!open());

  ui.click("node:worker");
  ui.click("pod:prod/api");
  assert.ok(open());
  ui.flushTimers();
  assert.match(ui.elements.panel.innerHTML, /<h2>api<\/h2>/);
  // Switching an already open panel doesn't resize the canvas.
  ui.click("node:worker");
  assert.match(ui.elements.panel.innerHTML, /<h2>worker<\/h2>/);
  ui.click(null);
  ui.click("node:worker");
  ui.click("node:worker");
  ui.click("node:worker", "doubleClick");
  ui.flushTimers();
  assert.ok(!open());
  assert.match(ui.elements.crumb.innerHTML, /crumb-up/);
});

test("shortened pod labels keep distinct prefixes and the full name on hover", async () => {
  const ui = consoleUI();
  const pods = ["kube-scheduler", "kube-controller-manager"].map(name =>
    ({ ...pod, name: name + "-demo-control-plane", restarts: 2 }));
  await ui.poll({ nodes: [node], pods });
  const [first, second] = pods.map(p => ui.nodesDS.get("pod:prod/" + p.name));
  assert.notEqual(first.label, second.label);
  assert.equal(first.title, "prod/" + pods[0].name + "\nReady");
});

test("control-plane labels stay distinct as restart counts grow", async () => {
  const ui = consoleUI();
  const host = { ...node, name: "kutopo-demo-control-plane" };
  const components = ["kube-apiserver", "kube-controller-manager", "kube-scheduler"];
  for (const restarts of [0, 2, 10, 100, 10000]) {
    const pods = components.map(component => ({
      ...pod, node: host.name, name: component + "-" + host.name, restarts,
    }));
    await ui.poll({ nodes: [host], pods });
    for (const p of pods) {
      const id = "pod:prod/" + p.name;
      const { label, title } = ui.nodesDS.get(id);
      assert.ok(label.startsWith(p.name.slice(0, 8)), label);
      assert.ok(label.length <= 16, label);
      if (restarts) assert.ok(label.endsWith("↺" + restarts), label);
      assert.equal(title, "prod/" + p.name + "\nReady");
      ui.showPanel(id);
      assert.ok(ui.elements.panel.innerHTML.includes("<h2>" + p.name + "</h2>"));
    }
  }
  ui.setView({ mode: "node", node: host.name });
  const id = "pod:prod/kube-apiserver-" + host.name;
  assert.equal(ui.nodesDS.get(id).label, "kube-apiserver ↺10000");
});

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
  assert.match(elements.tree.innerHTML, /title="prod\/api · Not Ready"/);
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
  assert.equal(ui.nodesDS.get("pod:prod/api").title, "prod/api\nUnknown");
});

function inventory(count, perNode) {
  const nodes = Array.from({ length: count }, (_, i) => ({ ...node, name: "worker-" + i }));
  const pods = nodes.flatMap(n => Array.from({ length: perNode }, (_, i) =>
    ({ ...pod, name: n.name + "-api-" + i, node: n.name })));
  return { nodes, pods };
}

test("the tallest group reserves space above the next row, including pod 17", async () => {
  const ui = consoleUI();
  const snap = inventory(5, 17);
  snap.pods = snap.pods.filter(p => p.node === "worker-0");
  await ui.poll(snap);
  const last = ui.nodesDS.get("pod:prod/worker-0-api-16");
  const next = ui.nodesDS.get("node:worker-3");
  assert.equal(next.y, ui.nodesDS.get("node:worker-4").y);
  assert.equal(last.x, next.x);
  assert.ok(next.y - last.y >= 80, "clearance was " + (next.y - last.y));
  const crowded = inventory(5, 35);
  crowded.pods = crowded.pods.filter(p => p.node === "worker-2");
  await ui.poll(crowded);
  assert.ok(ui.nodesDS.get("node:worker-4").y - ui.nodesDS.get("pod:prod/worker-2-api-34").y >= 80);
});

test("surviving pods keep their slots when earlier names arrive and leave", async () => {
  const ui = consoleUI();
  const snap = inventory(3, 10);
  await ui.poll(snap);
  const coords = id => {
    const { x, y } = ui.nodesDS.get("pod:prod/" + id);
    return [x, y];
  };
  const pos = coords("worker-0-api-7");
  const first = coords("worker-0-api-0");
  await ui.poll({ ...snap, pods: snap.pods.slice(1) });
  assert.deepEqual(coords("worker-0-api-7"), pos);
  await ui.poll({ ...snap, pods: [{ ...pod, node: "worker-0", name: "abc" }, ...snap.pods.slice(1)] });
  assert.deepEqual(coords("abc"), first);
  assert.deepEqual(coords("worker-0-api-7"), pos);
});

test("collapsed summaries track health and preserve totals through drill-down and refresh", async () => {
  const ui = consoleUI();
  const snap = inventory(25, 20);
  snap.pods[0].health = "Pending";
  snap.pods[1].health = "CrashLoopBackOff";
  await ui.poll(snap);
  const { nodesDS, edgesDS, elements } = ui;
  const id = "node:worker-0";
  assert.equal(nodesDS.length, 25);
  assert.equal(edgesDS.length, 0);
  assert.match(nodesDS.get(id).label, /18\/20 ready\n1 CrashLoopBackOff/);
  assert.equal(nodesDS.get(id).color.border, "--status-critical");
  assert.match(nodesDS.get(id).title, /1 Pending/);
  assert.match(elements.legend.innerHTML, /Ready <span class="count">498/);
  assert.doesNotMatch(elements.tree.innerHTML, /worker-0-api/);
  ui.showPanel(id);
  assert.match(elements.panel.innerHTML, /pods<\/dt><dd>20/);

  ui.setView({ mode: "node", node: "worker-0" });
  assert.equal(nodesDS.length, 21);
  assert.equal(edgesDS.length, 20);
  assert.match(elements.tree.innerHTML, /worker-0-api-0/);
  ui.setView({ mode: "cluster", node: null });
  assert.equal(nodesDS.length, 25);
  const fitted = ui.network.fitted;
  await ui.poll(inventory(25, 20));
  assert.match(nodesDS.get(id).label, /20\/20 ready$/);
  assert.equal(nodesDS.get(id).color.border, "--status-good");
  assert.equal(ui.network.fitted, fitted, "health updates must preserve pan and zoom");
});

test("successful jobs remain visible without changing the healthy node border", async () => {
  const ui = consoleUI();
  const snap = inventory(25, 20);
  const summary = () => ui.nodesDS.get("node:worker-0");
  snap.pods[0].health = "Succeeded";
  await ui.poll(snap);
  assert.match(summary().label, /19\/20 ready\n1 Completed/);
  assert.equal(summary().color.border, "--status-good");
  snap.pods[1].health = "Failed";
  await ui.poll(snap);
  assert.match(summary().label, /1 Failed/);
  assert.match(summary().title, /1 Completed/);
  assert.equal(summary().color.border, "--status-critical");
  snap.pods[1].health = "Ready";
  snap.nodes[0].ready = false;
  await ui.poll(snap);
  assert.match(summary().label, /NOT READY/);
  assert.equal(summary().color.border, "--status-critical");
});

test("missing nodes and long replicas retain distinguishing suffixes and full hover names", async () => {
  const ui = consoleUI();
  const missing = "production-west-worker-pool-000042";
  const pods = ["abcde", "fghij"].map(suffix => ({
    ...pod, name: "payments-background-worker-7dcd9b8b9f-" + suffix, node: missing, health: "Stale",
  }));
  await ui.poll({ nodes: [], pods });
  const tree = ui.elements.tree.innerHTML;
  for (const p of pods) {
    assert.ok(tree.includes('title="prod/' + p.name + ' · Stale"'));
    assert.ok(tree.includes("</span>" + p.name.slice(-6) + "</span>"));
  }
  ui.elements["fold-all"].onclick();
  const box = ui.nodesDS.get("group:" + missing);
  assert.match(box.label, /^Missing node\nproduction-w…000042\n/);
  assert.ok(box.title.includes(missing));
});

test("a 5,000-pod inventory opens folded, supports selective expansion and fits the whole map", async () => {
  const ui = consoleUI();
  const snap = inventory(100, 50);
  await ui.poll(snap);
  const { nodesDS, edgesDS, elements } = ui;
  assert.equal(nodesDS.length, 100);
  assert.equal(elements["fold-all"].textContent, "Expand all");
  const item = { dataset: { id: "node:worker-3" } };
  elements.tree.onclick({ target: { closest: () => item } });
  assert.equal(nodesDS.length, 150);
  assert.equal(edgesDS.length, 50);
  assert.equal(ui.network.fitted.length, 51);
  elements.fit.onclick();
  assert.equal(ui.network.fitted.length, 150);
  snap.pods[150].health = "NotReady";
  await ui.poll(snap);
  assert.equal(nodesDS.get("pod:prod/worker-3-api-0").color.background, "--status-warning");
  elements["fold-all"].onclick();
  assert.equal(nodesDS.length, 100);
  assert.match(nodesDS.get(item.dataset.id).label, /1 Not Ready/);
  elements["fold-all"].onclick();
  assert.equal(nodesDS.length, 5100);
  assert.equal(edgesDS.length, 5000);
});

test("missing nodes and unscheduled groups retain distinct summaries and expand to the right pods", async () => {
  const ui = consoleUI();
  const snap = inventory(1, 201);
  snap.nodes = [];
  for (const p of snap.pods) p.health = "Stale";
  snap.pods.push({ ...pod, node: "", health: "Pending" });
  await ui.poll(snap);
  assert.match(ui.nodesDS.get("group:worker-0").label, /201 Stale/);
  assert.match(ui.nodesDS.get("group:").label, /1 Pending/);
  ui.elements["fold-all"].onclick();
  assert.equal(ui.edgesDS.get("e:pod:prod/api").from, "group:");
  assert.equal(ui.edgesDS.get("e:pod:prod/worker-0-api-200").from, "group:worker-0");
});
