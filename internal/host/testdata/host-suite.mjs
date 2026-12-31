// packages/host/src/room.ts
var ROOM_PARTS = ["nodes", "others", "use", "scale"];
var NODES_MAX = 500;
var BOXES_MAX = 5000;
var NAME_MAX = 300;
var isObject = (v) => typeof v === "object" && v !== null && !Array.isArray(v);
var name = (v) => typeof v === "string" && v !== "" && v.length <= NAME_MAX;
var amount = (v) => typeof v === "number" && Number.isFinite(v) && v >= 0;
var whole = (v) => amount(v) && Number.isInteger(v);
var time = (v) => typeof v === "string" && !Number.isNaN(Date.parse(v));
var maybe = (is, ...all) => all.every((v) => v === undefined || is(v));
var list = (v, max, is) => Array.isArray(v) && v.length <= max && v.every((x) => isObject(x) && is(x));
var isNode = (n) => name(n["name"]) && typeof n["ready"] === "boolean" && amount(n["cpu"]) && amount(n["memory"]) && maybe(amount, n["usedCpu"], n["usedMemory"], n["otherCpu"], n["otherMemory"]) && maybe((v) => v === true, n["shared"]);
var isBox = (b) => name(b["id"]) && maybe(name, b["node"], b["conversation"], b["shape"]) && ["conversation", "spare", "other"].includes(String(b["kind"])) && time(b["since"]) && amount(b["keepCpu"]) && amount(b["keepMemory"]) && maybe(amount, b["usedCpu"], b["usedMemory"], b["agentMemory"], b["agentLimit"], b["cpuLimit"]);
var isShape = (s) => name(s["mark"]) && Array.isArray(s["agents"]) && s["agents"].every((a) => typeof a === "string" && a.length <= NAME_MAX) && amount(s["cpu"]) && amount(s["memory"]) && whole(s["held"]) && whole(s["want"]);
var isScale = (s) => isObject(s) && whole(s["min"]) && whole(s["max"]) && whole(s["target"]) && ["steady", "adding", "removing", "refused"].includes(String(s["state"])) && maybe(time, s["since"]);
var isKill = (k) => name(k["conversation"]) && time(k["at"]) && maybe(amount, k["memory"]);
var isSpares = (s) => isObject(s) && whole(s["floor"]) && whole(s["share"]);
function roomOf(v) {
  if (!isObject(v) || !time(v["at"]))
    return;
  if (!list(v["nodes"], NODES_MAX, isNode) || !list(v["boxes"], BOXES_MAX, isBox) || !list(v["shapes"], NODES_MAX, isShape))
    return;
  if (!maybe(isSpares, v["spares"]) || !maybe(isScale, v["scale"]) || v["kills"] !== undefined && !list(v["kills"], BOXES_MAX, isKill))
    return;
  if (v["unread"] !== undefined && !(Array.isArray(v["unread"]) && v["unread"].every((x) => typeof x === "string")))
    return;
  const unread = ROOM_PARTS.filter((p) => v["unread"]?.includes(p));
  const { unread: _unread, ...rest } = v;
  return { ...rest, ...unread.length ? { unread } : {} };
}

