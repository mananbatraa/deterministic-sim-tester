// Opens pages that dst has written in a real browser. It needs Playwright with
// Chromium, and Go to build dst.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";

const { chromium } = createRequire(import.meta.url)("playwright");
const root = fileURLToPath(new URL("../..", import.meta.url));

let dir;
let browser;

/** Runs dst and accepts that the run fails, which is what it is for. */
function dst(...args) {
  try {
    execFileSync(join(dir, "dst"), args, { cwd: dir, stdio: "pipe" });
  } catch (err) {
    if (err.status !== 1) throw err;
  }
}

before(async () => {
  dir = mkdtempSync(join(tmpdir(), "dst-viewer-"));
  execFileSync("go", ["build", "-o", join(dir, "dst"), "./cmd/dst"], { cwd: root });
  dst("run", "abd", "-bug", "no-write-back", "-seed", "2", "-html", "abd.html");
  dst("run", "election", "-bug", "forget-vote", "-seed", "105", "-html", "election.html");
  dst("run", "abd", "-seed", "3", "-html", "pass.html");
  browser = await chromium.launch();
});

after(async () => {
  await browser?.close();
  rmSync(dir, { recursive: true, force: true });
});

/** Opens a page, and fails the test if anything goes wrong in it, now or later. */
async function open(t, name, options = {}) {
  const page = await browser.newPage({ viewport: { width: 1400, height: 800 }, ...options });
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  page.on("console", (m) => m.type() === "error" && errors.push(m.text()));
  page.on("dialog", (d) => {
    errors.push("dialog: " + d.message());
    d.dismiss();
  });
  page.on("request", (r) => /^(file|data):/.test(r.url()) || errors.push("request to " + r.url()));
  const [file, hash] = name.split("#");
  await page.goto(pathToFileURL(join(dir, file)).href + (hash ? "#" + hash : ""));
  await settle(page);
  t.after(async () => {
    await page.close();
    assert.deepEqual(errors, []);
  });
  return page;
}

/** Waits until the diagram is drawn and the lists have followed. */
const settle = (page) => page.evaluate(() => new Promise((done) => {
  setTimeout(() => requestAnimationFrame(() => requestAnimationFrame(done)), 200);
}));

/** Returns how many different colors the diagram has. */
const palette = (page, id) => page.evaluate((id) => {
  const c = document.getElementById(id);
  const data = new Uint32Array(c.getContext("2d").getImageData(0, 0, c.width, c.height).data.buffer);
  return new Set(data).size;
}, id);

const text = (page, selector) => page.locator(selector).innerText();
const model = (name) => JSON.parse(/<script type="application\/json">(.*?)<\/script>/s.exec(readFileSync(join(dir, name), "utf8"))[1]);

test("a violation is explained and shown at once", async (t) => {
  const page = await open(t, "abd.html");
  assert.match(await text(page, "#verdict"), /Failed/);
  assert.match(await text(page, "#message"), /not linearizable/);
  assert.match(await text(page, "#panel"), /No order explains this answer[^]*None of these can be next/);
  assert.match(await text(page, "#detail"), /read\(x\) = "4\.37"[^]*ann/);
  assert.ok(await palette(page, "diagram") > 20, "the diagram is empty");
  assert.ok(await palette(page, "overview") > 3, "the overview is empty");
});

test("the pointer finds what is drawn", async (t) => {
  const page = await open(t, "abd.html");
  const box = await page.locator("#diagram").boundingBox();
  const seen = new Set();
  for (let y = 30; y < box.height; y += 9) {
    await page.mouse.move(box.x + box.width / 2, box.y + y);
    if (await page.locator("#tip").isVisible()) seen.add((await text(page, "#tip")).split(":")[0]);
  }
  assert.ok(seen.has("Message") && seen.has("Operation"), `found only ${[...seen]}`);
  await page.mouse.move(box.x + 20, box.y + box.height / 2); // the names
  assert.equal(await page.locator("#tip").isVisible(), false);
});

test("moving and zooming change the part of the run, and stay inside of it", async (t) => {
  const page = await open(t, "abd.html");
  const shown = () => text(page, "#window");
  const start = await shown();
  await page.click("#all");
  await settle(page);
  assert.match(await shown(), /^0s \+ 25s/);
  const box = await page.locator("#diagram").boundingBox();
  await page.mouse.move(box.x + 600, box.y + 300);
  await page.mouse.wheel(0, -400);
  await settle(page);
  const near = await shown();
  assert.notEqual(near, "0s + 25s");
  await page.mouse.down();
  await page.mouse.move(box.x + 3000, box.y + 300);
  await page.mouse.up();
  await settle(page);
  assert.match(await shown(), /^0s \+ /); // dragged far beyond the beginning
  await page.click("#violation");
  await settle(page);
  assert.equal(await shown(), start);
  for (const key of ["+", "-", "ArrowLeft", "ArrowRight", "0", "v"]) await page.keyboard.press(key);
  await settle(page);
  assert.equal(await shown(), start);
});

