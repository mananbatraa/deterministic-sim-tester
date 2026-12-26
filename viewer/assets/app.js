import * as layout from "#layout";

const model = JSON.parse(document.querySelector('script[type="application/json"]').textContent);
const $ = (id) => document.getElementById(id);
const canvas = $("diagram");
const overview = $("overview");

const LABELS = 112; // width of the names of the nodes
const RIGHT = 14;
const MAX_MESSAGES = 6000; // more lines than that are a solid area anyway
const MAX_ROWS = 400;
const NEAR = 6; // how close to a line the pointer has to be

const LAYERS = [
  { id: "messages", key: "╱", color: "--message", text: "Messages" },
  { id: "lost", key: "✕", color: "--bad", text: "Lost" },
  { id: "marks", key: "◆", color: "--muted", text: "Logs, disk, other events" },
];

const state = {
  view: layout.firstView(model),
  selection: null,
  hover: null,
  past: null, // of the selection, as is the future
  future: null,
  fade: layout.FADES[0],
  cursor: null, // the moment that the run is played back to
  playing: false,
  hidden: new Set(), // types of messages
  tab: model.failure ? "story" : "ops",
  key: model.failure?.order ? model.failure.order.key : null, // null means all
  layers: Object.fromEntries(LAYERS.map((l) => [l.id, true])),
};

const trouble = model.nodes.map((_, i) => layout.troubled(model, i));
let shapes = []; // what the pointer can hit, the topmost last
let place = null;
let colors = {};

// Small helpers for elements. Text from the run only ever becomes text.

function element(tag, attributes = {}, ...children) {
  const e = document.createElement(tag);
  for (const [name, value] of Object.entries(attributes)) {
    if (name === "click") e.addEventListener("click", value);
    else if (name === "class") e.className = value;
    else e.setAttribute(name, value);
  }
  e.append(...children);
  return e;
}

const nodeName = (id) => (id === layout.NO_NODE ? "" : model.nodes[id].name);

function readColors() {
  const css = getComputedStyle(document.documentElement);
  for (const name of ["surface", "ink", "muted", "line", "faint", "message", "fault", "op", "bad", "warn", "down"]) {
    colors[name] = css.getPropertyValue("--" + name).trim();
  }
}

// Selection

function same(a, b) {
  return a !== null && b !== null && a.kind === b.kind && a.item === b.item;
}

function select(selection, show = false) {
  state.selection = selection;
  const point = layout.pointOf(model, selection);
  state.past = point && layout.causalPast(model, point);
  const start = layout.startOf(model, selection);
  state.future = start && layout.causalFuture(model, start);
  if (show && selection) {
    const [from, to] = span(selection);
    state.view = layout.reveal(state.view, from, to, model.end);
  }
  refresh();
}

function span({ kind, item }) {
  if (kind === "message") return [item.sent, layout.lastSeen(item) ?? item.sent];
  if (kind === "mark") return [item.at, item.at];
  return [item.from, item.to];
}

function setView(view) {
  state.view = view;
  refresh(true);
}

// Drawing

function prepare(target, width, height) {
  const ratio = window.devicePixelRatio || 1;
  const w = Math.round(width * ratio);
  const h = Math.round(height * ratio);
  if (target.width !== w || target.height !== h) {
    target.width = w;
    target.height = h;
  }
  target.style.height = height + "px";
  const g = target.getContext("2d");
  g.setTransform(ratio, 0, 0, ratio, 0, 0);
  g.clearRect(0, 0, width, height);
  return g;
}

function draw() {
  const width = $("scroll").clientWidth;
  if (width < LABELS + 50) return;
  place = layout.lanes(model, $("scroll").clientHeight);
  const g = prepare(canvas, width, place.height);
  const { view } = state;
  const scale = (width - LABELS - RIGHT) / (view.to - view.from);
  // Far outside of the picture the exact place does not matter, and canvas has limits.
  const x = (at) => LABELS + Math.min(1e5, Math.max(-1e5, (at - view.from) * scale));
  place.x = x;
  place.width = width;
  shapes = [];
  g.font = "12px system-ui, sans-serif";
  g.textBaseline = "middle";

  drawGrid(g, x, width);
  g.save();
  g.beginPath();
  g.rect(LABELS, 0, width - LABELS, place.height);
  g.clip();
  drawFaults(g, x, width);
  drawStates(g, x);
  const thinned = drawMessages(g, x);
  if (state.layers.marks) drawMarks(g, x);
  drawOps(g, x);
  drawFailure(g, x);
  if (state.cursor !== null) drawCursor(g, x, width);
  g.restore();
  drawNames(g);

  const length = layout.formatTime(Math.round(view.to - view.from));
  $("window").textContent = `${layout.formatTime(Math.round(view.from))} + ${length}` +
    (thinned > 1 ? ` · 1 of ${thinned} messages drawn, zoom in for all` : "") +
    (state.cursor === null ? "" : " · " + moment(state.cursor));
}