// packages/host/src/contract.ts
var HOST_CONTRACT = 1;
var REFUSALS = ["not-yours", "no-conversation", "no-session", "busy", "no-turn", "cannot", "failed", "bad-frame"];
var OWN_TURN = "own_";
var PUSH_COMMITS = 20;
var isObject2 = (v) => typeof v === "object" && v !== null && !Array.isArray(v);
var str = (o, k) => typeof o[k] === "string";
var filled = (o, k) => typeof o[k] === "string" && o[k] !== "";
var num = (o, k) => typeof o[k] === "number" && Number.isFinite(o[k]);
var count = (o, k) => Number.isInteger(o[k]) && o[k] >= 0;
var optStr = (o, k) => o[k] === undefined || str(o, k);
function json(line) {
  try {
    const v = JSON.parse(line);
    return isObject2(v) ? v : undefined;
  } catch {
    return;
  }
}
var isFile = (v) => isObject2(v) && filled(v, "name") && str(v, "type") && count(v, "size") && filled(v, "path") && String(v["path"]).startsWith("/") && !("data" in v);
var isBudget = (v) => isObject2(v) && num(v, "usd") && v["usd"] >= 0 && count(v, "steps");
var isQuestion = (v) => isObject2(v) && filled(v, "question") && str(v, "header") && typeof v["multiSelect"] === "boolean" && Array.isArray(v["options"]) && v["options"].every((x) => isObject2(x) && str(x, "label") && str(x, "description"));
var isAsk = (v) => isObject2(v) && (v["kind"] === "question" && Array.isArray(v["questions"]) && v["questions"].length > 0 && v["questions"].every(isQuestion) || v["kind"] === "plan" && str(v, "plan") || v["kind"] === "secret" && filled(v, "name") && filled(v, "label") && str(v, "reason"));
var isTokens = (v) => isObject2(v) && num(v, "input") && num(v, "output") && num(v, "cacheRead") && num(v, "cacheWrite");
var isTodo = (v) => isObject2(v) && str(v, "content") && str(v, "activeForm") && ["pending", "in_progress", "completed"].includes(String(v["status"]));
var isCommit = (v) => isObject2(v) && typeof v["sha"] === "string" && /^[0-9a-f]{40,64}$/.test(v["sha"]) && str(v, "message") && Array.isArray(v["files"]) && v["files"].every((x) => typeof x === "string");
function eventFits(o) {
  switch (o["kind"]) {
    case "turn.started":
      return filled(o, "turn") && str(o, "message") && str(o, "model");
    case "text":
    case "thinking":
      return filled(o, "turn") && count(o, "block") && str(o, "delta");
    case "tool.started":
      return filled(o, "turn") && filled(o, "call") && str(o, "name") && "input" in o && optStr(o, "parent");
    case "tool.ended":
      return filled(o, "call") && str(o, "output") && typeof o["error"] === "boolean" && (o["pictures"] === undefined || Array.isArray(o["pictures"]) && o["pictures"].every(isFile));
    case "todos":
      return filled(o, "turn") && Array.isArray(o["todos"]) && o["todos"].every(isTodo);
    case "asked":
      return filled(o, "turn") && filled(o, "call") && isAsk(o["ask"]);
    case "turn.grew":
      return filled(o, "turn") && (o["why"] === "cost" || o["why"] === "steps") && isBudget(o) && (o["costUsd"] === undefined || num(o, "costUsd"));
    case "turn.ended":
      return filled(o, "turn") && ["done", "stopped", "failed"].includes(String(o["outcome"])) && str(o, "model") && isTokens(o["tokens"]) && num(o, "costUsd") && num(o, "ms") && optStr(o, "error") && optStr(o, "point") && (o["limit"] === undefined || o["limit"] === "cost" || o["limit"] === "steps") && (o["resumable"] === undefined || o["resumable"] === true) && (o["running"] === undefined || o["running"] === true);
    case "suggestion":
      return filled(o, "turn") && filled(o, "text");
    case "task.started":
      return filled(o, "task") && str(o, "description") && optStr(o, "call") && typeof o["background"] === "boolean" && optStr(o, "link");
    case "task.ended":
      return filled(o, "task") && ["completed", "failed", "stopped"].includes(String(o["status"])) && str(o, "summary");
    case "compacted":
      return (o["trigger"] === "manual" || o["trigger"] === "auto") && count(o, "before") && (o["after"] === undefined || count(o, "after"));
    case "limits":
      return ["allowed", "allowed_warning", "rejected"].includes(String(o["status"])) && optStr(o, "window") && (o["used"] === undefined || num(o, "used")) && optStr(o, "resetsAt");
    case "pushed":
      return filled(o, "repository") && filled(o, "branch") && Array.isArray(o["commits"]) && o["commits"].length > 0 && o["commits"].length <= PUSH_COMMITS && o["commits"].every(isCommit);
    case "steered":
      return filled(o, "message") && typeof o["taken"] === "boolean";
    case "session.ended":
      return ["stopped", "idle", "exited"].includes(String(o["why"])) && optStr(o, "error");
    default:
      return false;
  }
}
var KNOWN = new Set(["turn.started", "text", "thinking", "tool.started", "tool.ended", "todos", "asked", "turn.ended", "steered", "session.ended", "suggestion", "task.started", "task.ended", "compacted", "limits", "pushed"]);
function replyFits(o) {
  if (!str(o, "re"))
    return false;
  if (o["ok"] === true)
    return optStr(o, "session") && (o["at"] === undefined || count(o, "at")) && (o["gap"] === undefined || o["gap"] === true);
  return o["ok"] === false && REFUSALS.includes(o["why"]) && str(o, "says");
}
var names = (v) => v === undefined || Array.isArray(v) && v.every((x) => typeof x === "string" && x !== "");
var named = (v) => Array.isArray(v) ? [...new Set(v.filter((x) => typeof x === "string" && /^[a-z][a-z-]{0,39}$/.test(x)))] : [];
function helloOf(o) {
  if (!count(o, "hello") || !filled(o, "agent") || !str(o, "person") || !names(o["can"]) || !names(o["cannot"]) || !names(o["holds"]))
    return;
  const { can: _can, cannot: _cannot, ...rest } = o;
  const [can, cannot] = [named(o["can"]), named(o["cannot"])];
  return { ...rest, ...can.length ? { can } : {}, ...cannot.length ? { cannot } : {} };
}
function parseFromHost(line) {
  const o = json(line);
  if (!o)
    return;
  if ("hello" in o)
    return helloOf(o);
  if ("re" in o)
    return replyFits(o) ? o : undefined;
  if ("room" in o) {
    const room2 = roomOf(o["room"]);
    return room2 && { room: room2 };
  }
  if ("named" in o)
    return isObject2(o["named"]) && filled(o["named"], "conversation") && filled(o["named"], "name") ? o : undefined;
  if (!filled(o, "conversation") || !count(o, "n") || o["n"] === 0 || !isObject2(o["event"]))
    return;
  if (o["from"] !== undefined && !(count(o, "from") && o["from"] >= 1 && o["from"] <= o["n"]))
    return;
  const e = o["event"];
  if (eventFits(e))
    return o;
  if (filled(e, "kind") && !KNOWN.has(String(e["kind"])))
    return { conversation: String(o["conversation"]), n: o["n"], event: { kind: "passed", was: String(e["kind"]) } };
  return;
}
var isHello = (f) => ("hello" in f);
var isReply = (f) => ("re" in f);
var isEvent = (f) => ("n" in f);
var encode = (f) => JSON.stringify(f);

