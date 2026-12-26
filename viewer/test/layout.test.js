import assert from "node:assert/strict";
import { test } from "node:test";
import * as layout from "#layout";

const S = 1e9;
const node = (name) => ({ name, states: [{ from: 0, to: 10 * S, state: "up" }] });
const message = (id, seq, from, to, sent, ...copies) => ({ id, seq, name: "p.Ping", from, to, sent, copies });

/** A run with three nodes, in which a talks to b, and b to c. */
function model(changes = {}) {
  return {
    end: 10 * S,
    nodes: [node("a"), node("b"), node("c")],
    messages: [
      message(1, 1, 0, 1, 1 * S, { seq: 3, at: 2 * S }),
      message(2, 2, 2, 0, 1 * S, { seq: 9, at: 8 * S }),
      message(3, 4, 1, 2, 3 * S, { seq: 6, at: 4 * S }),
      message(4, 5, 0, 1, 3 * S, { seq: 7, at: 5 * S }),
      message(5, 8, 0, 2, 6 * S, { seq: 8.5, at: 6 * S, lost: "bad luck" }),
    ],
    marks: [{ seq: 10, at: 9 * S, kind: "log", node: 2, detail: "hello" }],
    faults: [],
    ops: [],
    counts: [],
    ...changes,
  };
}

test("formatTime writes times like Go and loses nothing", () => {
  for (const [ns, want] of [
    [0, "0s"], [7, "7ns"], [1500, "1.5µs"], [20_250_000, "20.25ms"], [1e9, "1s"], [11_772_459_899, "11.772459899s"],
    [3_600_000_000_001, "3600.000000001s"], [-1500, "-1.5µs"], [100_000_000, "100ms"],
  ]) assert.equal(layout.formatTime(ns), want);
});

test("ticks are round, inside of the view, and not too many", () => {
  for (let span = 1000; span < 1e13; span *= 1.7) {
    for (const from of [0, 1234567, 9.9e9]) {
      const view = { from, to: from + span };
      const list = layout.ticks(view, 10);
      assert.ok(list.length >= 1 && list.length <= 11, `${list.length} ticks for ${span}`);
      const labels = new Set(list.map((t) => t.label));
      assert.equal(labels.size, list.length, `labels repeat: ${[...labels]}`);
      for (const t of list) assert.ok(t.at >= view.from && t.at <= view.to);
    }
  }
  assert.deepEqual(layout.ticks({ from: 0, to: 2 * S }, 4).map((t) => t.label), ["0.0s", "0.5s", "1.0s", "1.5s", "2.0s"]);
  assert.deepEqual(layout.ticks({ from: 0, to: 2e7 }, 2).map((t) => t.label), ["0ms", "10ms", "20ms"]);
});

test("a view stays inside of the run", () => {
  const end = 10 * S;
  assert.deepEqual(layout.clamp({ from: -5, to: S - 5 }, end), { from: 0, to: S });
  assert.deepEqual(layout.clamp({ from: 9.5 * S, to: 11 * S }, end), { from: 8.5 * S, to: end });
  assert.deepEqual(layout.clamp({ from: -S, to: 20 * S }, end), { from: 0, to: end });
  assert.deepEqual(layout.clamp({ from: 5, to: 5 }, end), { from: 5, to: 5 + layout.MIN_SPAN });
  assert.deepEqual(layout.clamp({ from: 0, to: 0 }, 0), { from: 0, to: layout.MIN_SPAN }); // a run without time
  assert.deepEqual(layout.pan({ from: S, to: 3 * S }, 0.5, end), { from: 2 * S, to: 4 * S });
  assert.deepEqual(layout.pan({ from: S, to: 3 * S }, -9, end), { from: 0, to: 2 * S });
});