/** Says how things are at a moment. */
function moment(at) {
  const count = (names, what) => (names.length ? `, ${names.join(", ")} ${what}` : "");
  return `at ${layout.formatTime(Math.round(at))}: ${layout.underWay(model, at).length} under way` +
    count(layout.nodesIn(model, "down", at), "down") + count(layout.nodesIn(model, "paused", at), "paused");
}

/** Dims what has not happened yet, and shows where every message is. */
function drawCursor(g, x, width) {
  const at = x(state.cursor);
  if (at < LABELS) return;
  g.fillStyle = colors.surface;
  g.globalAlpha = 0.8;
  g.fillRect(at, layout.SIZES.ruler, width - at, place.height);
  g.globalAlpha = 1;
  for (const { m, copy, share } of layout.underWay(model, state.cursor)) {
    if (state.hidden.has(m.name) || !state.layers[copy.lost ? "lost" : "messages"]) continue;
    const y1 = place.lanes[m.from].line;
    const y2 = m.from === m.to ? y1 : place.lanes[m.to].line;
    const sag = m.from === m.to ? 44 * share * (1 - share) : 0; // the curve of a message to itself
    g.fillStyle = copy.lost ? colors.bad : colors.message;
    g.globalAlpha = fadedMessage(m, copy) ? 0.2 : 1;
    circle(g, at, y1 + (y2 - y1) * share + sag, 4);
  }
  g.globalAlpha = 1;
  g.strokeStyle = colors.ink;
  g.lineWidth = 1.5;
  line(g, at, layout.SIZES.ruler - 6, at, place.height);
  g.fillStyle = colors.ink;
  g.beginPath();
  g.moveTo(at - 6, layout.SIZES.ruler - 12);
  g.lineTo(at + 6, layout.SIZES.ruler - 12);
  g.lineTo(at, layout.SIZES.ruler - 3);
  g.fill();
}

function drawGrid(g, x, width) {
  g.textAlign = "center";
  g.lineWidth = 1;
  const taken = model.failure ? x(model.failure.at) : -Infinity; // the violation has a label there
  for (const t of layout.ticks(state.view, (width - LABELS) / 90)) {
    const at = Math.round(x(t.at)) + 0.5;
    g.strokeStyle = colors.faint;
    line(g, at, layout.SIZES.ruler, at, place.height);
    g.fillStyle = colors.muted;
    if (at > LABELS + 20 && at < width - 24 && Math.abs(at - taken) > 105) g.fillText(t.label, at, layout.SIZES.ruler / 2);
  }
}

function drawFaults(g, x, width) {
  const h = layout.SIZES.fault;
  g.textAlign = "left";
  model.faults.forEach((f, i) => {
    const left = x(f.from);
    const right = Math.max(x(f.to), left + 3);
    if (right < LABELS || left > width) return;
    const top = place.faultTop + place.faultRows[i] * h;
    const chosen = same(state.selection, { kind: "fault", item: f }) || same(state.hover, { kind: "fault", item: f });
    if (chosen) {
      g.globalAlpha = 0.13;
      g.fillStyle = colors.fault;
      model.nodes.forEach((_, n) => {
        if (f.nodes?.length && !f.nodes.includes(n)) return;
        const lane = place.lanes[n];
        g.fillRect(left, lane.top, right - left, lane.bottom - lane.top);
      });
    }
    g.globalAlpha = chosen ? 0.55 : 0.28;
    g.fillStyle = colors.fault;
    g.fillRect(left, top + 1, right - left - 1, h - 3);
    g.globalAlpha = 1;
    g.fillRect(left, top + 1, 2, h - 3);
    const from = Math.max(left, LABELS) + 6;
    label(g, f.name, from, top + h / 2, Math.min(right, width) - from - 4, colors.ink);
    shapes.push({ kind: "fault", item: f, box: [left, top, right, top + h] });
  });
  if (model.heal > 0) {
    g.strokeStyle = colors.fault;
    g.setLineDash([2, 4]);
    line(g, x(model.heal), layout.SIZES.ruler, x(model.heal), place.height);
    g.setLineDash([]);
    label(g, "all healed", x(model.heal) + 4, place.height - 9, 80, colors.muted);
  }
}

/** Writes text if it fits, or as much of it as makes sense. */
function label(g, text, x, y, width, color) {
  if (width < 14) return;
  if (g.measureText(text).width > width) {
    let n = text.length;
    while (n > 1 && g.measureText(text.slice(0, n) + "…").width > width) n--;
    if (n < 2) return;
    text = text.slice(0, n) + "…";
  }
  g.fillStyle = color;
  g.fillText(text, x, y);
}

function line(g, x1, y1, x2, y2) {
  g.beginPath();
  g.moveTo(x1, y1);
  g.lineTo(x2, y2);
  g.stroke();
}