test("the keys walk through the events", async (t) => {
  const page = await open(t, "election.html");
  await page.keyboard.press("Escape");
  assert.equal(await text(page, "#detail"), "");
  const seen = [];
  for (let i = 0; i < 6; i++) {
    await page.keyboard.press("]");
    seen.push(await text(page, "#detail"));
  }
  assert.ok(seen.every(Boolean) && new Set(seen).size === 6, seen.join("\n---\n"));
  await page.keyboard.press("[");
  assert.equal(await text(page, "#detail"), seen[4]);
});

test("the tabs list everything", async (t) => {
  const page = await open(t, "abd.html");
  const m = model("abd.html");
  await page.click("#all");
  await page.click("#tab-faults");
  assert.equal(await page.locator("#panel li").count(), m.faults.length);
  await page.click("#panel li button");
  await settle(page);
  assert.match(await text(page, "#detail"), /throttled links/);
  assert.equal(await page.locator('#panel [aria-current="true"]').count(), 1);
  await page.click("#all");
  await page.click("#tab-ops");
  assert.equal(await page.locator("#panel li").count(), m.ops.length);
  await page.click("#tab-events");
  assert.match(await text(page, "#panel"), /more; zoom in/);
  await page.focus("#tab-events");
  await page.keyboard.press("ArrowRight"); // around to the first
  assert.equal(await page.getAttribute("#tab-story", "aria-selected"), "true");
});

test("layers can be switched off", async (t) => {
  const page = await open(t, "abd.html");
  const picture = () => page.evaluate(() => document.getElementById("diagram").toDataURL());
  const all = await picture();
  for (const box of await page.locator("#layers input").all()) {
    await box.uncheck();
    await settle(page);
    assert.ok(await picture() !== all, "a layer has no effect");
    await box.check();
    await settle(page);
    assert.ok(await picture() === all, "a layer does not come back");
  }
});

test("a run that passes begins with the whole run", async (t) => {
  const page = await open(t, "pass.html", { colorScheme: "dark" });
  assert.match(await text(page, "#verdict"), /Passed/);
  assert.equal(await page.locator("#violation").isVisible(), false);
  assert.match(await text(page, "#window"), /^0s \+ 25s/);
  assert.ok(await palette(page, "diagram") > 20);
});

test("text of the run stays text, and an odd trace does no harm", async (t) => {
  const evil = '</script><script>alert(1)</script><img src=x onerror=alert(2)>';
  const lines = [
    { format: "dst-trace", version: 1 },
    { seq: 1, at: 0, kind: "boot", node: 0, name: evil },
    { seq: 2, at: 0, kind: "send", node: 0, peer: 0, ref: 1, name: evil }, // to itself
    { seq: 3, at: 0, kind: "deliver", node: 0, peer: 0, ref: 1, name: evil },
    { seq: 4, at: 0, kind: "send", node: 0, peer: 3, ref: 2, name: evil }, // to a node that never starts
    { seq: 5, at: 0, kind: "failure", node: 0, name: evil, detail: evil },
  ];
  writeFileSync(join(dir, "evil.jsonl"), lines.map((l) => JSON.stringify(l) + "\n").join(""));
  dst("view", "evil.jsonl");
  const page = await open(t, "evil.html");
  assert.ok((await text(page, "#panel")).includes(evil));
  await page.click("#tab-events");
  assert.equal(await page.locator("#panel li").count(), 5);
  assert.equal(await page.locator("img").count(), 0);

  writeFileSync(join(dir, "empty.jsonl"), JSON.stringify(lines[0]) + "\n");
  dst("view", "empty.jsonl");
  await open(t, "empty.html");
});

test("a narrow window works too", async (t) => {
  const page = await open(t, "election.html", { viewport: { width: 390, height: 800 } });
  const wide = await page.evaluate(() => document.documentElement.scrollWidth);
  assert.ok(wide <= 390, `the page is ${wide} wide`);
  assert.ok(await palette(page, "diagram") > 10);
});

test("the run plays back, stops at the violation, and goes on from there", async (t) => {
  const page = await open(t, "abd.html");
  const m = model("abd.html");
  const cursor = async () => {
    const found = /at ([\d.]+)(ms|s): \d+ under way/.exec(await text(page, "#window"));
    return found && Number(found[1]) * (found[2] === "s" ? 1e9 : 1e6);
  };
  assert.equal(await cursor(), null);
  await page.selectOption("#speed", "4");
  await page.locator("#diagram").focus();
  await page.keyboard.press("Space");
  assert.equal(await text(page, "#play"), "Pause");
  await page.waitForFunction(() => /under way/.test(document.getElementById("window").textContent));
  const early = await cursor();
  await settle(page);
  assert.ok(await cursor() > early, "the cursor stands still");
  await page.waitForFunction(() => document.getElementById("play").textContent === "Play", null, { timeout: 15_000 });
  await settle(page);
  assert.equal(await cursor(), m.failure.at);
  const before = await text(page, "#window");
  await page.click("#play");
  await settle(page);
  await page.click("#play");
  await settle(page);
  assert.ok(await cursor() > m.failure.at);
  assert.equal(await text(page, "#play"), "Play");
  const stopped = await text(page, "#window");
  await settle(page);
  assert.equal(await text(page, "#window"), stopped, "it goes on after a pause");
  assert.notEqual(stopped, before);
  await page.keyboard.press("Escape");
  await settle(page);
  assert.equal(await cursor(), null);
});

