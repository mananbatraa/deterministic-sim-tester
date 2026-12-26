// Everything about the diagram that needs no browser: which part of the run is
// shown, where things go, and what can have influenced what. All times are
// nanoseconds, and a view is a part {from, to} of the run.

const MS = 1e6;
const SECOND = 1e9;

/** The shortest time that can fill the diagram. */
export const MIN_SPAN = 1000;

/** The number that the trace has for "no node". */
export const NO_NODE = -1;

// Times

/** Formats a time in full, like Go does: "1.5s", "20.25ms", "0s". */
export function formatTime(ns) {
  if (ns < 0) return "-" + formatTime(-ns);
  if (ns === 0) return "0s";
  if (ns >= SECOND) return decimal(ns, 9) + "s";
  if (ns >= MS) return decimal(ns, 6) + "ms";
  if (ns >= 1000) return decimal(ns, 3) + "µs";
  return Math.round(ns) + "ns";
}

/** Divides a whole number by a power of ten without rounding. */
function decimal(value, places) {
  const digits = String(Math.round(value)).padStart(places + 1, "0");
  const rest = digits.slice(-places).replace(/0+$/, "");
  return digits.slice(0, -places) + (rest && "." + rest);
}

/** Returns round times in the view, as many as fit but at most max, with their labels. */
export function ticks(view, max) {
  const raw = (view.to - view.from) / Math.max(1, max);
  let step = 1;
  while (step < raw) step *= 10;
  if (step >= 10 && step / 5 >= raw) step /= 5;
  else if (step >= 10 && step / 2 >= raw) step /= 2;
  const inSeconds = view.to >= SECOND;
  const [places, unit] = inSeconds ? [9, "s"] : [6, "ms"];
  const shown = Math.max(0, places - Math.floor(Math.log10(step) + 1e-9));
  const out = [];
  for (let at = Math.ceil(view.from / step) * step; at <= view.to; at += step) {
    out.push({ at, label: (at / 10 ** places).toFixed(shown) + unit });
  }
  return out;
}

// Views

/** Returns the view moved and shrunk so that it lies in a run of this length. */
export function clamp(view, end) {
  const span = Math.min(Math.max(view.to - view.from, MIN_SPAN), Math.max(end, MIN_SPAN));
  const from = Math.min(Math.max(view.from, 0), Math.max(end, MIN_SPAN) - span);
  return { from, to: from + span };
}

/** Multiplies the length of the view by factor. The time at stays where it is. */
export function zoom(view, factor, at, end) {
  const span = Math.min(Math.max((view.to - view.from) * factor, MIN_SPAN), Math.max(end, MIN_SPAN));
  const share = (at - view.from) / (view.to - view.from);
  const from = at - share * span;
  return clamp({ from, to: from + span }, end);
}

/** Moves the view by a part of its length. */
export function pan(view, share, end) {
  const by = (view.to - view.from) * share;
  return clamp({ from: view.from + by, to: view.to + by }, end);
}

/** Returns the view if it shows this part of the run, or else one that does. */
export function reveal(view, from, to, end) {
  if (from >= view.from && to <= view.to) return view;
  const span = Math.max(view.to - view.from, (to - from) * 1.25);
  const middle = (from + to) / 2;
  return clamp({ from: middle - span / 2, to: middle + span / 2 }, end);
}

/** How many messages before a violation the page shows at first. */
const CONTEXT_MESSAGES = 60;

/** Returns the part of the run to begin with: what leads to the violation, or all. */
export function firstView(model) {
  const whole = clamp({ from: 0, to: model.end }, model.end);
  const f = model.failure;
  if (!f) return whole;
  let from = f.at;
  if (f.order) {
    for (const id of [f.order.culprit, ...f.order.stuck, ...f.order.done.slice(-3)]) {
      from = Math.min(from, model.ops[id].from);
    }
  } else {
    const before = model.messages.filter((m) => m.sent <= f.at);
    from = before.length > 0 ? before[Math.max(0, before.length - CONTEXT_MESSAGES)].sent : 0;
  }
  const margin = Math.max((f.at - from) * 0.08, MIN_SPAN);
  return clamp({ from: from - margin, to: f.at + margin }, model.end);
}