// packages/host/src/bench.ts
class Failed extends Error {
}
function expect(holds, why) {
  if (!holds)
    throw new Failed(why);
}

class Bench {
  wire;
  waitMs;
  replies = new Map;
  events = new Map;
  hello;
  garbage;
  ended = false;
  waiting = [];
  ids = 0;
  constructor(wire, waitMs) {
    this.wire = wire;
    this.waitMs = waitMs;
    this.read();
  }
  async read() {
    for await (const line of this.wire.lines) {
      const f = parseFromHost(line);
      if (!f)
        this.garbage ??= line;
      else if (isHello(f))
        this.hello ??= f;
      else if (isReply(f))
        this.replies.set(f.re, f);
      else if (isEvent(f))
        this.events.set(f.conversation, [...this.events.get(f.conversation) ?? [], f]);
      this.wake();
    }
    this.ended = true;
    this.wake();
  }
  wake() {
    for (const w of this.waiting.splice(0))
      w();
  }
  async until(what, find) {
    const deadline = Date.now() + this.waitMs;
    for (;; ) {
      if (this.garbage !== undefined)
        throw new Failed(`the host wrote a line that is not a frame of the contract: ${this.garbage.slice(0, 200)}`);
      const found = find();
      if (found !== undefined)
        return found;
      if (this.ended)
        throw new Failed(`the host ended before ${what}`);
      const left = deadline - Date.now();
      if (left <= 0)
        throw new Failed(`no ${what} within ${Math.round(this.waitMs / 1000)} seconds`);
      await new Promise((resolve) => {
        const timer = setTimeout(resolve, left);
        this.waiting.push(() => {
          clearTimeout(timer);
          resolve();
        });
      });
    }
  }
  greeted() {
    return this.until("hello", () => this.hello);
  }
  async ask(c) {
    const id = `cmd_${++this.ids}`;
    this.wire.send(encode({ ...c, id }));
    return this.until(`reply to ${c.do}`, () => this.replies.get(id));
  }
  async raw(line, id) {
    this.wire.send(line);
    return this.until("reply to a frame that is no command", () => this.replies.get(id));
  }
  heard(conversation) {
    return this.events.get(conversation) ?? [];
  }
  event(conversation, kind, fits = () => true, after = 0) {
    return this.until(`${kind} event`, () => {
      const found = this.heard(conversation).find((f) => f.n > after && f.event.kind === kind && fits(f.event));
      return found;
    });
  }
  said(conversation, turn) {
    return this.heard(conversation).flatMap((f) => f.event.kind === "text" && f.event.turn === turn ? [f.event.delta] : []).join("");
  }
  close() {
    return this.wire.close();
  }
}

// packages/host/src/test-agent.ts
var LONG_COUNT = 2000;
var LATER_SECONDS = 3;
var ASKS = {
  reply: (word) => `Reply with exactly this one word and nothing else: ${word}`,
  long: `Write the whole numbers from 1 to ${LONG_COUNT} in order, one on each line, and nothing else.`,
  recall: "What was the one word I first asked you to reply with in this conversation? Reply with exactly that word and nothing else.",
  shell: (word) => `Use your shell tool to run exactly this command, then reply with its output and nothing else: echo ${word}`,
  question: (a, b) => `Use your question tool to ask me which I pick, ${a} or ${b}, then reply with exactly the one I pick and nothing else.`,
  later: (word) => `Use your shell tool with run_in_background set to true to run exactly this command: sleep ${LATER_SECONDS} && echo ${word}
Then reply STARTED and end your turn. When the command finishes, reply with its output and nothing else.`
};

// packages/host/src/suite.ts
var STRANGER = "stranger@example.invalid";