function drawStates(g, x) {
  model.nodes.forEach((n, i) => {
    const y = place.lanes[i].line;
    for (const t of trouble[i]) {
      g.fillStyle = colors.fault;
      g.globalAlpha = 0.55;
      g.fillRect(x(t.from), y + 5, Math.max(2, x(t.to) - x(t.from)), 3);
      g.globalAlpha = 1;
    }
    for (const s of n.states) {
      const left = x(s.from);
      const right = x(s.to);
      if (s.state === "down") {
        if (s.to === s.from) continue;
        g.fillStyle = colors.down;
        g.fillRect(left, y - 5, Math.max(2, right - left), 10);
        label(g, "down", Math.max(left, LABELS) + 5, y, right - Math.max(left, LABELS) - 8, colors.ink);
        continue;
      }
      g.strokeStyle = colors.muted;
      g.lineWidth = s.state === "paused" ? 3 : 1.5;
      g.setLineDash(s.state === "paused" ? [2, 4] : []);
      line(g, left, y, right, y);
      g.setLineDash([]);
      if (s.state === "paused") label(g, "paused", Math.max(left, LABELS) + 5, y - 9, right - Math.max(left, LABELS) - 8, colors.muted);
    }
  });
}

/** Says whether to draw something pale, given whether it is in the past and in the future of the selection. */
function faded(inPast, inFuture) {
  if (state.past === null) return false;
  return { past: !inPast, future: !inFuture, both: !inPast && !inFuture, off: false }[state.fade];
}

const fadedMessage = (m, copy) => faded(layout.messageInPast(state.past, m, copy), layout.messageInFuture(state.future, m));

function drawMessages(g, x) {
  const { every, list } = layout.thin(layout.messagesIn(model, state.view).filter((m) => !state.hidden.has(m.name)), MAX_MESSAGES);
  // Many lines make a solid area, in which paler ones still show where there are more.
  const strength = Math.min(1, Math.max(0.2, Math.sqrt((place.width - LABELS) / 4 / list.length)));
  const late = [];
  for (const m of list) {
    const chosen = same(state.selection, { kind: "message", item: m }) || same(state.hover, { kind: "message", item: m });
    if (chosen) late.push(m);
    else drawMessage(g, x, m, false, strength);
  }
  for (const m of late) drawMessage(g, x, m, true);
  return every;
}

function drawMessage(g, x, m, chosen, strength = 1) {
  const y1 = place.lanes[m.from].line;
  const y2 = place.lanes[m.to].line;
  const x1 = x(m.sent);
  const copies = m.copies.length ? m.copies : [null];
  for (const c of copies) {
    const lost = c !== null && c.lost;
    if (!state.layers[lost ? "lost" : "messages"]) continue;
    g.globalAlpha = chosen ? 1 : strength * (fadedMessage(m, c) ? 0.13 : 1);
    g.lineWidth = chosen ? 3 : 1.25;
    g.strokeStyle = g.fillStyle = lost ? colors.bad : colors.message;
    let x2 = c ? x(c.at) : x1;
    let end = y2;
    if (c === null || (lost && x2 - x1 < 6)) { // it never got anywhere: show only where it was to go
      const way = Math.sign(y2 - y1) || -1;
      x2 = x1 + 6;
      end = y1 + way * 16;
    }
    if (m.from === m.to && c !== null && !lost) {
      g.beginPath();
      g.moveTo(x1, y1);
      g.quadraticCurveTo((x1 + x2) / 2, y1 + 22, x2, y1);
      g.stroke();
    } else {
      g.setLineDash(lost || c === null ? [4, 3] : []);
      line(g, x1, y1, x2, end);
      g.setLineDash([]);
    }
    if (c === null) circle(g, x2, end, 2.5, false);
    else if (lost) cross(g, x2, end, 3.5);
    else arrow(g, x1, y1, x2, end, chosen ? 9 : 6);
    shapes.push({ kind: "message", item: m, copy: c, line: [x1, y1, x2, end] });
  }
  g.globalAlpha = 1;
}

function circle(g, x, y, r, fill = true) {
  g.beginPath();
  g.arc(x, y, r, 0, 2 * Math.PI);
  if (fill) g.fill();
  else g.stroke();
}

function cross(g, x, y, r) {
  g.lineWidth = 2;
  line(g, x - r, y - r, x + r, y + r);
  line(g, x - r, y + r, x + r, y - r);
}

function arrow(g, x1, y1, x2, y2, size) {
  const a = Math.atan2(y2 - y1, x2 - x1);
  g.beginPath();
  g.moveTo(x2, y2);
  g.lineTo(x2 - size * Math.cos(a - 0.4), y2 - size * Math.sin(a - 0.4));
  g.lineTo(x2 - size * Math.cos(a + 0.4), y2 - size * Math.sin(a + 0.4));
  g.fill();
}

const STATES = new Set(["boot", "pause", "resume"]); // the lane itself shows these