// Places

/** Puts spans {from, to} into as few rows as possible and returns the row of each. */
export function packRows(spans) {
  const free = [];
  return spans.map((s) => {
    let row = free.findIndex((until) => until <= s.from);
    if (row < 0) row = free.length;
    // Something that ends at once still takes its place.
    free[row] = Math.max(s.to, s.from + 1);
    return row;
  });
}

export const SIZES = { ruler: 26, fault: 18, track: 18, lane: 62, bottom: 18 };

/**
 * Computes where everything goes from top to bottom: the ruler, the rows of the faults, and
 * a lane per node with its operations above the line. Lanes share what is left of the height.
 */
export function lanes(model, height) {
  const faultRows = packRows(model.faults);
  const rows = faultRows.reduce((n, r) => Math.max(n, r + 1), 0);
  const top = SIZES.ruler + rows * SIZES.fault + (rows > 0 ? 8 : 0);
  const tracks = model.nodes.map(() => 0);
  for (const op of model.ops) {
    if (op.client !== NO_NODE) tracks[op.client] = Math.max(tracks[op.client], op.track + 1);
  }
  const least = tracks.map((n) => SIZES.lane + Math.max(0, n - 1) * SIZES.track);
  const needed = top + least.reduce((a, b) => a + b, 0) + SIZES.bottom;
  const extra = model.nodes.length ? Math.max(0, height - needed) / model.nodes.length : 0;
  let y = top;
  const out = model.nodes.map((_, i) => {
    const h = least[i] + extra;
    // The operations are above the line, so it is below the middle where there are some.
    const lane = { top: y, bottom: y + h, line: y + (h + tracks[i] * SIZES.track) / 2, tracks: tracks[i] };
    y += h;
    return lane;
  });
  return { faultRows, faultTop: SIZES.ruler, lanesTop: top, lanes: out, height: Math.max(height, needed) };
}

/** Returns the times in which any fault hits a node, joined where they overlap. */
export function troubled(model, node) {
  const out = [];
  for (const f of model.faults) {
    if (f.nodes && f.nodes.length > 0 && !f.nodes.includes(node)) continue;
    const last = out[out.length - 1];
    if (last && f.from <= last.to) last.to = Math.max(last.to, f.to);
    else out.push({ from: f.from, to: f.to });
  }
  return out;
}

/** Returns when a message was last seen: its last arrival or loss, or null if it is still under way. */
export function lastSeen(m) {
  return m.copies.length ? Math.max(...m.copies.map((c) => c.at)) : null;
}

/** Returns the messages that are on their way in some moment of the view. */
export function messagesIn(model, view) {
  return model.messages.filter((m) => m.sent <= view.to && (lastSeen(m) ?? Infinity) >= view.from);
}

/** Returns at most max entries, spread evenly, and how many entries stand behind each. */
export function thin(list, max) {
  const every = Math.max(1, Math.ceil(list.length / max));
  return { every, list: every === 1 ? list : list.filter((_, i) => i % every === 0) };
}

/** Counts the events of the run in equal pieces of time. */
export function density(model, pieces) {
  const out = new Array(pieces).fill(0);
  const end = Math.max(model.end, 1);
  const add = (at) => out[Math.min(pieces - 1, Math.floor((at / end) * pieces))]++;
  for (const m of model.messages) {
    add(m.sent);
    for (const c of m.copies) add(c.at);
  }
  for (const k of model.marks) add(k.at);
  return out;
}

/** Returns the distance of a point from a line between two others. */
export function distance(x, y, x1, y1, x2, y2) {
  const dx = x2 - x1;
  const dy = y2 - y1;
  const length = dx * dx + dy * dy;
  const t = length === 0 ? 0 : Math.min(1, Math.max(0, ((x - x1) * dx + (y - y1) * dy) / length));
  return Math.hypot(x - x1 - t * dx, y - y1 - t * dy);
}

// Causality

/** Returns the number of the last event that is shown up to this time, or 0. */
export function seqAt(model, at) {
  let seq = 0;
  const see = (e, t) => {
    if (t <= at) seq = Math.max(seq, e.seq);
  };
  for (const m of model.messages) {
    see(m, m.sent);
    for (const c of m.copies) see(c, c.at);
  }
  for (const k of model.marks) see(k, k.at);
  return seq;
}

