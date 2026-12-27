// Exercise the embedded UI and vendored vis-network in a real browser.
// No server, cluster, browser driver or third-party test packages required.
const assert = require("node:assert/strict");
const { execFileSync } = require("node:child_process");
const { copyFileSync, mkdtempSync, readFileSync, rmSync, writeFileSync } = require("node:fs");
const { tmpdir } = require("node:os");
const { join } = require("node:path");
const { test } = require("node:test");
const { pathToFileURL } = require("node:url");

async function exercise() {
  const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
  const nodes = Array.from({ length: 4 }, (_, i) => ({ name: "demo-worker-" + i, ready: true }));
  const pods = nodes.flatMap(n => Array.from({ length: 9 }, (_, i) => ({
    name: "long-replica-name-" + n.name + "-" + i, namespace: "default", node: n.name,
    health: i ? "Ready" : "Failed", restarts: i ? 0 : 2,
  })));
  pods.push({ name: "waiting", namespace: "default", node: "", health: "Pending" });
  window.fetch = async () => ({ ok: true, json: async () => ({
    nodes, pods, context: "demo", fetchedAt: new Date().toISOString(),
  }) });
  await poll();
  await sleep(200);
  const canvas = document.querySelector("#graph canvas");
  const position = () => {
    const rect = canvas.getBoundingClientRect();
    const pos = network.canvasToDOM(network.getPosition("node:demo-worker-2"));
    return { clientX: rect.left + pos.x, clientY: rect.top + pos.y };
  };
  function click(point) {
    const target = document.elementFromPoint(point.clientX, point.clientY);
    for (const type of ["pointerdown", "pointerup"]) {
      target.dispatchEvent(new PointerEvent(type, { ...point, bubbles: true, pointerType: "mouse", pointerId: 1 }));
    }
  }

  const point = position();
  const result = {
    font: network.getScale() * nodesDS.get("pod:default/" + pods[1].name).font.size,
    scheme: getComputedStyle(document.documentElement).colorScheme,
  };
  canvas.dispatchEvent(new MouseEvent("mousemove", { ...point, bubbles: true }));
  await sleep(500);
  result.tooltip = document.querySelector(".vis-tooltip")?.innerText;
  // The first click used to open the panel and shift the canvas under the pointer.
  click(point);
  await sleep(120);
  // Virtual time may advance before Chrome delivers a resize observation.
  network.setSize("100%", "100%");
  const after = position();
  result.shift = Math.hypot(after.clientX - point.clientX, after.clientY - point.clientY);
  click(point);
  await sleep(400);
  result.drill = document.querySelector("#crumb-up") !== null;
  result.pods = edgesDS.length;
  result.panelAfterDouble = document.querySelector("#panel").classList.contains("open");
  document.querySelector("#crumb-up")?.click();
  await sleep(400);
  click(position());
  await sleep(500);
  result.details = document.querySelector("#panel.open h2")?.textContent;
  return result;
}

test("map labels, hover, double-click drill-down and single-click details", t => {
  const dir = mkdtempSync(join(tmpdir(), "kutopo-browser-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const assets = join(__dirname, "../static");
  copyFileSync(join(assets, "vis-network.min.js"), join(dir, "vis-network.min.js"));
  const html = readFileSync(join(assets, "index.html"), "utf8");
  const page = join(dir, "index.html");
  writeFileSync(page, html.replace(/^poll\(\);$/m, `(${exercise})()
    .catch(error => ({ error: String(error) }))
    .then(result => document.title = JSON.stringify(result));`));
  const chrome = process.env.CHROME_BIN || (process.platform === "darwin"
    ? "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" : "google-chrome");
  const dom = execFileSync(chrome, [
    "--headless", "--disable-background-networking", "--no-first-run", "--no-default-browser-check",
    "--user-data-dir=" + dir, "--window-size=1600,960", "--virtual-time-budget=4000",
    "--dump-dom", pathToFileURL(page).href,
  ], { encoding: "utf8", timeout: 30000, stdio: ["ignore", "pipe", "pipe"] });
  const result = JSON.parse(dom.match(/<title>(.*?)<\/title>/)[1].replaceAll("&lt;", "<").replaceAll("&gt;", ">"));
  t.diagnostic(JSON.stringify(result));
  assert.ifError(result.error);
  assert.equal(result.shift, 0);
  assert.equal(result.drill, true);
  assert.equal(result.pods, 9);
  assert.equal(result.panelAfterDouble, false);
  assert.equal(result.details, "demo-worker-2");
  assert.equal(result.tooltip, "demo-worker-2\n1 Failed\n8 Ready");
  assert.equal(result.scheme, "dark");
  assert.ok(result.font >= 10);
});