test("zoom keeps the time under the pointer in its place", () => {
  const view = layout.zoom({ from: 2 * S, to: 6 * S }, 0.5, 3 * S, 10 * S);
  assert.deepEqual(view, { from: 2.5 * S, to: 4.5 * S });
  assert.deepEqual(layout.zoom({ from: 0, to: 10 * S }, 2, 3 * S, 10 * S), { from: 0, to: 10 * S });
  let v = { from: 0, to: 10 * S };
  for (let i = 0; i < 100; i++) v = layout.zoom(v, 0.5, 3 * S, 10 * S);
  assert.ok(Math.abs(v.to - v.from - layout.MIN_SPAN) < 1);
  assert.ok(v.from <= 3 * S && v.to >= 3 * S);
});

test("reveal moves the view only if it has to", () => {
  const view = { from: 2 * S, to: 4 * S };
  assert.equal(layout.reveal(view, 2 * S, 3 * S, 10 * S), view);
  assert.deepEqual(layout.reveal(view, 7 * S, 7 * S, 10 * S), { from: 6 * S, to: 8 * S });
  const wide = layout.reveal(view, 4 * S, 8 * S, 10 * S);
  assert.ok(wide.from <= 4 * S && wide.to >= 8 * S);
});

test("firstView shows what leads to the violation", () => {
  assert.deepEqual(layout.firstView(model()), { from: 0, to: 10 * S });
  const op = (id, from, to) => ({ id, client: 0, track: 0, from: from * S, to: to * S });
  const order = { culprit: 2, stuck: [1, 2], done: [0], key: "x", state: "" };
  const v = layout.firstView(model({ ops: [op(0, 3, 4), op(1, 5, 9), op(2, 6, 7)], failure: { at: 7 * S, node: 0, order } }));
  assert.ok(v.from < 3 * S && v.from > 2 * S && v.to > 7 * S && v.to < 8 * S, JSON.stringify(v));

  // Of a long order only the end matters.
  const long = Array.from({ length: 9 }, (_, i) => op(i, i, i + 1));
  const w3 = layout.firstView(model({ ops: long, failure: { at: 9 * S, node: 0, order: { culprit: 8, stuck: [8], done: [0, 1, 2, 3, 4, 5, 6, 7] } } }));
  assert.ok(w3.from > 4 * S && w3.from < 5 * S, JSON.stringify(w3));

  const many = Array.from({ length: 100 }, (_, i) => message(i, i + 1, 0, 1, i * 1e7));
  const w = layout.firstView(model({ messages: many, failure: { at: 0.99 * S, node: -1 } }));
  assert.ok(w.from > 0.3 * S && w.from < 0.4 * S, JSON.stringify(w));
  assert.equal(layout.firstView(model({ messages: [], failure: { at: S, node: -1 } })).from, 0);
});

test("packRows never puts two spans on top of each other", () => {
  assert.deepEqual(layout.packRows([{ from: 0, to: 5 }, { from: 1, to: 2 }, { from: 2, to: 4 }, { from: 5, to: 9 }]), [0, 1, 1, 0]);
  assert.deepEqual(layout.packRows([{ from: 3, to: 3 }, { from: 3, to: 3 }]), [0, 1]);
  let seed = 1;
  const random = (n) => (seed = (seed * 48271) % 2147483647) % n;
  const spans = Array.from({ length: 200 }, () => {
    const from = random(1000);
    return { from, to: from + random(60) };
  }).sort((a, b) => a.from - b.from);
  const rows = layout.packRows(spans);
  spans.forEach((a, i) => spans.slice(0, i).forEach((b, j) => {
    if (rows[i] === rows[j]) assert.ok(b.to <= a.from, `${j} and ${i} share row ${rows[i]}`);
  }));
});