class Run {
  o;
  bench;
  made = 0;
  lacks = [];
  named = [];
  opened = new Set;
  stamp = Date.now().toString(36);
  constructor(o) {
    this.o = o;
  }
  get waitMs() {
    return this.o.waitMs ?? 1e4;
  }
  async reopen() {
    await this.bench?.close();
    this.opened.clear();
    this.bench = new Bench(await this.o.open(), this.waitMs);
    const hello = await this.bench.greeted();
    this.lacks = hello.cannot ?? [];
    this.named = hello.can ?? [];
  }
  can(ability) {
    return this.named.includes(ability);
  }
  cannot(verb) {
    return this.lacks.includes(verb);
  }
  fresh() {
    return `cnv_suite_${this.stamp}_${++this.made}`;
  }
  async start(conversation) {
    const r = await this.bench.ask({ do: "start", conversation, person: this.o.person, name: "Host contract suite" });
    expect(r.ok, `start was refused: ${r.ok ? "" : r.says}`);
    expect(typeof r.session === "string" && r.session !== "", "start answered no session");
    this.opened.add(conversation);
    return r;
  }
  async resume(conversation, session) {
    const r = await this.bench.ask({ do: "resume", conversation, person: this.o.person, name: "Host contract suite", session });
    if (r.ok)
      this.opened.add(conversation);
    return r;
  }
  async send(conversation, words) {
    const turn = `trn_${this.stamp}_${++this.made}`;
    const r = await this.bench.ask({ do: "send", conversation, turn, message: `msg_${turn}`, words });
    expect(r.ok, `send was refused: ${r.ok ? "" : `${r.why}: ${r.says}`}`);
    return turn;
  }
  async ended(conversation, turn) {
    const frame = await this.bench.event(conversation, "turn.ended", (e) => e.turn === turn);
    return { outcome: frame.event.outcome, said: this.bench.said(conversation, turn), frame };
  }
  async turn(conversation, words) {
    const turn = await this.send(conversation, words);
    return { turn, ...await this.ended(conversation, turn) };
  }
  async tidy() {
    for (const conversation of this.opened)
      await this.bench.ask({ do: "stop", conversation }).catch(() => {
        return;
      });
    this.opened.clear();
  }
  closed(conversation) {
    this.opened.delete(conversation);
  }
}
function refused(r, why, what) {
  expect(!r.ok, `${what} was taken, and the contract refuses it as ${why}`);
  expect(r.why === why, `${what} was refused as ${r.why}, and the contract says ${why}`);
}
var CASES = [
  [
    "a host says hello first, with the contract it speaks and the person it runs for",
    async (t) => {
      const hello = await t.bench.greeted();
      expect(hello.hello === HOST_CONTRACT, `the host speaks contract ${hello.hello}, and this suite holds contract ${HOST_CONTRACT}`);
      expect(hello.person === t.o.person, `the host says it runs for ${hello.person}, and it was started for ${t.o.person}`);
    }
  ],
  [
    "start opens a session, and a sent message is answered in a turn",
    async (t) => {
      const c = t.fresh();
      const started = await t.start(c);
      expect(started.at === 0, `a new conversation starts at event 0, and start answered ${started.at}`);
      const { turn, outcome, said } = await t.turn(c, ASKS.reply("PONG"));
      expect(outcome === "done", `the turn ended ${outcome}`);
      expect(said.includes("PONG"), `the turn said "${said}", and it was asked for PONG`);
      const heard = t.bench.heard(c);
      const began = heard.find((f) => f.event.kind === "turn.started" && f.event.turn === turn);
      expect(began !== undefined && began.event.kind === "turn.started" && began.event.message === `msg_${turn}`, "no turn.started named the turn and its message");
      const first = heard.find((f) => f.event.kind === "text");
      expect(first !== undefined && began.n < first.n, "the turn spoke before it started");
      const headed = await t.turn(c, `[Wednesday, December 23, 2026, 9:00 AM CST (America/Chicago)]
[On the page: Shop work]

${ASKS.reply("HEADED")}`);
      expect(headed.said.includes("HEADED"), `a message headed with the day and the page was answered "${headed.said}", and it asked for HEADED`);
    }
  ],
  [
    "events count from 1 by one, in order",
    async (t) => {
      const c = t.fresh();
      await t.start(c);
      await t.turn(c, ASKS.reply("COUNT"));
      const places = t.bench.heard(c).map((f) => f.n);
      expect(places.every((n, i) => n === i + 1), `the events were numbered ${places.join(", ")}`);
    }
  ],
  [
    "start on an open conversation answers the session it has",
    async (t) => {
      const c = t.fresh();
      const first = await t.start(c);
      await t.turn(c, ASKS.reply("ONCE"));
      const again = await t.start(c);
      expect(again.session === first.session, "a second start opened another session");
      expect(again.at === t.bench.heard(c).length, `the second start answered place ${again.at}, and ${t.bench.heard(c).length} events were sent`);
    }
  ],
  [
    "send is refused while a turn runs, interrupt stops the turn, and the session goes on",
    async (t) => {
      const c = t.fresh();
      await t.start(c);
      const long = await t.send(c, ASKS.long);
      await t.bench.event(c, "text", (e) => e.turn === long);
      refused(await t.bench.ask({ do: "send", conversation: c, turn: "trn_second", message: "msg_second", words: ASKS.reply("LATE") }), "busy", "a send while a turn ran");
      const stopped = await t.bench.ask({ do: "interrupt", conversation: c });
      if (t.cannot("interrupt"))
        refused(stopped, "cannot", "an interrupt on a host that said it cannot");
      else
        expect(stopped.ok, "interrupt was refused, and the host never said it cannot");
      const end = await t.ended(c, long);
      const wanted = t.cannot("interrupt") ? "done" : "stopped";
      expect(end.outcome === wanted, `the turn ended ${end.outcome}, and ${wanted} was expected`);
      const after = await t.turn(c, ASKS.reply("AFTER"));
      expect(after.outcome === "done" && after.said.includes("AFTER"), `the turn after ended ${after.outcome} and said "${after.said}"`);
    }
  ],
  [
    "a steer reaches the turn under way as an instruction, and one with no turn running is refused",
    async (t) => {
      const c = t.fresh();
      await t.start(c);
      const long = await t.send(c, ASKS.long);
      await t.bench.event(c, "text", (e) => e.turn === long);
      const steer = { do: "steer", conversation: c, turn: long, message: `msg_steer_${long}`, words: ASKS.reply("PEAR") };
      const r = await t.bench.ask(steer);
      if (t.cannot("steer")) {
        refused(r, "cannot", "a steer on a host that said it cannot");
        await t.bench.ask({ do: "interrupt", conversation: c });
        await t.ended(c, long);
        return;
      }
      expect(r.ok, `the steer was refused: ${r.ok ? "" : `${r.why}: ${r.says}`}`);
      const read = await t.bench.event(c, "steered", (e) => e.message === steer.message);
      expect(read.event.taken, "the agent let the steer go unread while its turn ran");
      const end = await t.ended(c, long);
      expect(end.outcome === "done" && end.said.includes("PEAR"), `the steered turn ended ${end.outcome} and said "${end.said.slice(-200)}"`);
      const began = t.bench.heard(c).filter((f) => f.event.kind === "turn.started").length;
      expect(began === 1, `the steer began ${began - 1} turns of its own, and it joins the turn under way`);
      refused(await t.bench.ask({ ...steer, message: "msg_steer_late" }), "no-turn", "a steer into a turn that ended");
    }
  ],
  [
    "a question waits on the person, and the turn goes on with their answer",
    async (t) => {
      const c = t.fresh();
      await t.start(c);
      const turn = await t.send(c, ASKS.question("FIG", "LIME"));
      if (t.cannot("answer")) {
        await t.ended(c, turn);
        const asked = t.bench.heard(c).some((f) => f.event.kind === "asked");
        expect(!asked, "the host said it cannot answer, and it raised a question no answer can reach");
        return;
      }
      const asked = await t.bench.event(c, "asked", (e) => e.turn === turn);
      const ask = asked.event.ask;
      expect(ask.kind === "question" && ask.questions.length > 0, "the question raised asks nothing");
      if (ask.kind !== "question")
        return;
      const q = ask.questions[0];
      const pick = q.options.find((o) => o.label.toUpperCase().includes("LIME"))?.label ?? "LIME";
      refused(await t.bench.ask({ do: "answer", conversation: c, call: `${asked.event.call}_not`, answer: { answers: { [q.question]: pick } } }), "no-turn", "an answer to a call no question waits on");
      const r = await t.bench.ask({ do: "answer", conversation: c, call: asked.event.call, answer: { answers: { [q.question]: pick } } });
      expect(r.ok, `the answer was refused: ${r.ok ? "" : `${r.why}: ${r.says}`}`);
      const end = await t.ended(c, turn);
      expect(end.outcome === "done" && end.said.toUpperCase().includes("LIME"), `the answered turn ended ${end.outcome} and said "${end.said.slice(-200)}"`);
    }
  ],
  [
    "a host that named grow takes a send whose limits name a bigger budget",
    async (t) => {
      if (!t.can("grow"))
        return;
      const c = t.fresh();
      await t.start(c);
      const turn = `trn_grow_${t.fresh()}`;
      const sent = await t.bench.ask({ do: "send", conversation: c, turn, message: `msg_${turn}`, words: ASKS.reply("FIG"), limits: { usd: 1, steps: 40, more: { usd: 2, steps: 80 } } });
      expect(sent.ok, `a send with a bigger budget was refused: ${sent.ok ? "" : `${sent.why}: ${sent.says}`}`);
      const end = await t.ended(c, turn);
      expect(end.outcome === "done", `the turn with a bigger budget ended ${end.outcome}`);
      expect(!t.bench.heard(c).some((f) => f.event.kind === "turn.grew"), "a turn of one answer said it grew");
    }
  ],
  [
    "a send the host already took begins nothing when it comes again",
    async (t) => {
      const c = t.fresh();
      await t.start(c);
      const first = await t.turn(c, ASKS.reply("ONCE"));
      const again = await t.bench.ask({ do: "send", conversation: c, turn: first.turn, message: `msg_${first.turn}`, words: ASKS.reply("ONCE") });
      expect(again.ok, `the same send, sent again, was refused: ${again.ok ? "" : `${again.why}: ${again.says}`}`);
      const next = await t.turn(c, ASKS.reply("NEXT"));
      expect(next.outcome === "done" && next.said.includes("NEXT"), `the turn after ended ${next.outcome} and said "${next.said}"`);
      const began = t.bench.heard(c).filter((f) => f.event.kind === "turn.started" && f.event.turn === first.turn).length;
      expect(began === 1, `the turn began ${began} times, and it was sent as one turn`);
    }
  ],
  [
    "a turn the agent begins itself is told as a turn of its own",
    async (t) => {
      const c = t.fresh();
      await t.start(c);
      const first = await t.turn(c, ASKS.later("WOKE"));
      expect(first.outcome === "done", `the turn that left work running ended ${first.outcome}`);
      const began = await t.bench.event(c, "turn.started", (e) => e.turn !== first.turn);
      expect(began.event.turn.startsWith(OWN_TURN) && began.event.message === "", `the agent's own turn was named ${began.event.turn} for message "${began.event.message}"`);
      const end = await t.ended(c, began.event.turn);
      expect(end.outcome === "done" && end.said.includes("WOKE"), `the agent's own turn ended ${end.outcome} and said "${end.said}"`);
    }
  ],
  [
    "a tool call is shown as it starts and as it ends",
    async (t) => {
      const c = t.fresh();
      await t.start(c);
      const { turn, outcome, said } = await t.turn(c, ASKS.shell("MARCO"));
      expect(outcome === "done" && said.includes("MARCO"), `the turn ended ${outcome} and said "${said}"`);
      const heard = t.bench.heard(c);
      const began = heard.find((f) => f.event.kind === "tool.started" && f.event.turn === turn);
      expect(began?.event.kind === "tool.started", "the turn ran a shell command and no tool.started said so");
      const call = began.event.call;
      const done = heard.find((f) => f.event.kind === "tool.ended" && f.event.call === call);
      expect(done?.event.kind === "tool.ended" && began.n < done.n, "no tool.ended followed the call that started");
      expect(!done.event.error && done.event.output.includes("MARCO"), `the call answered "${done.event.output}"`);
    }
  ],
  [
    "stream sends again what came after a place",
    async (t) => {
      const c = t.fresh();
      await t.start(c);
      await t.turn(c, ASKS.reply("ECHO"));
      const first = [...t.bench.heard(c)];
      const all = await t.bench.ask({ do: "stream", conversation: c, after: 0 });
      if (t.cannot("stream"))
        return refused(all, "cannot", "a stream on a host that said it cannot");
      expect(all.ok && all.at === first.length, `stream answered place ${all.ok ? all.at : "none"}, and ${first.length} events were sent`);
      const twice = await t.bench.until("the events sent again", () => t.bench.heard(c).length >= first.length * 2 ? t.bench.heard(c) : undefined);
      expect(JSON.stringify(twice.slice(first.length)) === JSON.stringify(first), "the events sent again differ from the first time");
      const none = await t.bench.ask({ do: "stream", conversation: c, after: first.length });
      expect(none.ok && none.gap === undefined, "a stream from the newest place was refused");
    }
  ],
  [
    "stop ends the session, says so, and closes the conversation",
    async (t) => {
      const c = t.fresh();
      await t.start(c);
      await t.turn(c, ASKS.reply("LAST"));
      const stop = await t.bench.ask({ do: "stop", conversation: c });
      t.closed(c);
      expect(stop.ok, "stop was refused");
      const end = t.bench.heard(c).at(-1);
      expect(end?.event.kind === "session.ended" && end.event.why === "stopped", "no session.ended came before the reply to stop");
      refused(await t.bench.ask({ do: "send", conversation: c, turn: "trn_closed", message: "msg_closed", words: "Hello" }), "no-conversation", "a send to a stopped conversation");
    }
  ],
  [
    "resume goes on knowing what was said",
    async (t) => {
      const c = t.fresh();
      const { session } = await t.start(c);
      await t.turn(c, ASKS.reply("FIRST"));
      await t.bench.ask({ do: "stop", conversation: c });
      const back = await t.resume(c, session);
      expect(back.ok, `resume was refused: ${back.ok ? "" : back.says}`);
      expect(back.session === session && back.at === 0, "resume answered another session, or a place past 0");
      const { outcome, said } = await t.turn(c, ASKS.recall);
      expect(outcome === "done" && said.includes("FIRST"), `the resumed session was asked the first word and said "${said}"`);
    }
  ],
  [
    "a session outlives the host's process",
    async (t) => {
      const c = t.fresh();
      const { session } = await t.start(c);
      await t.turn(c, ASKS.reply("KEPT"));
      await t.tidy();
      await t.reopen();
      const back = await t.resume(c, session);
      expect(back.ok, `a new process of the host refused the session: ${back.ok ? "" : back.says}`);
      const { said } = await t.turn(c, ASKS.recall);
      expect(said.includes("KEPT"), `the session was asked the first word in a new process and said "${said}"`);
    }
  ],
  [
    "resume of a session the host does not hold is refused",
    async (t) => refused(await t.resume(t.fresh(), "ses_never_held"), "no-session", "a resume of a session nobody started")
  ],
  [
    "another person's conversation is refused",
    async (t) => {
      const c = t.fresh();
      refused(await t.bench.ask({ do: "start", conversation: c, person: STRANGER, name: "Not this host" }), "not-yours", "a start for another person's conversation");
      refused(await t.bench.ask({ do: "resume", conversation: c, person: STRANGER, name: "Not this host", session: "ses_any" }), "not-yours", "a resume of another person's conversation");
      refused(await t.bench.ask({ do: "send", conversation: c, turn: "trn_stranger", message: "msg_stranger", words: "Hello" }), "no-conversation", "a send to the conversation that was refused");
    }
  ],
  [
    "two conversations run at once and stay apart",
    async (t) => {
      const [a, b] = [t.fresh(), t.fresh()];
      await Promise.all([t.start(a), t.start(b)]);
      const [ta, tb] = [await t.send(a, ASKS.reply("ALPHA")), await t.send(b, ASKS.reply("BETA"))];
      const [ea, eb] = await Promise.all([t.ended(a, ta), t.ended(b, tb)]);
      expect(ea.said.includes("ALPHA") && !ea.said.includes("BETA"), `the first conversation said "${ea.said}"`);
      expect(eb.said.includes("BETA") && !eb.said.includes("ALPHA"), `the second conversation said "${eb.said}"`);
      expect(t.bench.heard(a)[0]?.n === 1 && t.bench.heard(b)[0]?.n === 1, "each conversation counts its own events from 1");
    }
  ],
  [
    "a command with a field the host does not know is taken, as a newer hub sends it",
    async (t) => {
      const c = t.fresh();
      const r = await t.bench.ask({ do: "start", conversation: c, person: t.o.person, name: "Host contract suite", ...{ later: { from: "a newer hub" } } });
      expect(r.ok, `a start with a field this host does not know was refused: ${r.ok ? "" : `${r.why}: ${r.says}`}`);
      const turn = `trn_newer_${t.fresh()}`;
      const sent = await t.bench.ask({ do: "send", conversation: c, turn, message: `msg_${turn}`, words: ASKS.reply("NEWER"), ...{ later: [1, 2] } });
      expect(sent.ok, `a send with a field this host does not know was refused: ${sent.ok ? "" : `${sent.why}: ${sent.says}`}`);
      const { outcome, said } = await t.ended(c, turn);
      expect(outcome === "done" && said.includes("NEWER"), `the turn ended ${outcome} and said "${said}"`);
    }
  ],
  [
    "a host that named files takes a send that names them by their path at the hub",
    async (t) => {
      if (!t.can("files"))
        return;
      const c = t.fresh();
      await t.start(c);
      const turn = `trn_files_${t.fresh()}`;
      const files = [{ name: "notes.txt", type: "text/plain", size: 5, path: `/api/sprout/conversations/${c}/attachments/att_suite` }];
      const sent = await t.bench.ask({ do: "send", conversation: c, turn, message: `msg_${turn}`, words: ASKS.reply("FILED"), files });
      expect(sent.ok, `a send with files was refused: ${sent.ok ? "" : `${sent.why}: ${sent.says}`}`);
      expect((await t.ended(c, turn)).outcome === "done", "the turn with files did not end done");
    }
  ],
  [
    "a host that named switch moves a session to what a send says its turn runs on, and the session keeps what was said",
    async (t) => {
      if (!t.can("switch"))
        return;
      const c = t.fresh();
      await t.start(c);
      const [first, moved] = [`trn_first_${t.fresh()}`, `trn_moved_${t.fresh()}`];
      expect((await t.bench.ask({ do: "send", conversation: c, turn: first, message: `msg_${first}`, words: ASKS.reply("KEPT") })).ok, "a send was refused");
      await t.ended(c, first);
      const sent = await t.bench.ask({ do: "send", conversation: c, turn: moved, message: `msg_${moved}`, words: ASKS.recall, runs: { model: "default", effort: "low" } });
      expect(sent.ok, `a send that says what its turn runs on was refused: ${sent.ok ? "" : `${sent.why}: ${sent.says}`}`);
      const { outcome, said } = await t.ended(c, moved);
      expect(outcome === "done" && said.includes("KEPT"), `the turn that moved ended ${outcome} and said "${said}"`);
    }
  ],
  [
    "a host that named hold says work a turn left goes on, and takes a settle for a conversation that is closed",
    async (t) => {
      if (!t.can("hold"))
        return;
      const c = t.fresh();
      await t.start(c);
      const turn = `trn_hold_${t.fresh()}`;
      const sent = await t.bench.ask({ do: "send", conversation: c, turn, message: `msg_${turn}`, words: ASKS.later("HELD"), hold: true });
      expect(sent.ok, `a send with hold was refused: ${sent.ok ? "" : `${sent.why}: ${sent.says}`}`);
      await t.ended(c, turn);
      const end = t.bench.heard(c).find((f) => f.event.kind === "turn.ended")?.event;
      expect(end?.kind === "turn.ended" && end.running === true, "a turn that left a command running did not say so");
      await t.bench.ask({ do: "stop", conversation: c });
      const settled = await t.bench.ask({ do: "settle", conversation: c });
      expect(settled.ok, `a settle of a closed conversation was refused: ${settled.ok ? "" : `${settled.why}: ${settled.says}`}`);
    }
  ],
  [
    "a host that named names takes a marked start, and a rename of a conversation that is closed",
    async (t) => {
      if (!t.can("names"))
        return;
      const c = t.fresh();
      const started = await t.bench.ask({ do: "start", conversation: c, person: t.o.person, name: "The till", mark: "\uD83C\uDF31" });
      expect(started.ok, `a start with a mark was refused: ${started.ok ? "" : `${started.why}: ${started.says}`}`);
      await t.bench.ask({ do: "stop", conversation: c });
      const renamed = await t.bench.ask({ do: "rename", conversation: c, name: "The counter", mark: "\uD83C\uDF31" });
      expect(renamed.ok, `a rename of a closed conversation was refused: ${renamed.ok ? "" : `${renamed.why}: ${renamed.says}`}`);
    }
  ],
  [
    "a frame that is no command is refused",
    async (t) => {
      refused(await t.bench.raw(JSON.stringify({ do: "dance", id: "bad_verb", conversation: t.fresh() }), "bad_verb"), "bad-frame", "a verb the contract does not have");
      refused(await t.bench.raw(JSON.stringify({ do: "send", id: "bad_send", conversation: t.fresh(), words: "Hello" }), "bad_send"), "bad-frame", "a send that names no turn");
      refused(await t.bench.raw("this line is not a frame", ""), "bad-frame", "a line that is not JSON");
      const bytes = { do: "send", id: "bad_bytes", conversation: t.fresh(), turn: "trn_bytes", message: "msg_bytes", words: "Hello", files: [{ name: "a.png", type: "image/png", size: 3, path: "/a.png", data: "AAAA" }] };
      refused(await t.bench.raw(JSON.stringify(bytes), "bad_bytes"), "bad-frame", "a send that carries a file's bytes");
    }
  ],
  [
    "a conversation that is not open is refused",
    async (t) => {
      const c = t.fresh();
      refused(await t.bench.ask({ do: "send", conversation: c, turn: "trn_none", message: "msg_none", words: "Hello" }), "no-conversation", "a send");
      refused(await t.bench.ask({ do: "interrupt", conversation: c }), "no-conversation", "an interrupt");
      refused(await t.bench.ask({ do: "stream", conversation: c, after: 0 }), "no-conversation", "a stream");
      refused(await t.bench.ask({ do: "stop", conversation: c }), "no-conversation", "a stop");
    }
  ]
];
async function runSuite(o) {
  const t = new Run(o);
  const passed = [];
  const failed = [];
  const log = o.log ?? (() => {
    return;
  });
  await t.reopen();
  try {
    for (const [name, run] of CASES) {
      if (o.only && !name.includes(o.only))
        continue;
      try {
        await run(t);
        passed.push(name);
        log(`pass  ${name}`);
      } catch (err) {
        const why = err instanceof Failed ? err.message : `the suite itself failed: ${err instanceof Error ? err.stack ?? err.message : String(err)}`;
        failed.push({ name, why });
        log(`FAIL  ${name}
      ${why}`);
      }
      await t.tidy().catch(() => t.reopen());
    }
  } finally {
    await t.bench.close();
  }
  return { passed, failed };
}