/**
 * Returns where and when a selection {kind, item} is, as {node, seq}, or null if it
 * does not belong to one node.
 */
export function pointOf(model, selection) {
  if (!selection) return null;
  const { kind, item } = selection;
  switch (kind) {
    case "op":
      return item.client === NO_NODE ? null : { node: item.client, seq: seqAt(model, item.to) };
    case "message": {
      const arrived = item.copies.filter((c) => !c.lost);
      if (arrived.length === 0) return { node: item.from, seq: item.seq };
      return { node: item.to, seq: arrived[0].seq };
    }
    case "mark":
      return item.node === NO_NODE ? null : { node: item.node, seq: item.seq };
    default:
      return null;
  }
}

/**
 * Returns the causal past of a point {node, seq} as the number of the last event of
 * every node that can have influenced it, 0 for a node without any. What is not in it cannot be
 * the reason for what happened at the point: no chain of messages leads there.
 */
export function causalPast(model, point) {
  const past = model.nodes.map(() => 0);
  past[point.node] = point.seq;
  const arrivals = [];
  for (const m of model.messages) {
    for (const c of m.copies) {
      if (!c.lost && c.seq <= point.seq) arrivals.push({ m, seq: c.seq });
    }
  }
  // A message is sent before it arrives, so going back in time sees every arrival
  // after all that it can have an effect on.
  arrivals.sort((a, b) => b.seq - a.seq);
  for (const { m, seq } of arrivals) {
    if (seq <= past[m.to]) past[m.from] = Math.max(past[m.from], m.seq);
  }
  return past;
}

/** Says whether a copy of a message, or the message if there is none, is part of a past. Without a past, everything is. */
export function messageInPast(past, m, copy) {
  if (!past) return true;
  return copy && !copy.lost ? copy.seq <= past[m.to] : m.seq <= past[m.from];
}

// Text

/** Returns what an operation has to do with a violation: "culprit", "stuck", "done" or "". */
export function role(model, op) {
  const order = model.failure?.order;
  if (!order) return "";
  if (op.id === order.culprit) return "culprit";
  if (order.stuck.includes(op.id)) return "stuck";
  return order.done.includes(op.id) ? "done" : "";
}

/** Returns the last part of the name of a Go type. */
export function shortName(name) {
  return name.slice(name.lastIndexOf(".") + 1);
}

/** Returns all events in the view as lines {at, seq, kind, what, item, node, text}, in their order. */
export function eventsIn(model, view) {
  const name = (id) => (id === NO_NODE ? "" : model.nodes[id].name);
  const shown = (at) => at >= view.from && at <= view.to;
  const out = [];
  for (const m of model.messages) {
    const what = shortName(m.name);
    if (shown(m.sent)) {
      out.push({ at: m.sent, seq: m.seq, kind: "message", what: "sent", item: m, node: name(m.from), text: `sends ${what} to ${name(m.to)}` });
    }
    for (const c of m.copies) {
      if (!shown(c.at)) continue;
      const text = c.lost ? `${what} from ${name(m.from)} is lost: ${c.lost}` : `gets ${what} from ${name(m.from)}`;
      out.push({ at: c.at, seq: c.seq, kind: "message", what: c.lost ? "lost" : "arrived", item: m, node: name(m.to), text });
    }
  }
  for (const k of model.marks) {
    if (!shown(k.at)) continue;
    const text = [k.kind, k.name, k.detail].filter(Boolean).join(" ");
    out.push({ at: k.at, seq: k.seq, kind: "mark", what: "mark", item: k, node: name(k.node), text });
  }
  return out.sort((a, b) => a.seq - b.seq);
}

/** Returns the last events up to a time, at most max of them. */
export function eventsBefore(model, at, max) {
  return eventsIn(model, { from: 0, to: at }).filter((e) => e.item.kind !== "failure").slice(-max);
}

/** Returns the faults that are in force at a time. */
export function faultsAt(model, at) {
  return model.faults.filter((f) => f.from <= at && (f.to > at || f.open));
}