test("lanes fill the height, and grow with the operations of a client", () => {
  const op = (client, track) => ({ client, track, from: 0, to: 1 });
  const m = model({ ops: [op(1, 0), op(1, 2), op(-1, 9)], faults: [{ from: 0, to: 5 }, { from: 1, to: 5 }] });
  for (const height of [10, 2000]) {
    const p = layout.lanes(m, height);
    assert.equal(p.lanes[0].top, p.lanesTop);
    assert.ok(p.lanesTop >= layout.SIZES.ruler + 2 * layout.SIZES.fault);
    p.lanes.forEach((l, i) => {
      assert.ok(l.line - l.tracks * layout.SIZES.track > l.top, `operations of lane ${i} leave it`);
      assert.ok(l.line < l.bottom);
      if (i > 0) assert.equal(l.top, p.lanes[i - 1].bottom);
    });
    assert.ok(p.lanes[2].bottom <= p.height && p.height >= height);
  }
  assert.equal(layout.lanes(model({ nodes: [], ops: [] }), 300).height, 300);
});

test("troubled joins the faults of a node", () => {
  const m = model({ faults: [
    { from: 1, to: 4, nodes: [0] }, { from: 2, to: 3, nodes: [0, 1] }, { from: 4, to: 6 }, { from: 8, to: 9, nodes: [1] },
  ] });
  assert.deepEqual(layout.troubled(m, 0), [{ from: 1, to: 6 }]);
  assert.deepEqual(layout.troubled(m, 1), [{ from: 2, to: 3 }, { from: 4, to: 6 }, { from: 8, to: 9 }]);
  assert.deepEqual(layout.troubled(m, 2), [{ from: 4, to: 6 }]);
});

test("messagesIn finds messages that cross the view", () => {
  const ids = (from, to) => layout.messagesIn(model(), { from: from * S, to: to * S }).map((m) => m.id);
  assert.deepEqual(ids(6.5, 7), [2]); // sent before, arrives after
  assert.deepEqual(ids(0, 0.5), []);
  assert.deepEqual(ids(4.5, 6), [2, 4, 5]);
  const open = model({ messages: [message(1, 1, 0, 1, S)] });
  assert.equal(layout.messagesIn(open, { from: 9 * S, to: 10 * S }).length, 1); // still under way
});

test("thin keeps the number of lines small and says so", () => {
  const list = Array.from({ length: 1001 }, (_, i) => i);
  assert.deepEqual(layout.thin(list, 2000), { every: 1, list });
  const t = layout.thin(list, 100);
  assert.equal(t.every, 11);
  assert.ok(t.list.length <= 100);
  assert.equal(layout.thin([], 5).every, 1);
});

test("density counts every event once", () => {
  const d = layout.density(model(), 5);
  assert.equal(d.reduce((a, b) => a + b), 11);
  assert.deepEqual(d, [2, 3, 2, 2, 2]);
  assert.deepEqual(layout.density(model({ end: 0, messages: [], marks: [{ at: 0 }] }), 2), [1, 0]);
});

test("distance is that to the piece of the line, not beyond it", () => {
  assert.equal(layout.distance(5, 3, 0, 0, 10, 0), 3);
  assert.equal(layout.distance(-3, 4, 0, 0, 10, 0), 5);
  assert.equal(layout.distance(3, 4, 0, 0, 0, 0), 5);
});

test("causalPast follows messages back, and nothing else", () => {
  const m = model();
  // c got message 3, which b sent after it had got message 1 from a.
  assert.deepEqual(layout.causalPast(m, { node: 2, seq: 6 }), [1, 4, 6]);
  // The second message to b came too late to have an effect on c.
  assert.deepEqual(layout.causalPast(m, { node: 1, seq: 7 }), [5, 7, 0]);
  // What was lost has no effect.
  assert.deepEqual(layout.causalPast(m, { node: 2, seq: 10 }), [1, 4, 10]);
  assert.deepEqual(layout.causalPast(m, { node: 0, seq: 1 }), [1, 0, 0]);
});