function drawMarks(g, x) {
  let last = null; // marks on top of each other are drawn once
  for (const k of model.marks) {
    if (k.node === layout.NO_NODE || k.kind === "failure" || k.at < state.view.from || k.at > state.view.to) continue;
    const at = x(k.at);
    const y = place.lanes[k.node].line;
    const chosen = same(state.selection, { kind: "mark", item: k }) || same(state.hover, { kind: "mark", item: k });
    shapes.push({ kind: "mark", item: k, box: [at - 5, y - 6, at + 5, y + 6] });
    const here = `${k.node} ${Math.round(at)} ${k.kind}`;
    if (!chosen && here === last) continue;
    last = here;
    g.globalAlpha = chosen || !faded(k.seq <= state.past?.[k.node], k.seq >= state.future?.[k.node]) ? 1 : 0.2;
    const r = chosen ? 6 : 3.5;
    g.fillStyle = k.kind === "crash" ? colors.bad : STATES.has(k.kind) ? colors.muted : colors.ink;
    if (k.kind === "crash") {
      g.strokeStyle = colors.bad;
      cross(g, at, y, r + 1);
    } else if (STATES.has(k.kind)) {
      circle(g, at, y, r);
    } else {
      g.beginPath();
      g.moveTo(at, y - r);
      g.lineTo(at + r, y);
      g.lineTo(at, y + r);
      g.lineTo(at - r, y);
      g.fill();
    }
  }
  g.globalAlpha = 1;
}

function drawOps(g, x) {
  for (const op of model.ops) {
    if (op.client === layout.NO_NODE || op.to < state.view.from || op.from > state.view.to) continue;
    const lane = place.lanes[op.client];
    const h = layout.SIZES.track;
    const top = lane.line - 10 - (op.track + 1) * h;
    const left = x(op.from);
    const right = Math.max(x(op.to), left + 3);
    const part = layout.role(model, op);
    const chosen = same(state.selection, { kind: "op", item: op }) || same(state.hover, { kind: "op", item: op });
    const color = part === "culprit" ? colors.bad : colors.op;
    const known = op.outcome === "ok";
    // An operation can have had an influence if it had begun before the selection ended, and
    // can have been influenced if it ended after the selection began.
    const [begin, end] = state.selection ? span(state.selection) : [0, 0];
    const alpha = !chosen && faded(op.from <= end, op.to >= begin) ? 0.3 : 1;
    g.globalAlpha = alpha;
    if (known) {
      g.globalAlpha = alpha * 0.3;
      g.fillStyle = color;
      g.fillRect(left, top, right - left, h - 3);
      g.globalAlpha = alpha;
    }
    g.strokeStyle = op.outcome === "fail" ? colors.muted : color;
    g.lineWidth = chosen || part === "culprit" ? 2 : 1;
    g.setLineDash(known ? [] : [4, 3]);
    g.strokeRect(left + 0.5, top + 0.5, right - left - 1, h - 4);
    g.setLineDash([]);
    const from = Math.max(left, LABELS) + 5;
    const icon = part === "culprit" ? "✕ " : op.outcome === "info" ? "? " : op.outcome === "fail" ? "– " : "";
    label(g, icon + op.text, from, top + (h - 3) / 2, Math.min(right, place.width) - from - 3, colors.ink);
    g.globalAlpha = 1;
    shapes.push({ kind: "op", item: op, box: [left, top, right, top + h] });
  }
}

function drawFailure(g, x) {
  const f = model.failure;
  if (!f) return;
  g.strokeStyle = colors.bad;
  g.lineWidth = 2;
  line(g, x(f.at), layout.SIZES.ruler - 4, x(f.at), place.height);
  g.textAlign = x(f.at) > place.width - 90 ? "right" : "left";
  const way = g.textAlign === "right" ? -1 : 1;
  g.fillStyle = colors.surface;
  const width = g.measureText("✕ violation").width + 6;
  g.fillRect(way > 0 ? x(f.at) + 2 : x(f.at) - 2 - width, 4, width, 18);
  g.fillStyle = colors.bad;
  g.fillText("✕ violation", x(f.at) + way * 5, layout.SIZES.ruler / 2);
  g.textAlign = "left";
  if (f.node !== layout.NO_NODE) circle(g, x(f.at), place.lanes[f.node].line, 6);
}

function drawNames(g) {
  g.textAlign = "left";
  g.strokeStyle = colors.line;
  g.lineWidth = 1;
  line(g, LABELS + 0.5, 0, LABELS + 0.5, place.height);
  if (model.faults.length > 0) label(g, "faults", 12, place.faultTop + layout.SIZES.fault / 2, LABELS - 18, colors.muted);
  model.nodes.forEach((n, i) => {
    const lane = place.lanes[i];
    label(g, n.name, 12, lane.line, LABELS - 18, colors.ink);
    if (n.name !== "n" + i) label(g, "n" + i, 12, lane.line + 15, LABELS - 18, colors.muted);
    if (i > 0) {
      g.strokeStyle = colors.faint;
      line(g, 0, Math.round(lane.top) + 0.5, place.width, Math.round(lane.top) + 0.5);
    }
  });
}