// packages/host/src/wire.ts
import { spawn } from "node:child_process";

class Lines {
  held = [];
  waiting = [];
  over = false;
  push(line) {
    if (this.over)
      return;
    const next = this.waiting.shift();
    if (next)
      next({ value: line, done: false });
    else
      this.held.push(line);
  }
  end() {
    this.over = true;
    for (const next of this.waiting.splice(0))
      next({ value: undefined, done: true });
  }
  [Symbol.asyncIterator]() {
    return {
      next: () => {
        const line = this.held.shift();
        if (line !== undefined)
          return Promise.resolve({ value: line, done: false });
        if (this.over)
          return Promise.resolve({ value: undefined, done: true });
        return new Promise((resolve) => this.waiting.push(resolve));
      }
    };
  }
}
function splitter(onLine) {
  let rest = "";
  return (chunk) => {
    rest += chunk;
    for (let at = rest.indexOf(`
`);at >= 0; at = rest.indexOf(`
`)) {
      const line = rest.slice(0, at).trim();
      rest = rest.slice(at + 1);
      if (line)
        onLine(line);
    }
  };
}
function commandWire(argv, env = process.env) {
  const [command, ...args] = argv;
  if (!command)
    throw new Error("a host needs a command to run");
  const child = spawn(command, args, { env, stdio: ["pipe", "pipe", "inherit"] });
  const lines = new Lines;
  const exited = new Promise((resolve) => {
    child.once("exit", () => resolve());
    child.once("error", (err) => {
      process.stderr.write(`host: ${command} did not start: ${err.message}
`);
      resolve();
    });
  });
  child.stdout.setEncoding("utf8");
  child.stdout.on("data", splitter((line) => lines.push(line)));
  child.stdout.once("end", () => lines.end());
  child.stdin.on("error", () => {
    return;
  });
  return {
    send: (line) => void child.stdin.write(`${line}
`),
    lines,
    close: async () => {
      child.stdin.end();
      const timer = setTimeout(() => child.kill("SIGKILL"), 1e4);
      await exited;
      clearTimeout(timer);
    }
  };
}