test("causalPast agrees with a search over all chains of messages", () => {
  let seed = 7;
  const random = (n) => (seed = (seed * 48271) % 2147483647) % n;
  for (let round = 0; round < 200; round++) {
    const nodes = 2 + random(4);
    const messages = [];
    const flying = [];
    for (let seq = 1; seq <= 60; seq++) {
      if (flying.length && random(2)) {
        const m = flying[random(flying.length)]; // it may arrive again
        m.copies.push({ seq, at: seq, ...(random(5) === 0 && { lost: "x" }) });
      } else {
        const m = message(seq, seq, random(nodes), random(nodes), seq);
        messages.push(m);
        flying.push(m);
      }
    }
    const m = { nodes: new Array(nodes).fill(0), messages, marks: [] };
    const point = { node: random(nodes), seq: 1 + random(60) };
    const want = m.nodes.map(() => 0);
    const visit = (n, seq) => { // everything on n up to seq is in the past
      if (seq <= want[n]) return;
      want[n] = seq;
      for (const x of messages) for (const c of x.copies) if (x.to === n && !c.lost && c.seq <= seq) visit(x.from, x.seq);
    };
    visit(point.node, point.seq);
    assert.deepEqual(layout.causalPast(m, point), want);
  }
});

test("messageInPast looks at the arrival, or at the sender if there is none", () => {
  const [first, , , late, lost] = model().messages;
  const past = [1, 4, 6];
  assert.equal(layout.messageInPast(past, first, first.copies[0]), true);
  assert.equal(layout.messageInPast(past, late, late.copies[0]), false);
  assert.equal(layout.messageInPast(past, lost, lost.copies[0]), false);
  assert.equal(layout.messageInPast([8, 0, 0], lost, lost.copies[0]), true);
  assert.equal(layout.messageInPast([8, 0, 0], lost, null), true);
  assert.equal(layout.messageInPast(null, late, late.copies[0]), true);
});

test("pointOf says where a selection is", () => {
  const m = model();
  const of = (kind, item) => layout.pointOf(m, { kind, item });
  assert.equal(layout.pointOf(m, null), null);
  assert.deepEqual(of("message", m.messages[0]), { node: 1, seq: 3 });
  assert.deepEqual(of("message", m.messages[4]), { node: 0, seq: 8 }); // lost, so it ends where it began
  assert.deepEqual(of("mark", m.marks[0]), { node: 2, seq: 10 });
  assert.equal(of("mark", { node: -1, seq: 1 }), null);
  assert.deepEqual(of("op", { client: 2, to: 5 * S }), { node: 2, seq: 7 });
  assert.equal(of("op", { client: -1, to: 5 * S }), null);
  assert.equal(of("fault", {}), null);
});

test("role names the operations of a counterexample", () => {
  const m = model({ failure: { order: { culprit: 3, stuck: [3, 4], done: [1] } } });
  assert.deepEqual([0, 1, 3, 4].map((id) => layout.role(m, { id })), ["", "done", "culprit", "stuck"]);
  assert.equal(layout.role(model(), { id: 3 }), "");
});

test("events are listed in their order", () => {
  const m = model();
  const all = layout.eventsIn(m, { from: 0, to: m.end });
  assert.equal(all.length, 11);
  all.forEach((e, i) => i > 0 && assert.ok(e.seq > all[i - 1].seq));
  assert.equal(all[0].node + " " + all[0].text, "a sends Ping to b");
  assert.equal(all[2].node + " " + all[2].text, "b gets Ping from a");
  assert.equal(all[8].text, "Ping from a is lost: bad luck");
  assert.deepEqual([all[0], all[2], all[8], all[10]].map((e) => e.what), ["sent", "arrived", "lost", "mark"]);
  assert.equal(all[10].text, "log hello");
  assert.deepEqual(layout.eventsIn(m, { from: 5.5 * S, to: 7 * S }).map((e) => e.seq), [8, 8.5]);
  assert.deepEqual(layout.eventsBefore(m, 5 * S, 2).map((e) => e.seq), [6, 7]);
});

test("faultsAt includes what has not ended", () => {
  const m = model({ faults: [{ from: 0, to: 5 }, { from: 2, to: 9, open: true }, { from: 6, to: 8 }] });
  assert.deepEqual(layout.faultsAt(m, 5).map((f) => f.from), [2]);
  assert.deepEqual(layout.faultsAt(m, 9).map((f) => f.from), [2]);
});