function drawOverview() {
  const width = overview.clientWidth;
  const height = 46;
  if (width < LABELS + 50) return;
  const g = prepare(overview, width, height);
  const inner = width - LABELS - RIGHT;
  const x = (at) => LABELS + (at / Math.max(1, model.end)) * inner;
  g.font = "12px system-ui, sans-serif";
  g.textBaseline = "middle";
  label(g, "whole run", 12, height / 2, LABELS - 18, colors.muted);
  g.fillStyle = colors.fault;
  g.globalAlpha = 0.5;
  for (const f of model.faults) g.fillRect(x(f.from), 3, Math.max(1, x(f.to) - x(f.from)), 4);
  g.globalAlpha = 1;
  const bars = layout.density(model, Math.max(1, Math.floor(inner / 3)));
  const most = Math.max(1, ...bars);
  g.fillStyle = colors.muted;
  bars.forEach((n, i) => {
    const h = n === 0 ? 0 : Math.max(1, (n / most) * (height - 16));
    g.fillRect(LABELS + i * 3, height - 4 - h, 2, h);
  });
  if (model.failure) {
    g.fillStyle = colors.bad;
    g.fillRect(x(model.failure.at) - 1, 0, 2, height);
  }
  const left = x(state.view.from);
  const wide = Math.max(4, x(state.view.to) - left);
  g.fillStyle = colors.message;
  g.globalAlpha = 0.15;
  g.fillRect(left, 0, wide, height);
  g.globalAlpha = 1;
  g.strokeStyle = colors.message;
  g.strokeRect(left + 0.5, 0.5, wide - 1, height - 1);
}

// Side panel

function row(icon, bad, text, when, selection) {
  const b = element("button", { type: "button", click: () => select(selection, true) },
    element("span", { class: bad ? "icon bad" : "icon" }, icon),
    element("span", { class: "what" }, text),
    element("span", { class: "when" }, when));
  if (same(state.selection, selection)) b.setAttribute("aria-current", "true");
  return element("li", {}, b);
}

function opRow(id) {
  const op = model.ops[id];
  const bad = layout.role(model, op) === "culprit";
  const icon = bad ? "✕" : { ok: "✓", fail: "–", info: "?" }[op.outcome];
  const who = op.client === layout.NO_NODE ? "" : nodeName(op.client) + ": ";
  return row(icon, bad, who + op.text, layout.formatTime(op.from), { kind: "op", item: op });
}

function faultRow(f) {
  return row("!", false, f.detail ? `${f.name}: ${f.detail}` : f.name, layout.formatTime(f.from), { kind: "fault", item: f });
}

const ICONS = { sent: "→", arrived: "←", lost: "✕", mark: "◆" };

function eventRow(e) {
  const text = (e.node ? e.node + " " : "") + e.text;
  return row(ICONS[e.what], e.what === "lost", text, layout.formatTime(e.at), { kind: e.kind, item: e.item });
}

const panels = {
  story() {
    const f = model.failure;
    if (!f) return [element("p", {}, "No check of this run has failed.")];
    if (!f.order) {
      const out = [element("h2", {}, f.oracle), element("p", {}, f.message)];
      if (f.node !== layout.NO_NODE) out.push(element("p", { class: "note" }, "on " + nodeName(f.node)));
      if (f.detail) out.push(element("pre", {}, f.detail));
      const active = layout.faultsAt(model, f.at);
      if (active.length > 0) out.push(element("h2", {}, "Faults at that moment"), element("ul", { class: "list" }, ...active.map(faultRow)));
      const before = layout.eventsBefore(model, f.at, 12);
      if (before.length > 0) out.push(element("h2", {}, "The last events before it"), element("ul", { class: "list" }, ...before.map(eventRow)));
      return out;
    }
    const list = (ids) => element("ul", { class: "list" }, ...ids.map(opRow));
    const { done, state: content, stuck, culprit } = f.order;
    return [
      element("h2", {}, "No order explains this answer"), list([culprit]),
      element("h2", {}, "The longest order that is possible"),
      ...(done.length > 12 ? [element("p", { class: "note" }, `${done.length - 12} earlier ones are left out`)] : []),
      done.length ? list(done.slice(-12)) : element("p", {}, "There is no way to begin."),
      element("h2", {}, "The state is then"), element("p", {}, content),
      element("h2", {}, "None of these can be next"), list(stuck),
    ];
  },
  ops() {
    if (model.ops.length === 0) return [element("p", {}, "This target records no operations.")];
    const keys = [...new Set(model.ops.map((o) => o.key))].sort();
    const choice = element("select", { "aria-label": "Key" }, element("option", { value: "all" }, "all keys"),
      ...keys.map((k, i) => element("option", { value: i }, k || "(no key)")));
    choice.value = state.key === null ? "all" : String(keys.indexOf(state.key));
    choice.addEventListener("change", () => {
      state.key = choice.value === "all" ? null : keys[Number(choice.value)];
      showPanel();
    });
    const shown = model.ops.filter((o) => (state.key === null || o.key === state.key) &&
      o.to >= state.view.from && o.from <= state.view.to);
    return [element("p", {}, choice, ` ${shown.length} of ${model.ops.length} operations, those in the diagram now`),
      element("ul", { class: "list" }, ...shown.slice(0, MAX_ROWS).map((o) => opRow(o.id))), ...more(shown.length)];
  },
  faults() {
    if (model.faults.length === 0) return [element("p", {}, "Nothing went wrong in this run except what the network always does.")];
    return [element("ul", { class: "list" }, ...model.faults.map(faultRow))];
  },
  events() {
    const events = eventsIn(state.view);
    return [element("p", { class: "note" }, `${events.length} events in the diagram now`),
      element("ul", { class: "list" }, ...events.slice(0, MAX_ROWS).map(eventRow)), ...more(events.length)];
  },
};