test("the ruler moves the cursor, and the picture dims what comes later", async (t) => {
  const page = await open(t, "abd.html");
  const box = await page.locator("#diagram").boundingBox();
  const start = await text(page, "#window");
  // How much of the color of messages is left and right of the middle.
  const ink = () => page.evaluate(() => {
    const c = document.getElementById("diagram");
    const count = (x, w) => c.getContext("2d").getImageData(x, 40, w, c.height - 40).data
      .reduce((n, v, i, d) => n + (i % 4 === 0 && d[i + 2] - v > 120), 0);
    const middle = Math.floor(c.width / 2);
    return [count(120, middle - 130), count(middle + 10, c.width - middle - 10)];
  });
  await page.keyboard.press("Escape");
  await settle(page);
  const [, right] = await ink();
  await page.mouse.click(box.x + box.width / 2, box.y + 10);
  await settle(page);
  const shown = await text(page, "#window");
  assert.ok(shown.startsWith(start + " · at ") && /under way/.test(shown), shown);
  const [past, future] = await ink();
  assert.ok(right > 50 && past > 50 && future < right / 10, `${right} before, then ${past} and ${future}`);
  await page.mouse.move(box.x + box.width / 2, box.y + 10);
  await page.mouse.down();
  await page.mouse.move(box.x + 5000, box.y + 10);
  await page.mouse.up();
  await settle(page);
  assert.ok((await text(page, "#window")).startsWith(start), "the view moved with the cursor");
  assert.notEqual(await text(page, "#window"), shown);
  await page.keyboard.press("]"); // takes the cursor along
  await settle(page);
  assert.match(await text(page, "#window"), /at .* under way/);
});

test("a type of message can be switched off", async (t) => {
  const page = await open(t, "abd.html");
  const m = model("abd.html");
  await page.click("#all");
  const count = new Map();
  for (const msg of m.messages) count.set(msg.name, (count.get(msg.name) ?? 0) + 1);
  await page.click("#types summary");
  const boxes = page.locator("#types input");
  assert.equal(await boxes.count(), count.size);
  for (const box of (await boxes.all()).slice(1)) await box.uncheck();
  assert.equal(await text(page, "#types summary"), `Message types: 1 of ${count.size}`);
  await page.click("#tab-events"); // which also closes the menu
  assert.equal(await page.locator("#choices").isVisible(), false);
  await settle(page);
  const rows = (await page.locator("#panel li").allInnerTexts()).map((r) => r.replace(/\s+/g, " ")).filter((r) => !r.startsWith("◆"));
  assert.ok(rows.length > 10);
  const types = new Set(rows.map((r) => /(?:sends|gets) (\S+)|(\S+) from \S+ is lost/.exec(r)).map((f) => f[1] ?? f[2]));
  assert.equal(types.size, 1, [...types].join());
});

test("a selection shows its past, its future, or both", async (t) => {
  const page = await open(t, "election.html");
  const picture = () => page.evaluate(() => document.getElementById("diagram").toDataURL());
  await page.click("#all");
  await page.click("#tab-events");
  await page.locator("#panel li button").nth(60).click();
  await settle(page);
  const seen = new Set();
  for (const value of ["past", "future", "both", "off"]) {
    assert.equal(await page.inputValue("#fade"), value);
    seen.add(await picture());
    await page.locator("#diagram").focus();
    await page.keyboard.press("c");
    await settle(page);
  }
  assert.equal(seen.size, 4, "two of them look the same");
  assert.ok(seen.has(await picture()), "it does not come back to the first");
});

test("the address points to a moment", async (t) => {
  const page = await open(t, "abd.html");
  assert.equal(new URL(page.url()).hash, "");
  await page.click("#all");
  await page.keyboard.press("+");
  await page.click("#tab-faults");
  await page.click("#panel li button");
  const box = await page.locator("#diagram").boundingBox();
  await page.mouse.click(box.x + 500, box.y + 10);
  await page.selectOption("#fade", "future");
  await settle(page);
  const { hash } = new URL(page.url());
  assert.match(hash, /^#from=\d+&to=\d+&cursor=\d+&fault=\d+&fade=future$/);

  const other = await open(t, "abd.html" + hash);
  for (const id of ["#window", "#detail"]) assert.equal(await text(other, id), await text(page, id));
  assert.equal(await other.inputValue("#fade"), "future");
  await other.evaluate(() => { location.hash = "from=0&to=1000000000"; });
  await settle(other);
  assert.equal(await text(other, "#window"), "0s + 1s");
  assert.equal(await text(other, "#detail"), "");

  const nonsense = await open(t, "abd.html#from=9&to=3&message=99999999&fade=x");
  assert.match(await text(nonsense, "#detail"), /read\(x\)/); // the violation, as without it
});