test("causalFuture follows messages on, and nothing else", () => {
  const m = model();
  // b got message 1 from a, and then sent message 3 to c.
  assert.deepEqual(layout.causalFuture(m, { node: 0, seq: 1 }), [1, 3, 6]);
  // The second message from a comes to b after b has sent to c.
  assert.deepEqual(layout.causalFuture(m, { node: 0, seq: 5 }), [5, 7, Infinity]);
  // What was lost has no effect.
  assert.deepEqual(layout.causalFuture(m, { node: 0, seq: 8 }), [8, Infinity, Infinity]);
  assert.deepEqual(layout.causalFuture(m, { node: 2, seq: 2 }), [9, Infinity, 2]);
});

// What one event can influence is what has it in its past.
test("causalFuture is the mirror image of causalPast", () => {
  let seed = 11;
  const random = (n) => (seed = (seed * 48271) % 2147483647) % n;
  for (let round = 0; round < 100; round++) {
    const nodes = 2 + random(4);
    const messages = [];
    const events = []; // {node, seq}
    for (let seq = 1; seq <= 50; seq++) {
      if (messages.length && random(2)) {
        const m = messages[random(messages.length)];
        const lost = random(5) === 0;
        m.copies.push({ seq, at: seq, ...(lost && { lost: "x" }) });
        if (!lost) events.push({ node: m.to, seq });
      } else {
        messages.push(message(seq, seq, random(nodes), random(nodes), seq));
        events.push({ node: messages.at(-1).from, seq });
      }
    }
    const m = { nodes: new Array(nodes).fill(0), messages, marks: [] };
    const start = events[random(events.length)];
    const future = layout.causalFuture(m, start);
    for (const e of events) {
      const influenced = e.seq >= start.seq && layout.causalPast(m, e)[start.node] >= start.seq;
      assert.equal(e.seq >= future[e.node], influenced, `${JSON.stringify(start)} on ${JSON.stringify(e)}`);
    }
  }
});

test("messageInFuture looks at the sender", () => {
  const [first, second, , late] = model().messages;
  assert.equal(layout.messageInFuture([5, 7, Infinity], first), false);
  assert.equal(layout.messageInFuture([5, 7, Infinity], late), true);
  assert.equal(layout.messageInFuture([5, 7, Infinity], second), false);
  assert.equal(layout.messageInFuture(null, first), true);
});

test("startOf says where a selection begins", () => {
  const m = model();
  const of = (kind, item) => layout.startOf(m, { kind, item });
  assert.equal(layout.startOf(m, null), null);
  assert.deepEqual(of("message", m.messages[0]), { node: 0, seq: 1 });
  assert.deepEqual(of("mark", m.marks[0]), { node: 2, seq: 10 });
  assert.deepEqual(of("op", { client: 2, from: 4 * S, to: 5 * S }), { node: 2, seq: 6 }); // the event at 4 s counts
  assert.deepEqual(of("op", { client: 2, from: 0, to: 5 * S }), { node: 2, seq: 1 });
  assert.equal(of("op", { client: -1, from: 0, to: S }), null);
  assert.equal(of("fault", {}), null);
});

test("advance crosses the diagram in the time it should, then moves the diagram", () => {
  const end = 100 * S;
  const view = { from: 10 * S, to: 20 * S };
  const go = (state, elapsed, speed = 1, until = end) => layout.advance(state, elapsed, speed, until, end);
  assert.deepEqual(go({ cursor: 10 * S, view }, layout.CROSSING / 2), { cursor: 15 * S, view, done: false });
  assert.deepEqual(go({ cursor: 10 * S, view }, layout.CROSSING / 4, 2), { cursor: 15 * S, view, done: false });
  assert.deepEqual(go({ cursor: 17 * S, view }, layout.CROSSING / 10), { cursor: 18 * S, view: { from: 10.5 * S, to: 20.5 * S }, done: false });
  assert.deepEqual(go({ cursor: 17 * S, view }, layout.CROSSING, 4, 17.2 * S), { cursor: 17.2 * S, view, done: true });
  // At the end of the run the diagram stays, and the cursor goes on.
  assert.deepEqual(go({ cursor: 98 * S, view: { from: 90 * S, to: end } }, layout.CROSSING), { cursor: end, view: { from: 90 * S, to: end }, done: true });
  // If somebody has moved the diagram away, it comes back.
  const back = go({ cursor: 50 * S, view }, 1).view;
  assert.ok(back.from < 50 * S && back.to > 50 * S && back.to - back.from === 10 * S);
});