/** Returns the events in a part of the run, without the types of messages that are switched off. */
function eventsIn(view) {
  return layout.eventsIn(model, view).filter((e) => e.kind !== "message" || !state.hidden.has(e.item.name));
}

function more(n) {
  return n > MAX_ROWS ? [element("p", { class: "note" }, `${n - MAX_ROWS} more; zoom in to see them`)] : [];
}

function showPanel() {
  for (const name of Object.keys(panels)) {
    const chosen = name === state.tab;
    $("tab-" + name).setAttribute("aria-selected", String(chosen));
    $("tab-" + name).tabIndex = chosen ? 0 : -1;
  }
  $("panel").setAttribute("aria-labelledby", "tab-" + state.tab);
  $("panel").replaceChildren(...panels[state.tab]());
}

/** Describes something as pairs of a name and a value. */
function describe({ kind, item }) {
  const t = layout.formatTime;
  const pairs = {
    message: () => [["Message", item.name], ["From", nodeName(item.from)], ["To", nodeName(item.to)], ["Sent", t(item.sent)],
      ...item.copies.map((c) => (c.lost ? ["Lost", `${t(c.at)}, ${c.lost}`] : ["Arrived", `${t(c.at)}, after ${t(c.at - item.sent)}`])),
      ...(item.copies.length ? [] : [["Arrived", "never; it was still under way"]]), ["Content", item.digest || "none"]],
    mark: () => [["Event", item.kind], ["Node", nodeName(item.node)], ["Time", t(item.at)], ["Name", item.name], ["Detail", item.detail]],
    op: () => [["Operation", item.text], ["Client", nodeName(item.client)], ["Asked", t(item.from)],
      ["Answer", item.open ? "none until the end" : `${t(item.to)}, after ${t(item.to - item.from)}`],
      ["Outcome", { ok: "done", fail: "had no effect", info: "nobody knows" }[item.outcome]]],
    fault: () => [["Fault", item.name], ["Effect", item.detail], ["From", t(item.from)], ["To", item.open ? "the end of the run" : t(item.to)]],
  }[kind]();
  return pairs.filter(([, value]) => value);
}

function showDetail() {
  if (!state.selection) {
    $("detail").replaceChildren();
    return;
  }
  const list = element("dl");
  for (const [name, value] of describe(state.selection)) list.append(element("dt", {}, name), element("dd", {}, value));
  $("detail").replaceChildren(list);
}

// Drawing happens at most once per frame. The lists that depend on the view wait
// until it comes to rest.
let frame = 0;
let rest = 0;

function redraw() {
  if (frame) return;
  frame = requestAnimationFrame(() => {
    frame = 0;
    draw();
    drawOverview();
  });
}

function refresh(moving = false) {
  redraw();
  clearTimeout(rest);
  const settled = () => {
    showPanel();
    writeAddress();
  };
  if (moving) rest = setTimeout(settled, 120);
  else {
    settled();
    showDetail();
  }
}

// The address

let started = false; // a page that nobody has touched keeps the address it was opened with

function writeAddress() {
  if (!started || state.playing) return;
  try {
    history.replaceState(null, "", "#" + layout.formatAddress(state));
  } catch {
    // Some places that show pages, such as a frame without an origin, do not allow it.
  }
}

/** Shows what the address asks for, and returns false if it asks for nothing. */
function readAddress() {
  const wanted = layout.parseAddress(location.hash.slice(1), model);
  if (Object.values(wanted).every((v) => v === null)) return false;
  pause();
  state.view = wanted.view ?? state.view;
  state.cursor = wanted.cursor;
  setFade(wanted.fade ?? layout.FADES[0]);
  select(wanted.selection, wanted.view === null);
  return true;
}

function setFade(fade) {
  state.fade = $("fade").value = fade;
  refresh();
}

// Playing the run back

let last = 0; // when the cursor was moved, in the time of the browser

function play() {
  if (state.playing) {
    pause();
    return;
  }
  const { from, to } = state.view;
  if (state.cursor === null || state.cursor < from || state.cursor > to || state.cursor >= model.end) state.cursor = from;
  if (state.cursor >= model.end) return; // a run without time
  state.playing = true;
  $("play").textContent = "Pause";
  last = performance.now();
  requestAnimationFrame(move);
}

function pause() {
  if (!state.playing) return;
  state.playing = false;
  $("play").textContent = "Play";
  refresh();
}

function move(now) {
  if (!state.playing) return;
  // The first frame can have a time from before the click, and a tab in the background gets none for long.
  const elapsed = Math.min(100, Math.max(0, now - last));
  last = now;
  const next = layout.advance(state, elapsed, Number($("speed").value), layout.stopAt(model, state.cursor), model.end);
  state.cursor = next.cursor;
  state.view = next.view;
  if (next.done) {
    pause();
    return;
  }
  draw();
  drawOverview();
  requestAnimationFrame(move);
}