// packages/host/src/check.ts
var CHECK_HELP = `host check --person <address> [--wait <seconds>] [--only <words>] -- <command> [arguments]
                  Hold a host to the host contract (ORC-0077): start <command>, speak the contract on its input and
                  output as the hub would, and say which of the suite's cases passed. --person is who the host was
                  started for. --wait is how long a case waits for a frame (10; a host with a real model needs 120).
                  --only runs the cases whose name holds the words. Exits 1 when a case fails.`;
async function checkCommand(argv, log = console.log) {
  const split = argv.indexOf("--");
  const flags = split < 0 ? argv : argv.slice(0, split);
  const command = split < 0 ? [] : argv.slice(split + 1);
  const flag = (name) => {
    const at = flags.indexOf(name);
    return at >= 0 ? flags[at + 1] : undefined;
  };
  const person = flag("--person");
  const wait = Number(flag("--wait") ?? 10);
  if (!person || command.length === 0 || !Number.isFinite(wait) || wait <= 0) {
    log(CHECK_HELP);
    return 2;
  }
  const only = flag("--only");
  const report = await runSuite({ open: () => commandWire(command), person, waitMs: wait * 1000, only, log });
  const ran = report.passed.length + report.failed.length;
  log(`${report.passed.length} of ${ran} cases passed${only ? ` (${CASES.length - ran} not run)` : ""}.`);
  return report.failed.length || ran === 0 ? 1 : 0;
}

// packages/host/src/check-main.ts
process.exit(await checkCommand(process.argv.slice(2)));