test("playing stops at the violation, then at the end", () => {
  assert.equal(layout.stopAt(model(), 0), 10 * S);
  const m = model({ failure: { at: 4 * S } });
  assert.deepEqual([0, 4 * S - 1, 4 * S, 5 * S].map((at) => layout.stopAt(m, at)), [4 * S, 4 * S, 10 * S, 10 * S]);
});

test("underWay finds every copy and how far it has come", () => {
  const m = model();
  const at = (t) => layout.underWay(m, t).map(({ m, share }) => [m.id, share]);
  assert.deepEqual(at(0.5 * S), []);
  assert.deepEqual(at(1.5 * S), [[1, 0.5], [2, 0.5 / 7]]);
  assert.deepEqual(at(2 * S), [[2, 1 / 7]]); // the first has just arrived
  assert.deepEqual(at(6 * S), [[2, 5 / 7]]); // lost at once
  m.messages[0].copies.push({ seq: 3.5, at: 5 * S });
  assert.deepEqual(at(1.5 * S), [[1, 0.5], [1, 0.125], [2, 0.5 / 7]]);
});

test("nodesIn looks at the state of that moment", () => {
  const m = model();
  m.nodes[1].states = [{ from: 0, to: 3 * S, state: "up" }, { from: 3 * S, to: 5 * S, state: "down" }, { from: 5 * S, to: 10 * S, state: "up" }];
  assert.deepEqual([2, 3, 5].map((t) => layout.nodesIn(m, "down", t * S)), [[], ["b"], []]);
});

test("messageTypes puts the most frequent first", () => {
  const m = model();
  m.messages[1].name = m.messages[4].name = "p.Ack";
  m.messages[2].name = "p.Bye";
  m.messages[3].name = "p.Ack";
  assert.deepEqual(layout.messageTypes(m), [{ name: "p.Ack", count: 3 }, { name: "p.Bye", count: 1 }, { name: "p.Ping", count: 1 }]);
});

test("an address leads back to what it was made from", () => {
  const m = model({ ops: [{ id: 0, from: 0, to: S }], faults: [{ id: 7, from: 0, to: S }] });
  const items = { message: m.messages[2], mark: m.marks[0], op: m.ops[0], fault: m.faults[0] };
  for (const [kind, item] of Object.entries(items)) {
    for (const fade of layout.FADES) {
      const state = { view: { from: 2 * S, to: 3 * S }, cursor: 5, selection: { kind, item }, fade };
      const read = layout.parseAddress(layout.formatAddress(state), m);
      assert.deepEqual(read, { ...state, fade: fade === "past" ? null : fade });
      assert.equal(read.selection.item, item);
    }
  }
  assert.equal(layout.formatAddress({ view: { from: 0.4, to: 99.6 }, cursor: null, selection: null, fade: "past" }), "from=0&to=100");
});

test("an address that makes no sense is ignored", () => {
  const nothing = { view: null, cursor: null, selection: null, fade: null };
  for (const text of ["", "chapter-2", "from=1", "from=5&to=5", "from=-1&to=5", "from=1e3&to=NaN", "cursor=99999999999999", "message=77", "op=0", "fade=no",
    "mark=__proto__"]) {
    assert.deepEqual(layout.parseAddress(text, model()), nothing, text);
  }
  assert.deepEqual(layout.parseAddress("from=0&to=9999999999999", model()).view, { from: 0, to: 10 * S });
});