function setCursor(at) {
  pause();
  state.cursor = Math.min(model.end, Math.max(0, at));
  refresh(true);
}

function clear() {
  pause();
  state.cursor = null;
  select(null);
}

// Pointer and keys

function hit(px, py) {
  let best = null;
  let least = NEAR;
  for (let i = shapes.length - 1; i >= 0; i--) {
    const s = shapes[i];
    if (s.box) {
      const [l, t, r, b] = s.box;
      if (px >= l - 2 && px <= r + 2 && py >= t && py <= b) return s;
    } else {
      const d = layout.distance(px, py, ...s.line);
      if (d < least) [best, least] = [s, d];
    }
  }
  return best;
}

const position = (e) => {
  const box = canvas.getBoundingClientRect();
  return [e.clientX - box.left, e.clientY - box.top];
};
const timeAt = (px) => {
  const inner = place.width - LABELS - RIGHT;
  return state.view.from + ((px - LABELS) / inner) * (state.view.to - state.view.from);
};

let drag = null;

canvas.addEventListener("pointerdown", (e) => {
  if (e.button !== 0) return;
  const [px, py] = position(e);
  drag = { x: e.clientX, view: state.view, moved: false, scrub: px > LABELS && py < layout.SIZES.ruler };
  canvas.setPointerCapture(e.pointerId);
  if (drag.scrub) setCursor(timeAt(px));
});
canvas.addEventListener("pointermove", (e) => {
  if (drag?.scrub) {
    setCursor(Math.min(state.view.to, Math.max(state.view.from, timeAt(position(e)[0]))));
    return;
  }
  if (drag) {
    const by = e.clientX - drag.x;
    if (!drag.moved && Math.abs(by) < 4) return;
    drag.moved = true;
    canvas.classList.add("dragging");
    hover(null);
    setView(layout.pan(drag.view, -by / (place.width - LABELS - RIGHT), model.end));
    return;
  }
  const [px, py] = position(e);
  canvas.classList.toggle("ruler", px > LABELS && py < layout.SIZES.ruler);
  hover(px > LABELS ? hit(px, py) : null, e);
});
canvas.addEventListener("pointerup", (e) => {
  const moved = drag?.moved || drag?.scrub;
  drag = null;
  canvas.classList.remove("dragging");
  if (!moved) select(hit(...position(e)));
});
canvas.addEventListener("pointercancel", () => {
  drag = null;
  canvas.classList.remove("dragging");
});
canvas.addEventListener("pointerleave", () => hover(null));

function hover(shape, e) {
  const changed = !(shape === null && state.hover === null) && !same(shape, state.hover);
  state.hover = shape;
  const tip = $("tip");
  tip.hidden = shape === null;
  if (shape) {
    tip.textContent = describe(shape).map(([name, value]) => `${name}: ${value}`).join("\n");
    const box = tip.getBoundingClientRect();
    tip.style.left = Math.max(4, Math.min(e.clientX + 14, window.innerWidth - box.width - 8)) + "px";
    tip.style.top = Math.max(4, Math.min(e.clientY + 16, window.innerHeight - box.height - 8)) + "px";
  }
  if (changed) redraw();
}

// The wheel zooms, and moves if it goes sideways or with shift. If the lanes do not fit,
// it has to scroll them, and zooms only with ctrl.
canvas.addEventListener("wheel", (e) => {
  const overflow = $("scroll").scrollHeight > $("scroll").clientHeight + 1;
  if (e.shiftKey || Math.abs(e.deltaX) > Math.abs(e.deltaY)) {
    e.preventDefault();
    setView(layout.pan(state.view, (e.deltaX || e.deltaY) / 800, model.end));
  } else if (!overflow || e.ctrlKey) {
    e.preventDefault();
    const [px] = position(e);
    setView(layout.zoom(state.view, Math.exp(e.deltaY / 400), timeAt(Math.max(px, LABELS)), model.end));
  }
}, { passive: false });

overview.addEventListener("pointerdown", (e) => {
  overview.setPointerCapture(e.pointerId);
  jump(e);
});
overview.addEventListener("pointermove", (e) => {
  if (e.buttons & 1) jump(e);
});

function jump(e) {
  const box = overview.getBoundingClientRect();
  const at = ((e.clientX - box.left - LABELS) / (box.width - LABELS - RIGHT)) * model.end;
  const half = (state.view.to - state.view.from) / 2;
  setView(layout.clamp({ from: at - half, to: at + half }, model.end));
}

const middle = () => (state.view.from + state.view.to) / 2;
const zoomBy = (factor) => setView(layout.zoom(state.view, factor, middle(), model.end));
const showAll = () => setView(layout.clamp({ from: 0, to: model.end }, model.end));

function showViolation() {
  pause();
  state.view = layout.firstView(model);
  state.tab = "story";
  const order = model.failure.order;
  const mark = model.marks.find((k) => k.kind === "failure");
  if (order) select({ kind: "op", item: model.ops[order.culprit] });
  else select(mark && mark.node !== layout.NO_NODE ? { kind: "mark", item: mark } : null);
}

function step(by) {
  const events = eventsIn({ from: 0, to: model.end });
  const now = state.selection;
  let i = now ? events.findIndex((e) => same(e, now)) : -1;
  if (i < 0) i = events.findIndex((e) => e.at >= (now ? span(now)[0] : state.view.from)) - (by > 0 ? 1 : 0);
  // The arrival of a message is another event about the same thing.
  do i += by; while (events[i] && now && same(events[i], now));
  if (!events[i]) return;
  pause();
  if (state.cursor !== null) state.cursor = events[i].at;
  select({ kind: events[i].kind, item: events[i].item }, true);
}

const KEYS = {
  ArrowLeft: () => setView(layout.pan(state.view, -0.15, model.end)),
  ArrowRight: () => setView(layout.pan(state.view, 0.15, model.end)),
  "+": () => zoomBy(0.6),
  "=": () => zoomBy(0.6),
  "-": () => zoomBy(1 / 0.6),
  0: showAll,
  v: () => model.failure && showViolation(),
  "[": () => step(-1),
  "]": () => step(1),
  " ": play,
  c: () => setFade(layout.FADES[(layout.FADES.indexOf(state.fade) + 1) % layout.FADES.length]),
  Escape: clear,
};

document.addEventListener("keydown", (e) => {
  if (e.ctrlKey || e.metaKey || e.altKey || e.target.closest("select, input, [role=tab]")) return;
  if (e.key === " " && e.target.closest("button, summary")) return; // that is how these are pressed
  const action = KEYS[e.key];
  if (!action) return;
  e.preventDefault();
  action();
});

// The page around the diagram

function start() {
  readColors();
  const verdict = model.failure ? "fail" : model.outcome;
  $("verdict").textContent = { fail: "Failed", pass: "Passed", unknown: "Undecided" }[verdict] ?? "Not judged";
  if (verdict) $("verdict").classList.add(verdict);
  const events = model.counts.reduce((n, c) => n + c.value, 0);
  const plural = (n, what) => `${n.toLocaleString("en")} ${what}${n === 1 ? "" : "s"}`;
  $("facts").textContent = [layout.formatTime(model.end), plural(model.nodes.length, "node"), plural(events, "event"),
    plural(model.messages.length, "message"), plural(model.faults.length, "fault"), model.hash && "hash " + model.hash.slice(0, 12),
  ].filter(Boolean).join(" · ");
  $("facts").title = [...model.counters ?? [], ...model.counts].map((c) => `${c.name}: ${c.value}`).join("\n");
  $("message").textContent = model.failure
    ? `${model.failure.oracle} at ${layout.formatTime(model.failure.at)}: ${model.failure.message}`
    : (model.undecided ?? []).join("; ");

  for (const l of LAYERS) {
    const box = element("input", { type: "checkbox" });
    box.checked = true;
    box.addEventListener("change", () => {
      state.layers[l.id] = box.checked;
      redraw();
    });
    $("layers").append(element("label", {}, box, element("span", { class: "key", style: `color: var(${l.color})` }, l.key), l.text));
  }
  $("violation").hidden = !model.failure;
  $("violation").addEventListener("click", showViolation);
  $("all").addEventListener("click", showAll);
  $("in").addEventListener("click", () => zoomBy(0.6));
  $("out").addEventListener("click", () => zoomBy(1 / 0.6));

  $("play").addEventListener("click", play);
  $("fade").addEventListener("change", () => setFade($("fade").value));
  showTypes();

  const names = Object.keys(panels);
  names.forEach((name, i) => {
    const tab = $("tab-" + name);
    const choose = (n) => {
      state.tab = n;
      showPanel();
    };
    tab.addEventListener("click", () => choose(name));
    tab.addEventListener("keydown", (e) => {
      const by = { ArrowLeft: -1, ArrowRight: 1 }[e.key];
      if (!by) return;
      const next = names[(i + by + names.length) % names.length];
      choose(next);
      $("tab-" + next).focus();
    });
  });

  new ResizeObserver(redraw).observe($("scroll"));
  matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => {
    readColors();
    redraw();
  });
  if (!readAddress()) {
    if (model.failure) showViolation();
    else refresh();
  }
  window.addEventListener("hashchange", readAddress);
  started = true;
}

/** Fills the menu that switches types of messages off and on. */
function showTypes() {
  const types = layout.messageTypes(model);
  $("types").hidden = types.length < 2;
  const title = () => {
    const shown = types.length - state.hidden.size;
    $("types").querySelector("summary").textContent = shown === types.length ? "Message types" : `Message types: ${shown} of ${types.length}`;
  };
  const boxes = types.map(({ name, count }) => {
    const box = element("input", { type: "checkbox" });
    box.checked = true;
    box.addEventListener("change", () => {
      if (box.checked) state.hidden.delete(name);
      else state.hidden.add(name);
      title();
      refresh();
    });
    return element("label", {}, box, element("span", {}, layout.shortName(name)), element("span", {}, count.toLocaleString("en")));
  });
  $("choices").replaceChildren(...boxes);
  document.addEventListener("pointerdown", (e) => {
    if (!e.target.closest("#types")) $("types").open = false;
  });
}

start();
