// Graft's page: its admins' console (GRF-2011). Two views draw from one
// read of the program, /api/floor: the floor (what needs a person, what was
// spent, and each line's runs) and the map (who calls each line, and what
// each line reaches). Anyone else reaches one request by its #<id> link.
(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);
  const SVG = "http://www.w3.org/2000/svg";

  // ---- Telemetry: Grafana Faro, relayed by Graft's own server. ----------
  let faro = null;
  (() => {
    const sdk = window.GrafanaFaroWebSdk;
    const tracing = window.GrafanaFaroWebTracing;
    if (!sdk || typeof sdk.initializeFaro !== "function") return;
    const instrumentations = sdk.getWebInstrumentations({ captureConsole: false });
    if (tracing && tracing.TracingInstrumentation) {
      instrumentations.push(new tracing.TracingInstrumentation({ instrumentationOptions: { fetchInstrumentationOptions: { ignoreUrls: [/\/api\/telemetry/] } } }));
    }
    try {
      faro = sdk.initializeFaro({
        url: "/api/telemetry",
        app: { name: "graft-web", version: "page" },
        ignoreUrls: [/\/api\/telemetry/],
        instrumentations,
        sessionTracking: { enabled: true, persistent: false },
      });
    } catch { faro = null; }
  })();
  // waited reports a person's wait, from what they did until its result
  // is on their screen; what is from the page's fixed list.
  function waited(what, since) {
    if (!faro) return;
    faro.api.pushMeasurement({ type: "wait", values: { wait_ms: Math.round(performance.now() - since) } }, { context: { what } });
  }
  function event(name, attrs = {}) {
    if (faro) faro.api.pushEvent(name, attrs);
  }
  function shown(err) {
    if (faro && err instanceof Error) faro.api.pushError(err);
  }

  // ---- The API. -------------------------------------------------------
  // The front door signs people in. A 401 means the pass expired: reload so
  // the front door signs the person in again, once a minute at most.
  const reloadKey = "graft.reloadedAt";
  function reauthenticate() {
    const last = Number(sessionStorage.getItem(reloadKey) || 0);
    if (Date.now() - last < 60_000) return false;
    sessionStorage.setItem(reloadKey, String(Date.now()));
    location.reload();
    return true;
  }
  class Refused extends Error {
    constructor(status, message) { super(message); this.status = status; }
  }
  async function api(path, init = {}) {
    const headers = init.body instanceof FormData ? { ...(init.headers || {}) } : { "Content-Type": "application/json", ...(init.headers || {}) };
    const res = await fetch(path, { ...init, headers, credentials: "same-origin" });
    if (res.status === 401 && reauthenticate()) return new Promise(() => {});
    if (!res.ok) {
      let msg = `${res.status}`;
      try { msg = (await res.json()).error || msg; } catch { /* not JSON */ }
      throw new Refused(res.status, msg);
    }
    return res.json();
  }

  // ---- Words, times, and money. -----------------------------------------
  function el(tag, cls, content) {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (content !== undefined && content !== null) e.textContent = content;
    return e;
  }
  function svg(tag, attrs = {}, text) {
    const e = document.createElementNS(SVG, tag);
    for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
    if (text !== undefined) e.textContent = text;
    return e;
  }
  function link(label, href) {
    const a = el("a", "", label);
    a.href = href;
    a.target = "_blank";
    a.rel = "noopener";
    return a;
  }
  function button(label, cls, onclick) {
    const b = el("button", cls, label);
    b.type = "button";
    b.addEventListener("click", onclick);
    return b;
  }
  function facts(pairs) {
    const dl = el("dl", "facts");
    for (const [k, v] of pairs) {
      if (v === undefined || v === null || v === "") continue;
      const dd = el("dd");
      if (v instanceof Node) dd.append(v); else dd.textContent = String(v);
      dl.append(el("dt", "", k), dd);
    }
    return dl;
  }
  const plural = (n, one, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;
  const usd = (n) => (n > 0 && n < 0.1 ? `$${n.toFixed(3)}` : `$${(n || 0).toFixed(2)}`);
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  const stamp = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit", timeZoneName: "short" });
  const dayName = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" });
  const dayKey = new Intl.DateTimeFormat("en-CA", { timeZone: zone, year: "numeric", month: "2-digit", day: "2-digit" });
  const when = (iso) => (iso ? stamp.format(new Date(iso)) : "");
  function ago(iso) {
    const s = (Date.now() - new Date(iso).getTime()) / 1000;
    if (s < 90) return "just now";
    if (s < 5400) return `${Math.round(s / 60)} minutes ago`;
    if (s < 129600) return `${Math.round(s / 3600)} hours ago`;
    return `${Math.round(s / 86400)} days ago`;
  }
  function dur(ms) {
    const s = Math.max(0, ms) / 1000;
    if (s < 90) return `${Math.round(s)}s`;
    if (s < 5400) return `${Math.round(s / 60)}m`;
    return `${(s / 3600).toFixed(1)}h`;
  }
  const per = (hours) => (hours >= 24 ? plural(Math.round(hours / 24), "day") : plural(Math.round(hours), "hour"));
  const grant = (g) => `${g.path || g.field}: ${(g.values || []).join(", ")}`;
  const grants = (gs) => ((gs || []).length ? gs.map(grant).join("; ") : "");

  const stateLabel = {
    received: "received", screening: "sorting", checking: "checking for an outage",
    investigating: "investigating", planning: "planning", building: "building",
    landing: "landing", watching: "watching the pipeline", working: "working", holding: "holding on an incident",
    awaiting_plan: "plan waits for a decision", awaiting_review: "waits for review", stalled: "stalled; waits for a retry",
    awaiting_acceptance: "waits for its person to accept", queued: "waits its turn",
    answered: "answered", filed: "filed", waiting: "needs a person", released: "released",
    declined: "declined", quarantined: "held a secret", failed: "failed", accepted: "accepted", done: "done",
  };
  const WAITS = ["awaiting_plan", "awaiting_review", "awaiting_acceptance", "stalled", "waiting", "holding"];
  function outcome(state) {
    if (["released", "done", "accepted", "answered"].includes(state)) return "ok";
    if (["failed", "quarantined"].includes(state)) return "bad";
    if (WAITS.includes(state)) return "wait";
    if (["declined", "filed"].includes(state)) return "quiet";
    return "busy";
  }
  function stateTag(state) { return el("span", `state ${outcome(state)}`, stateLabel[state] || state); }

  // ---- What the page remembers. -----------------------------------------
  const saved = {
    get view() { return localStorage.getItem("graft.view") === "map" ? "map" : "floor"; },
    set view(v) { localStorage.setItem("graft.view", v); },
    get days() { const d = Number(localStorage.getItem("graft.days")); return [7, 30, 90].includes(d) ? d : 30; },
    set days(v) { localStorage.setItem("graft.days", String(v)); },
    get theme() { const t = localStorage.getItem("graft.theme"); return t === "light" || t === "dark" ? t : "auto"; },
    set theme(v) { if (v === "auto") localStorage.removeItem("graft.theme"); else localStorage.setItem("graft.theme", v); },
  };
  function applyTheme() {
    const t = saved.theme;
    if (t === "auto") delete document.documentElement.dataset.theme; else document.documentElement.dataset.theme = t;
    const b = $("theme");
    b.textContent = { auto: "Auto", light: "Light", dark: "Dark" }[t];
    b.setAttribute("aria-label", `Theme: ${t}. Change it`);
  }
  applyTheme();
  $("theme").addEventListener("click", () => {
    saved.theme = { auto: "light", light: "dark", dark: "auto" }[saved.theme];
    applyTheme();
    if (floor) renderFloor();
  });

  let me = null;
  let floor = null;
  let view = saved.view;
  const status = (text) => { $("status").textContent = text || ""; };

  // ---- The sheet: one run, one line, the program file, or a map node. ----
  const sheet = $("sheet");
  const scrim = $("scrim");
  let sheetOf = null; // what the sheet shows: {kind, key}
  let lastFocus = null;
  function openSheet(of, nodes) {
    const same = sheetOf && sheetOf.kind === of.kind && sheetOf.key === of.key && !sheet.hidden;
    if (!sheetOf) lastFocus = document.activeElement;
    sheetOf = of;
    const top = sheet.scrollTop;
    const close = button("Close", "close", closeSheet);
    const bar = el("div", "sheetbar");
    bar.append(close);
    sheet.replaceChildren(bar, ...nodes);
    sheet.hidden = false;
    // Beside the map the sheet leaves the map live, so a reader picks the
    // next node while it is open.
    const beside = view === "map" && !!floor && window.innerWidth > 760;
    sheet.classList.toggle("beside", beside);
    sheet.setAttribute("aria-modal", String(!beside));
    scrim.hidden = beside;
    document.body.classList.toggle("beside", beside);
    // The same sheet drawn again stays where its reader left it.
    if (same) { sheet.scrollTop = top; return; }
    sheet.scrollTop = 0;
    close.focus({ preventScroll: true });
  }
  function closeSheet() {
    sheet.hidden = true;
    document.body.classList.remove("beside");
    scrim.hidden = true;
    sheetOf = null;
    if (location.hash) history.replaceState(null, "", location.pathname + location.search);
    if (lastFocus && document.contains(lastFocus)) lastFocus.focus({ preventScroll: true });
    if (view === "map" && floor) { picked = ""; drawMap(); fit(); }
  }
  scrim.addEventListener("click", closeSheet);
  document.addEventListener("keydown", (e) => { if (e.key === "Escape" && !sheet.hidden) closeSheet(); });

  // ---- One run: its waterfall, its plan, and what a person may do. -------
  const runKind = {
    investigate: (r) => `Round ${r.round}: the investigation`,
    revise: (r) => `Round ${r.round}: a revision`,
    build: (r) => (r.round ? `The build of round ${r.round}` : "The build, unasked"),
    land: () => "Landing",
    release: () => "The release",
  };
  const runName = (r) => `${(runKind[r.kind] || (() => r.kind))(r)}${r.attempt > 1 ? `, attempt ${r.attempt}` : ""}`;
  const stageName = { screen: "The screen", investigate: "Investigation", revise: "Revision", build: "Build", prove: "Proof", work: "The work" };

  // waterfall lays out each run of a request, and each agent prompt in it,
  // on one clock: a prompt that spent past its run's budget is red.
  function waterfall(full) {
    const runs = ((full.detail && full.detail.runs) || []).slice();
    const prompts = ((full.spend && full.spend.agentRuns) || []).map((a) => {
      const end = new Date(a.at).getTime();
      return { ...a, end, start: end - (a.durationMs || 0) };
    });
    if (!runs.length && !prompts.length) return [el("p", "muted", "No agent has run for it yet.")];
    const now = Date.now();
    let t0 = new Date(full.createdAt).getTime();
    let t1 = full.ended ? new Date(full.updatedAt).getTime() : now;
    for (const r of runs) {
      if (r.started) t0 = Math.min(t0, new Date(r.started).getTime());
      t1 = Math.max(t1, r.ended ? new Date(r.ended).getTime() : (r.started ? now : t1));
    }
    for (const p of prompts) { t0 = Math.min(t0, p.start); t1 = Math.max(t1, p.end); }
    const span = Math.max(1, t1 - t0);
    const bar = (a, b, cls) => {
      const s = el("div", "span");
      const i = el("i", cls);
      i.style.left = `${((a - t0) / span) * 100}%`;
      i.style.width = `${Math.max(0.4, ((b - a) / span) * 100)}%`;
      s.append(i);
      return s;
    };
    const box = el("div", "water");
    const axis = el("div", "waxis");
    const ticks = el("div");
    ticks.append(el("span", "", when(new Date(t0).toISOString())), el("span", "", `${dur(span)}${full.ended ? "" : " to now"}`));
    axis.append(el("span"), ticks, el("span", "", "spent"));
    box.append(axis);
    const byRun = new Map();
    for (const p of prompts) {
      const k = p.run || 0;
      if (!byRun.has(k)) byRun.set(k, []);
      byRun.get(k).push(p);
    }
    const row = (cls, what, span, cost, costCls) => {
      const r = el("div", `wrow ${cls}`);
      r.append(el("div", "what", what), span, el("div", `cost ${costCls || ""}`, cost));
      return r;
    };
    const promptRows = (list, budget) => list.map((p) => {
      const over = budget > 0 && p.costUsd > budget;
      const name = `${stageName[p.stage] || p.stage}${p.try ? `, try ${p.try}` : ""}${p.windDown ? ", wind-down" : ""}`;
      const cost = p.cost === "unknown" ? "not reported" : over ? `${usd(p.costUsd)} of ${usd(budget)}` : usd(p.costUsd);
      const r = row("prompt", name, bar(p.start, p.end, over ? "over" : p.outcome === "failed" || p.outcome === "timeout" ? "failed" : ""), cost, over ? "over" : "");
      r.title = `${p.model || "model not named"} · ${dur(p.durationMs || 0)} · ${p.turns || 0} turns · ${p.outcome}${over ? ` · past its ${usd(budget)} budget` : ""}`;
      return r;
    });
    const blocks = [];
    for (const r of runs) {
      const mine = byRun.get(r.n) || [];
      byRun.delete(r.n);
      const s = r.started ? new Date(r.started).getTime() : Math.min(t1, ...mine.map((p) => p.start));
      const e = r.ended ? new Date(r.ended).getTime() : now;
      const spent = mine.reduce((a, p) => a + (p.costUsd || 0), 0);
      const what = el("div", "what");
      if (r.url) what.append(link(runName(r), r.url)); else what.textContent = runName(r);
      const stage = row("stage", "", bar(s, e, r.outcome === "failed" ? "failed" : r.ended ? "" : "open"), usd(spent));
      stage.firstChild.replaceWith(what);
      if (r.budget) stage.title = `${usd(r.budget)} a prompt`;
      blocks.push({ start: s, rows: [stage, ...promptRows(mine, r.budget || 0)] });
    }
    for (const [, list] of byRun) {
      const s = Math.min(...list.map((p) => p.start));
      const e = Math.max(...list.map((p) => p.end));
      const stages = [...new Set(list.map((p) => stageName[p.stage] || p.stage))];
      blocks.push({ start: s, rows: [row("stage", stages.join(", "), bar(s, e, ""), usd(list.reduce((a, p) => a + (p.costUsd || 0), 0))), ...promptRows(list, 0)] });
    }
    blocks.sort((a, b) => a.start - b.start);
    for (const b of blocks) box.append(...b.rows);
    return [box];
  }

  function bullets(items, line) {
    const ul = el("ul");
    for (const it of items || []) ul.append(el("li", "", line(it)));
    return ul;
  }
  const checked = { true: "True", false: "Not so", partly: "Partly", unknown: "Could not check" };
  const decided = { approve: "Approve", approve_with_changes: "Approve with changes", decline: "Decline" };

  // brief is a plan's brief, as its approvers read it.
  function brief(b, round, thread) {
    const parts = [el("h4", "", `The plan, round ${round}`)];
    const answered = (thread || []).filter((n) => n.answered === round && !n.replied);
    if (round > 1 && (answered.length || (b.changed || []).length)) {
      parts.push(el("h5", "", `What changed since round ${round - 1}`));
      for (const n of answered) {
        const q = el("blockquote", "", n.text);
        q.append(el("cite", "", `${n.by}, ${n.from === "hub" ? "sending the plan back" : "on the ticket"}`));
        parts.push(q);
      }
      parts.push(bullets(b.changed, (c) => c));
    }
    parts.push(el("h5", "", "What was asked"), el("p", "", b.asked));
    parts.push(el("h5", "", "What it will do"), el("p", "", b.will_do));
    parts.push(el("h5", "", "What it will not do, and why"));
    parts.push((b.will_not || []).length ? bullets(b.will_not, (w) => `${w.what} ${w.why}`) : el("p", "muted", "Nothing asked for is left out."));
    parts.push(el("h5", "", "Judgment calls"));
    parts.push((b.judgment_calls || []).length ? bullets(b.judgment_calls, (c) => `${c.question} Recommended: ${c.recommendation}`) : el("p", "muted", "None."));
    parts.push(el("h5", "", "What it checked"));
    parts.push((b.checked || []).length ? bullets(b.checked, (c) => `${c.claim} ${checked[c.found] || c.found}. ${c.detail}${(c.evidence || []).length ? ` (evidence ${c.evidence.join(", ")})` : ""}`) : el("p", "muted", "The request states nothing that needed checking."));
    parts.push(el("h5", "", "Fit and risk"), el("p", "", b.fit), el("p", "", b.risk));
    const rec = b.recommendation || {};
    parts.push(el("h5", "", "Recommendation"), el("p", "", `${decided[rec.decision] || rec.decision || ""}. ${rec.why || ""}`));
    return parts;
  }
  function buildPlan(b) {
    const fold = el("details");
    fold.append(el("summary", "", `The build plan (${b.kind || "change"})`), el("p", "", b.understood));
    const steps = el("ol");
    for (const s of b.steps || []) steps.append(el("li", "", s));
    fold.append(steps, el("h5", "", "Done when"), bullets(b.acceptance, (a) => a), el("p", "muted", `Tests that fail first: ${b.tests || "none named"}`));
    if ((b.constraints || []).length) fold.append(el("h5", "", "Constraints"), bullets(b.constraints, (c) => c));
    fold.append(el("h5", "", "Files it changes"), bullets(b.changes, (c) => `${c.path}: ${c.what}`));
    return fold;
  }

  function retryPart(full, again) {
    const s = full.retry;
    const what = full.state === "awaiting_plan" ? `Round ${s.round + 1} of the plan could not be written`
      : s.expired ? `Ended: nobody answered after it stopped while ${s.stage}` : `Stopped while ${s.stage}`;
    const p = el("p", "error", `${what}: ${s.cause}.`);
    if (s.ask) {
      p.append(" Its agent asks to try again: ", s.ask.next, " ");
      if (s.ask.url) p.append(link("Decide it in the hub", s.ask.url));
    }
    const out = [p];
    if (full.mayRetry) {
      const row = el("div", "actions");
      const b = button("Retry", "btn primary", async () => {
        b.disabled = true;
        const t = performance.now();
        try { await api(`/api/requests/${full.id}/retry`, { method: "POST" }); event("run.retry"); await again(); waited("retry", t); }
        catch (e) { shown(e); row.append(el("span", "error", e.message)); b.disabled = false; }
      });
      row.append(b);
      out.push(row);
    }
    return out;
  }
  function withdrawPart(full, again) {
    const row = el("div", "actions");
    const b = button("Withdraw", "btn danger", async () => {
      if (!window.confirm("Withdraw this request? It ends, and nothing more is done with it.")) return;
      b.disabled = true;
      try { await api(`/api/requests/${full.id}/withdraw`, { method: "POST" }); event("run.withdraw"); await again(); }
      catch (e) { shown(e); row.append(el("span", "error", e.message)); b.disabled = false; }
    });
    row.append(el("span", "muted", "It may be withdrawn: it ends, and nothing more is done with it."), b);
    return row;
  }
  function planWords(r) {
    const p = r.plan;
    if (!p) return "";
    if (r.state === "awaiting_plan" && !p.decision) return `Plan ${p.round} waits for a decision.`;
    if (!p.decision) return "";
    const verb = { approved: "approved", declined: "declined", returned: "sent back" }[p.decision] || p.decision;
    return `Plan ${p.round} ${verb} by ${p.decidedBy}${p.decidedAt ? `, ${when(p.decidedAt)}` : ""}${p.note ? `: ${p.note}` : "."}`;
  }

  // runParts is everything the reader may see of one request.
  function runParts(full, again, convo) {
    const card = runCard(full.id);
    const title = full.title || (card && card.title) || full.text.split("\n")[0].slice(0, 120) || full.id;
    const where = full.repo || (card && lineOfCard(card)) || "";
    const h = el("h3", "", title);
    h.id = "sheet-title";
    const lead = el("p", "lead");
    lead.append(stateTag(full.state), ` · ${where ? `${where} · ` : ""}${when(full.createdAt)}`);
    const parts = [h, lead];
    const job = card && card.job;
    parts.push(facts([
      ["Request", el("span", "mono", full.id)],
      ["From", full.app === "graft" ? "this page" : full.app],
      ["Lane", full.lane],
      ["Job", job ? `${job.mode === "personal" ? "a person's" : "a workspace's"} install ${job.install}${job.workspace ? ` in ${job.workspace}` : ""}` : ""],
      ["Handed", card && card.handed ? `an item of ${card.handed}` : ""],
      ["Last moved", `${when(full.updatedAt)} (${ago(full.updatedAt)})`],
    ]));
    const links = el("div", "links");
    if (full.ticket && full.ticket.url) links.append(link(full.ticket.item ? `Ticket ${full.ticket.item}` : `Issue #${full.ticket.number}`, full.ticket.url));
    if (full.incident && full.incident.url) links.append(link("Incident", full.incident.url));
    if (full.plan && full.plan.url) links.append(link(full.state === "awaiting_plan" ? "Decide the plan in the hub" : "The plan in the hub", full.plan.url));
    const d = full.detail;
    if (d && d.pr) links.append(link("Pull request", d.pr.url));
    if (d) links.append(link("Evidence", `/api/requests/${full.id}/evidence`), link("Steps", `/api/requests/${full.id}/events`), link("Log", `/api/requests/${full.id}/log`));
    if (links.childElementCount) parts.push(links);
    if (convo) parts.push(...convoPart(full, convo, again));
    if (full.retry) parts.push(...retryPart(full, again));
    if (full.mayWithdraw) parts.push(withdrawPart(full, again));
    if (d && d.held) parts.push(el("p", "muted", `Holding: ${d.held}.`));
    if (d && d.error) parts.push(el("p", "error", d.error));
    const said = planWords(full);
    if (said) parts.push(el("p", "", said));

    parts.push(el("h4", "", "What was asked"), el("blockquote", "", full.text));
    if (full.answer) parts.push(el("h4", "", "The answer"), el("blockquote", "", full.answer));
    if ((full.attachments || []).length) {
      const ul = el("ul");
      for (const f of full.attachments) {
        const li = el("li");
        li.append(link(f.name, `/api/requests/${full.id}/attachments/${f.id}`));
        if (f.from === "approver") li.append(` (from ${f.by}, round ${f.round})`);
        ul.append(li);
      }
      parts.push(el("h4", "", "Files"), ul);
    }
    if (full.spend) {
      const sp = full.spend;
      parts.push(el("h4", "", `Runs and spend: ${usd(sp.totalUsd)} over ${plural(sp.runs, "agent prompt")}`));
      if (sp.unknown) parts.push(el("p", "muted", `${plural(sp.unknown, "prompt")} reported no cost, and count as nothing.`));
      parts.push(...waterfall(full));
    }
    if (d && d.plan && d.plan.brief && d.plan.brief.asked) parts.push(...brief(d.plan.brief, d.planRound || 1, d.thread));
    if (d && d.plan) parts.push(buildPlan(d.plan.build || {}));
    if (d && (d.thread || []).length) {
      const fold = el("details");
      fold.append(el("summary", "", `What the approvers said (${d.thread.length})`));
      fold.append(bullets(d.thread, (n) => `Round ${n.round}, ${n.by}, ${n.from === "hub" ? "sending the plan back" : "on the ticket"}: ${n.text}${n.replied ? " (answered on the ticket)" : n.answered ? ` (answered by round ${n.answered})` : ""}`));
      parts.push(fold);
    }
    for (const was of ((d && d.earlier) || []).slice().reverse()) {
      const fold = el("details");
      fold.append(el("summary", "", `Round ${was.n}, as it was`));
      if (was.plan.brief && was.plan.brief.asked) fold.append(...brief(was.plan.brief, was.n, d.thread));
      fold.append(buildPlan(was.plan.build || {}));
      parts.push(fold);
    }
    if (d && d.verdict) {
      parts.push(el("h4", "", `Verdict: ${d.verdict.verdict}`), el("p", "", d.verdict.summary));
      parts.push(bullets(d.verdict.facts, (f) => `${f.text} (evidence ${(f.evidence || []).join(", ")})`));
    }
    if (d && d.smallWhy) parts.push(el("p", "muted", `Not a small fix: ${d.smallWhy}.`));
    return parts;
  }

  // ---- A run's whole conversation, live and after (GRF-6011). -----------
  const convos = new Map();
  async function readConvo(id) {
    let c = convos.get(id);
    if (!c) { c = { events: [], after: 0, working: null, open: false, scroll: null }; convos.set(id, c); }
    for (let i = 0; i < 20; i++) {
      const page = await api(`/api/requests/${encodeURIComponent(id)}/conversation?after=${c.after}`);
      c.events.push(...page.events);
      if (page.events.length) c.after = page.events[page.events.length - 1].id;
      c.working = page.working || null;
      if (!page.more) break;
    }
    return c;
  }
  const clipped = (s, n) => (s.length > n ? `${s.slice(0, n)}…` : s);
  const asText = (v) => (typeof v === "string" ? v : JSON.stringify(v, null, 2));
  function blocks(content) {
    if (typeof content === "string") return [{ type: "text", text: content }];
    return Array.isArray(content) ? content : [];
  }
  // whole is a block's text, folded when it is long.
  function whole(lead, text, cls) {
    const t = text || "";
    if (t.length <= 400) return el("div", `turn ${cls}`, `${lead}${t}`);
    const fold = el("details", `turn ${cls}`);
    fold.append(el("summary", "", `${lead}${clipped(t.replace(/\s+/g, " "), 200)}`), el("pre", "", t));
    return fold;
  }
  function turnsOf(e) {
    const ev = e.event || {};
    const sub = ev.parent_tool_use_id ? "subagent " : "";
    const out = [];
    switch (ev.type) {
      case "system":
        if (ev.subtype === "init") out.push(el("div", "turn sys", `Session started${ev.model ? ` on ${ev.model}` : ""}.`));
        break;
      case "assistant":
        for (const b of blocks(ev.message && ev.message.content)) {
          if (b.type === "text" && b.text) out.push(whole(sub ? "Subagent: " : "Agent: ", b.text, sub ? "sub" : "agent"));
          if (b.type === "tool_use") out.push(whole(`${sub ? "Subagent calls" : "Calls"} ${b.name}: `, asText(b.input), "call"));
        }
        break;
      case "user":
        for (const b of blocks(ev.message && ev.message.content)) {
          if (b.type === "tool_result") out.push(whole(b.is_error ? "Tool error: " : "Result: ", blocks(b.content).map((x) => x.text || asText(x)).join("\n"), b.is_error ? "err" : "result"));
          else if (b.type === "text" && b.text) out.push(whole("Prompt: ", b.text, "prompt"));
        }
        break;
      case "result": {
        const use = Object.entries(ev.model_usage_since_last_result || {}).map(([m, u]) => `${m.replace(/^claude-/, "")} ${u.inputTokens || 0} in, ${u.outputTokens || 0} out, ${u.cacheReadInputTokens || 0} cached`).join("; ");
        out.push(el("div", `turn ${ev.is_error ? "err" : "sys"}`, `Turn ended (${ev.subtype || "done"}${ev.num_turns ? `, ${plural(ev.num_turns, "turn")}` : ""})${use ? `: ${use}` : ""}.`));
        break;
      }
    }
    for (const t of out) t.title = `${when(e.at)} · ${e.session}`;
    return out;
  }
  function workingPart(full, w, again) {
    const box = el("div", w.quiet ? "working quiet" : "working");
    const gb = (b) => `${(b / 1073741824).toFixed(1)} GB`;
    box.append(el("strong", "", w.quiet ? `Quiet since ${when(w.quiet)}` : "An agent works on it now"));
    box.append(facts([
      ["Began", `${when(w.began)} (${ago(w.began)})`],
      ["Last event", w.last ? `${when(w.last)} (${ago(w.last)})` : "none yet"],
      ["Waits on", w.waiting || ""],
      ["CPU", w.cpuMillicores ? `${(w.cpuMillicores / 1000).toFixed(2)} cores` : ""],
      ["Memory", w.memoryBytes ? gb(w.memoryBytes) : ""],
      ["Time limit", w.until ? `ends ${when(w.until)}` : ""],
    ]));
    const row = el("div", "actions");
    const more = button("More time", "btn", async () => {
      const m = window.prompt("How many more minutes?", "30");
      if (!m) return;
      more.disabled = true;
      try { await api(`/api/requests/${full.id}/run/extend`, { method: "POST", body: JSON.stringify({ minutes: Number(m) }) }); event("run.extend"); await again(); }
      catch (e) { shown(e); row.append(el("span", "error", e.message)); more.disabled = false; }
    });
    const stop = button("Stop this run", "btn danger", async () => {
      const why = window.prompt("Why does this run stop?");
      if (!why) return;
      stop.disabled = true;
      try { await api(`/api/requests/${full.id}/run/stop`, { method: "POST", body: JSON.stringify({ reason: why }) }); event("run.stop"); await again(); }
      catch (e) { shown(e); row.append(el("span", "error", e.message)); stop.disabled = false; }
    });
    row.append(more, stop);
    box.append(row);
    return box;
  }
  function convoPart(full, c, again) {
    const out = [];
    if (c.working) out.push(workingPart(full, c.working, again));
    if (!c.events.length) return out;
    const fold = el("details", "convo");
    fold.open = c.open;
    fold.addEventListener("toggle", () => { c.open = fold.open; });
    fold.append(el("summary", "", `The agents' conversation (${plural(c.events.length, "event")})`));
    const list = el("div", "turns");
    for (const e of c.events) list.append(...turnsOf(e));
    // A reader at the bottom follows it live; one who scrolled up stays.
    list.addEventListener("scroll", () => { c.scroll = list.scrollTop + list.clientHeight >= list.scrollHeight - 8 ? null : list.scrollTop; });
    requestAnimationFrame(() => { list.scrollTop = c.scroll === null ? list.scrollHeight : c.scroll; });
    fold.append(list);
    out.push(fold);
    return out;
  }

  let runTimer = 0;
  async function openRun(id, how = "sheet") {
    clearTimeout(runTimer);
    const t = performance.now();
    const show = async () => {
      let full;
      try { full = await api(`/api/requests/${encodeURIComponent(id)}`); }
      catch (e) {
        shown(e);
        const msg = e.status === 404 ? `There is no request ${id} that you may read.` : e.message;
        if (how === "sheet") openSheet({ kind: "run", key: id }, [Object.assign(el("h3", "", "Request"), { id: "sheet-title" }), el("p", "error", msg)]);
        else $("own").replaceChildren(el("p", "error", msg));
        return;
      }
      const convo = await readConvo(id).catch(() => null);
      const parts = runParts(full, show, convo);
      if (how === "sheet") openSheet({ kind: "run", key: id }, parts);
      else $("own").replaceChildren(...parts);
      if (!full.ended) runTimer = setTimeout(() => {
        if (how !== "sheet" || (sheetOf && sheetOf.key === id)) show();
      }, 5000);
    };
    if (how === "sheet" && location.hash.slice(1) !== id) history.replaceState(null, "", `#${id}`);
    await show();
    waited("run", t);
    event("sheet.open", { kind: "run" });
  }

  // ---- The floor's read, by line. ---------------------------------------
  function runCard(id) {
    if (!floor) return null;
    for (const l of floor.lines) {
      const c = l.runs.find((r) => r.id === id);
      if (c) return { ...c, line: l };
    }
    return null;
  }
  const lineOfCard = (c) => (c.line ? c.line.name : "");
  const lineTitle = (l) => (l.template ? `${l.name} v${l.template.version}` : l.name);
  const gone = (l) => !l.repository && !l.template;
  function lineSub(l) {
    if (l.kind === "repository") return gone(l) ? "change requests · not in the program file" : `change requests · ${floor.program.lanes.map((x) => x.id).join(", ")}`;
    if (!l.template) return "agent template · not in the program file";
    const t = l.template;
    const runs = { item: "handed items", workspace: "workspace job", personal: "personal job", live: "live tools" }[t.runs] || t.runs;
    return `${runs}${t.model ? ` · ${t.model.replace(/^claude-/, "")}` : ""}`;
  }

  // attention is what about a line needs a person.
  function attention(l) {
    const out = [];
    if (l.repository && l.repository.stopped) out.push({ cls: "bad", why: "Shipping stopped", what: l.repository.reason || "No reason given.", at: l.repository.at });
    const t = l.template;
    if (t && t.tests.state === "failed") out.push({ cls: "bad", why: "Its tests fail", what: (t.tests.failed || []).join("; ") || "A test task failed.", at: t.tests.at });
    if (t && t.tests.asked && t.tests.asked.error) out.push({ cls: "bad", why: "Its tests could not run", what: t.tests.asked.error, at: t.tests.asked.at });
    if (t && t.tests.state === "untested" && t.tests.unstarted) out.push({ cls: "bad", why: "Its tests could not start", what: t.tests.unstarted, at: null });
    else if (t && t.tests.state === "untested" && t.runs !== "live") out.push({ cls: "wait", why: "Not tested yet", what: "It serves only its first group until its tests pass.", at: null });
    if (gone(l) && l.count) out.push({ cls: "wait", why: "Not in the program file", what: `${plural(l.count, "run")} in the window, on a line the program file no longer names.`, at: null });
    return out;
  }

  function bench() {
    const rows = [];
    const since = new Date(floor.since).getTime();
    for (const l of floor.lines) {
      for (const a of attention(l)) rows.push({ ...a, title: lineTitle(l), sub: lineSub(l), open: () => openLine(l.key) });
      for (const r of l.runs) {
        const o = outcome(r.state);
        const sub = `${lineTitle(l)} · ${stateLabel[r.state] || r.state}${r.usd ? ` · ${usd(r.usd)}` : ""}`;
        if (!r.ended && o === "wait") rows.push({ cls: "wait", why: stateLabel[r.state] ? stateLabel[r.state][0].toUpperCase() + stateLabel[r.state].slice(1) : r.state, title: r.title, sub, at: r.updatedAt, open: () => openRun(r.id) });
        else if (o === "bad" && new Date(r.createdAt).getTime() >= since) rows.push({ cls: "bad", why: r.state === "quarantined" ? "Held a secret" : "Failed", title: r.title, sub, at: r.updatedAt, open: () => openRun(r.id) });
        if (r.overrun) rows.push({ cls: "bad", why: "Spent past its budget", title: r.title, sub: `${lineTitle(l)} · ${usd(r.usd)} over ${plural(r.prompts, "prompt")}`, at: r.updatedAt, open: () => openRun(r.id) });
      }
    }
    // Apps that send requests but the program file no longer names.
    const intake = new Set(floor.program.intake.map((i) => i.app));
    const strangers = new Map();
    for (const l of floor.lines) {
      if (l.kind !== "repository") continue;
      for (const r of l.runs) if (r.app && r.app !== "graft" && !intake.has(r.app)) strangers.set(r.app, (strangers.get(r.app) || 0) + 1);
    }
    for (const [app, n] of strangers) rows.push({ cls: "wait", why: "App not in the program file", title: app, sub: `${plural(n, "request")} in the window`, at: null, open: () => { setView("map"); pick(`app:${app}`); } });
    const rank = { bad: 0, wait: 1 };
    rows.sort((a, b) => rank[a.cls] - rank[b.cls] || (new Date(b.at || 0) - new Date(a.at || 0)));
    const box = $("bench");
    if (!rows.length) {
      box.replaceChildren(el("div", "bench calm", `Nothing needs a person. Nothing failed in ${plural(floor.days, "day")}.`));
      return;
    }
    const wrap = el("div", "bench");
    const ul = el("ul");
    const item = (r) => {
      const li = el("li");
      const b = el("button", "row");
      b.type = "button";
      const what = el("span", "what", r.title);
      what.append(el("small", "", r.sub));
      if (r.what) what.append(el("small", "", r.what));
      b.append(el("span", `why ${r.cls}`, r.why), what, el("span", "when", r.at ? ago(r.at) : ""));
      b.addEventListener("click", r.open);
      li.append(b);
      return li;
    };
    const first = 8;
    for (const r of rows.slice(0, first)) ul.append(item(r));
    wrap.append(ul);
    if (rows.length > first) {
      const more = el("details");
      more.append(el("summary", "", `${rows.length - first} more`));
      const rest = el("ul");
      for (const r of rows.slice(first)) rest.append(item(r));
      more.append(rest);
      wrap.append(more);
    }
    box.replaceChildren(wrap);
  }

  // ---- The ledger: one sentence, and the spend of each day. --------------
  const SERIES = ["--s1", "--s2", "--s3", "--s4", "--s5"];
  function cssVar(name) { return getComputedStyle(document.documentElement).getPropertyValue(name).trim(); }
  function dayKeys() {
    const keys = [];
    const start = new Date(floor.since).getTime();
    for (let t = start; t <= Date.now() + 3600e3; t += 6 * 3600e3) {
      const k = dayKey.format(new Date(t));
      if (keys[keys.length - 1] !== k) keys.push(k);
    }
    const today = dayKey.format(new Date());
    if (keys[keys.length - 1] !== today) keys.push(today);
    return keys;
  }
  function ledger() {
    const names = new Map(floor.lines.map((l) => [l.key, lineTitle(l)]));
    const spentBy = new Map();
    for (const h of floor.hours) spentBy.set(h.line, (spentBy.get(h.line) || 0) + h.usd);
    const ranked = [...spentBy.entries()].filter(([, v]) => v > 0).sort((a, b) => b[1] - a[1]);
    const runs = floor.lines.reduce((a, l) => a + l.count, 0);
    const busy = floor.lines.filter((l) => l.count).length;
    const lede = $("lede");
    lede.replaceChildren(`In ${plural(floor.days, "day")}, Graft ran ${plural(runs, "run")} on ${plural(busy, "line")} and spent ${usd(floor.totalUsd)} over ${plural(floor.prompts, "agent prompt")}.`);
    if (ranked.length) lede.append(` Most went to ${names.get(ranked[0][0]) || ranked[0][0]} (${usd(ranked[0][1])}).`);
    const over = floor.lines.reduce((a, l) => a + l.runs.filter((r) => r.overrun).length, 0);
    if (over) lede.append(" ", el("span", "bad", `${plural(over, "run")} spent past a budget.`));
    if (floor.unknown) lede.append(` ${plural(floor.unknown, "prompt")} reported no cost.`);
    $("ledger-title").textContent = `Spend, last ${plural(floor.days, "day")}`;

    // Stack each day's spend by line: the five that spent most, then the rest.
    const top = ranked.slice(0, SERIES.length).map(([k]) => k);
    const keys = dayKeys();
    const index = new Map(keys.map((k, i) => [k, i]));
    const stacks = keys.map(() => new Array(top.length + 1).fill(0));
    for (const h of floor.hours) {
      const i = index.get(dayKey.format(new Date(h.hour)));
      if (i === undefined) continue;
      const s = top.indexOf(h.line);
      stacks[i][s < 0 ? top.length : s] += h.usd;
    }
    const colors = [...top.map((_, i) => cssVar(SERIES[i])), cssVar("--s6")];
    const fig = $("chart");
    const W = Math.max(300, fig.clientWidth || 900);
    const H = W < 600 ? 170 : 180;
    const left = 52, bottom = 22, top_ = 8;
    const max = Math.max(...stacks.map((s) => s.reduce((a, b) => a + b, 0)), 0);
    const nice = (v) => { if (v <= 0) return 1; const p = 10 ** Math.floor(Math.log10(v)); return Math.ceil(v / p / 2) * 2 * p; };
    const ymax = nice(max);
    const g = svg("svg", { viewBox: `0 0 ${W} ${H}`, role: "img", "aria-label": `Spend by day: ${usd(floor.totalUsd)} in ${plural(floor.days, "day")}` });
    const plotW = W - left - 4, plotH = H - bottom - top_;
    for (let i = 0; i <= 2; i++) {
      const v = (ymax / 2) * i;
      const y = top_ + plotH - (v / ymax) * plotH;
      g.append(svg("line", { x1: left, x2: W - 4, y1: y, y2: y, class: i ? "rule" : "base" }));
      g.append(svg("text", { x: left - 6, y: y + 4, "text-anchor": "end", class: "tick" }, usd(v).replace(".00", "")));
    }
    const bw = plotW / keys.length;
    keys.forEach((k, i) => {
      let y = top_ + plotH;
      stacks[i].forEach((v, s) => {
        if (!v) return;
        const h = Math.max(2, (v / ymax) * plotH);
        y -= h;
        const r = svg("rect", { x: left + i * bw + Math.min(2, bw * 0.15), y, width: Math.max(1, bw - Math.min(4, bw * 0.3)), height: h, fill: colors[s] });
        r.append(svg("title", {}, `${dayName.format(new Date(`${k}T12:00:00`))}: ${s < top.length ? names.get(top[s]) || top[s] : "the rest"} ${usd(v)}`));
        g.append(r);
      });
    });
    const every = Math.max(1, Math.ceil(keys.length / Math.floor(plotW / 70)));
    keys.forEach((k, i) => {
      if (i % every) return;
      g.append(svg("text", { x: left + i * bw + bw / 2, y: H - 4, "text-anchor": "middle", class: "tick" }, dayName.format(new Date(`${k}T12:00:00`))));
    });
    fig.replaceChildren(g);
    const keysBox = $("keys");
    keysBox.replaceChildren(...top.map((k, i) => {
      const s = el("span", "", `${names.get(k) || k} ${usd(spentBy.get(k))}`);
      s.style.setProperty("--c", colors[i]);
      return s;
    }));
    if (ranked.length > top.length) {
      const rest = ranked.slice(top.length).reduce((a, [, v]) => a + v, 0);
      const s = el("span", "", `The rest ${usd(rest)}`);
      s.style.setProperty("--c", colors[top.length]);
      keysBox.append(s);
    }
    if (!ranked.length) keysBox.replaceChildren(el("span", "", "Nothing spent in the window."));
  }

  // ---- The lines. -------------------------------------------------------
  const CHANGE = [
    { name: "Intake", at: ["received"] },
    { name: "Screen", at: ["screening", "checking"] },
    { name: "Investigate", at: ["investigating", "planning"], ended: ["answered", "filed"] },
    { name: "Decide", person: true, at: ["awaiting_plan"], ended: ["declined"] },
    { name: "Build", at: ["building", "queued"] },
    { name: "Review", person: true, at: ["awaiting_review"] },
    { name: "Land", at: ["landing"] },
    { name: "Watch", at: ["watching"], ended: ["released", "done", "accepted"] },
  ];
  const JOB = [
    { name: "Queued", at: ["received", "queued"] },
    { name: "Working", at: ["working", "screening", "checking", "investigating", "planning", "building", "landing", "watching"] },
    { name: "Waits", person: true, at: ["awaiting_acceptance", "waiting", "awaiting_plan", "awaiting_review", "holding", "stalled"] },
    { name: "Ended", ended: ["done", "accepted", "answered", "released", "filed", "declined"] },
  ];
  function track(l) {
    const stations = l.kind === "template" ? JOB : CHANGE;
    const t = el("div", "track");
    let any = false;
    for (const s of stations) {
      const st = el("div", `station${s.person ? " person" : ""}`);
      const here = l.runs.filter((r) => !r.ended && (s.at || []).includes(r.state)).length;
      if (here) { st.classList.add("here"); any = true; }
      st.append(el("div", "pad", here ? String(here) : ""), el("div", "lbl", s.name));
      const ended = l.runs.filter((r) => r.ended && (s.ended || []).includes(r.state));
      if (ended.length) {
        any = true;
        const e = el("div", "ended");
        const counts = {};
        for (const r of ended) counts[r.state] = (counts[r.state] || 0) + 1;
        e.append(Object.entries(counts).map(([k, n]) => `${n} ${stateLabel[k] || k}`).join(", "));
        st.append(e);
      }
      t.append(st);
    }
    if (!any) t.classList.add("quiet");
    return t;
  }
  function strip(l) {
    const b = el("button", "strip");
    b.type = "button";
    b.setAttribute("aria-label", `${lineTitle(l)}: ${plural(l.count, "run")}. Open its runs`);
    const W = 300, H = 28;
    const g = svg("svg", { viewBox: `0 0 ${W} ${H}`, preserveAspectRatio: "none", "aria-hidden": "true" });
    const t0 = new Date(floor.since).getTime();
    const span = Date.now() - t0;
    const color = { ok: cssVar("--ok"), bad: cssVar("--bad"), wait: cssVar("--wait"), busy: cssVar("--busy"), quiet: cssVar("--quiet") };
    for (const r of l.runs) {
      const x = Math.max(0, ((new Date(r.createdAt).getTime() - t0) / span) * W);
      g.append(svg("rect", { x: Math.min(W - 3, x), y: 4, width: 3, height: H - 8, rx: 1, fill: color[outcome(r.state)] }));
    }
    b.append(g);
    b.addEventListener("click", () => openLine(l.key));
    return b;
  }
  function side(l) {
    const s = el("div", "side");
    s.append(strip(l));
    const sum = el("div", "sum");
    sum.append(el("span", "", plural(l.count, "run")), el("span", "num", l.usd ? `${usd(l.usd)} spent` : "nothing spent"));
    s.append(sum);
    const t = l.template;
    if (t && t.windowUsd) {
      const m = el("div", `meter${t.spent > t.windowUsd ? " hot" : ""}`);
      const i = el("i");
      i.style.width = `${Math.min(100, (t.spent / t.windowUsd) * 100)}%`;
      m.append(i);
      s.append(m, el("div", "muted", `${usd(t.spent)} of its ${usd(t.windowUsd)} budget for the last ${per(t.windowHours)}`));
    }
    return s;
  }
  function lineRow(l) {
    const row = el("article", `line${l.repository && l.repository.stopped ? " stopped" : ""}`);
    const head = el("div", "head");
    const b = el("button");
    b.type = "button";
    b.append(el("div", "name", lineTitle(l)), el("div", "sub", lineSub(l)));
    b.addEventListener("click", () => openLine(l.key));
    head.append(b);
    for (const a of attention(l)) head.append(el("span", `flag ${a.cls}`, a.why));
    if (l.template && l.template.tests.state === "passed") head.append(el("span", "flag ok", "tests pass"));
    const live = floor.live.byTemplate[l.name];
    if (l.template && live) head.append(el("span", "flag quiet", `${plural(live, "live session")}`));
    row.append(head, track(l), side(l));
    return row;
  }
  function lines() {
    const score = (l) => attention(l).length * 1000 + l.runs.filter((r) => !r.ended).length * 100 + l.runs.filter((r) => ["wait", "bad"].includes(outcome(r.state))).length * 10;
    const all = floor.lines.slice().sort((a, b) => score(b) - score(a) || b.usd - a.usd || b.count - a.count);
    const live = (l) => floor.live.byTemplate[l.name];
    const active = all.filter((l) => l.count || l.usd || attention(l).length || live(l));
    const idle = all.filter((l) => !active.includes(l));
    $("lines").replaceChildren(...active.map(lineRow));
    if (!active.length) $("lines").replaceChildren(el("p", "muted", `No line ran in ${plural(floor.days, "day")}.`));
    const fold = $("idle");
    fold.hidden = !idle.length;
    fold.querySelector("summary").textContent = `${plural(idle.length, "line")} did nothing in the window: ${idle.map(lineTitle).join(", ")}`;
    fold.querySelector(".lines").replaceChildren(...idle.map(lineRow));
  }

  // ---- A line's sheet. --------------------------------------------------
  function runsTable(l) {
    if (!l.runs.length) return el("p", "muted", "No runs in the window.");
    const t = el("table", "runs");
    const head = el("tr");
    for (const [h, c] of [["Run", ""], ["Where it stands", ""], ["Made", ""], ["Spent", "num"]]) head.append(el("th", c, h));
    t.append(head);
    for (const r of l.runs) {
      const tr = el("tr");
      const name = el("td");
      name.append(button(r.title || r.id, "", () => openRun(r.id)));
      const st = el("td");
      st.append(stateTag(r.state));
      if (r.overrun) st.append(el("div", "state bad", "past its budget"));
      tr.append(name, st, el("td", "", when(r.createdAt)), el("td", "num", r.unknown && !r.usd ? "not reported" : usd(r.usd)));
      t.append(tr);
    }
    const out = el("div");
    out.append(t);
    if (l.count > l.runs.length) out.append(el("p", "muted", `The newest ${l.runs.length} of ${l.count}.`));
    return out;
  }

  function stopSwitch(l) {
    const repo = l.repository;
    const box = el("div");
    if (repo.stopped) {
      box.append(el("p", "error", `Graft does not ship to ${repo.path}${repo.reason ? `: ${repo.reason.replace(/[.\s]+$/, "")}.` : "."}${repo.by ? ` Stopped by ${repo.by}${repo.at ? `, ${when(repo.at)}` : ""}.` : ""}`));
      const row = el("div", "actions");
      const b = button("Let it ship again", "btn primary", async () => {
        b.disabled = true;
        try { await api("/api/repositories/start", { method: "POST", body: JSON.stringify({ repository: repo.path }) }); event("switch.start"); await load(); openLine(l.key); }
        catch (e) { shown(e); row.append(el("span", "error", e.message)); b.disabled = false; }
      });
      row.append(b);
      box.append(row);
      return box;
    }
    const form = el("form", "ask");
    const why = el("input");
    why.type = "text";
    why.required = true;
    why.placeholder = "Why stop it";
    const label = el("label", "", "Stop Graft shipping to it. Nothing lands until someone starts it again.");
    label.append(why);
    const row = el("div", "actions");
    const go = el("button", "btn danger", "Stop shipping");
    go.type = "submit";
    row.append(go);
    form.append(label, row);
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      go.disabled = true;
      try { await api("/api/repositories/stop", { method: "POST", body: JSON.stringify({ repository: repo.path, reason: why.value }) }); event("switch.stop"); await load(); openLine(l.key); }
      catch (err) { shown(err); row.append(el("span", "error", err.message)); go.disabled = false; }
    });
    box.append(form);
    return box;
  }

  // testRequest sends a request down a repository's line, to try it.
  function testRequest(l) {
    const mine = me && me.repositories.find((r) => r.path === l.name);
    if (!mine) return el("p", "muted", "You hold no lane here.");
    const form = el("form", "ask");
    const lane = el("select");
    for (const id of mine.lanes) {
      const o = el("option", "", `${id} lane`);
      o.value = id;
      lane.append(o);
    }
    lane.value = mine.lane;
    const laneLabel = el("label", "", "Lane");
    laneLabel.append(lane);
    const text = el("textarea");
    text.rows = 4;
    text.required = true;
    text.minLength = 10;
    text.placeholder = "What to try: a problem to look into, or a small change.";
    const textLabel = el("label", "", "The request");
    textLabel.append(text);
    const files = el("input");
    files.type = "file";
    files.multiple = true;
    files.accept = "image/png,image/jpeg,image/gif,image/webp,application/pdf";
    const filesLabel = el("label", "", "Pictures or PDFs, up to 5 (10 MB each)");
    filesLabel.append(files);
    const row = el("div", "actions");
    const go = el("button", "btn primary", "Send the test request");
    go.type = "submit";
    row.append(go);
    form.append(laneLabel, textLabel, filesLabel, row);
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      go.disabled = true;
      const t = performance.now();
      try {
        const request = JSON.stringify({ repository: l.name, lane: lane.value, text: text.value });
        let body = request;
        if (files.files.length) {
          body = new FormData();
          body.append("request", new Blob([request], { type: "application/json" }));
          for (const f of files.files) body.append("attachments", f, f.name);
        }
        const made = await api("/api/requests", { method: "POST", body });
        event("request.send");
        await load();
        waited("send", t);
        openRun(made.id);
      } catch (err) { shown(err); row.append(el("span", "error", err.message)); go.disabled = false; }
    });
    return form;
  }

  function templateParts(l) {
    const t = l.template;
    const parts = [];
    const risks = ["strangers", "private", "acts"].filter((k) => t.risks[k]);
    parts.push(facts([
      ["Runs as", { item: "an item a person hands it", workspace: "a workspace's job", personal: "a person's own job", live: "tools for the hub's agent, live" }[t.runs] || t.runs],
      ["Covers", t.covers],
      ["Owner", t.owner],
      ["Discipline", t.discipline],
      ["Model", t.model],
      ["Image", t.image],
      ["A run may spend", t.runUsd ? usd(t.runUsd) : ""],
      ["Its budget", t.windowUsd ? `${usd(t.windowUsd)} every ${per(t.windowHours)}; ${usd(t.spent)} spent in the last ${per(t.windowHours)}` : ""],
      ["Runs per person", t.runsPerPerson || ""],
      ["A run lives", t.livesMinutes ? `${Math.round(t.livesMinutes)} minutes` : ""],
      ["Waits for its person", t.waitsHours ? `${Math.round(t.waitsHours)} hours` : ""],
      ["Risks", risks.length ? `${risks.join(", ")}${risks.length === 3 ? ": every act that sends out waits for a person" : ""}` : "none"],
      ["Takes items of", (t.offered || []).join(", ")],
      ["Handed by", grants(t.handedBy)],
      ["Fits", (t.fits || []).join(", ")],
      ["Fence", t.fence],
      ["Live sessions in the window", floor.live.byTemplate[t.name] || ""],
    ]));
    parts.push(el("h4", "", "Tests"));
    if (t.runs === "live") parts.push(el("p", "muted", "A live template is tools alone; it has no tests."));
    else {
      const said = { untested: "Not tested yet: this version serves only its first group.", passed: "Its tests pass.", failed: "Its tests fail.", none: "" }[t.tests.state];
      parts.push(el("p", t.tests.state === "failed" ? "error" : "", `${plural(t.tests.tasks, "test task")}. ${said}${t.tests.at ? ` Last run ${when(t.tests.at)}.` : ""}`));
      if ((t.tests.failed || []).length) parts.push(bullets(t.tests.failed, (f) => f));
      if (t.tests.unstarted) parts.push(el("p", "error", `The last try could not start: ${t.tests.unstarted}`));
      const a = t.tests.asked;
      if (a && a.error) parts.push(el("p", "error", `Asked ${when(a.at)}, and could not run: ${a.error}`));
      else if (a) parts.push(el("p", "muted", `Asked ${when(a.at)}. The lead runs them on its next turn.`));
      const row = el("div", "actions");
      const b = button(a && !a.error ? "Asked" : "Run its tests again", "btn primary", async () => {
        b.disabled = true;
        try { await api(`/api/templates/${encodeURIComponent(t.name)}/tests`, { method: "POST" }); event("tests.ask"); await load(); openLine(l.key); }
        catch (e) { shown(e); row.append(el("span", "error", e.message)); b.disabled = false; }
      });
      if (a && !a.error) b.disabled = true;
      row.append(b);
      parts.push(row);
    }
    parts.push(el("h4", "", plural(t.tools.length, "tool")));
    if (t.tools.length) {
      const tb = el("table", "runs");
      const hr = el("tr");
      for (const h of ["Tool", "As", "What it may do"]) hr.append(el("th", "", h));
      tb.append(hr);
      for (const x of t.tools) {
        const tr = el("tr");
        const name = el("td");
        name.append(el("div", "mono", x.id), el("div", "muted", x.description));
        const does = [x.changes ? "changes" : "reads", x.sendsOut ? "sends out" : "", x.undo ? "undoes" : ""].filter(Boolean).join(", ");
        tr.append(name, el("td", "", `${x.authority}${x.product ? `, ${x.product}` : ""}`), el("td", "", does));
        tb.append(tr);
      }
      parts.push(tb);
    }
    return parts;
  }

  function openLine(key, quiet = false) {
    const l = floor && floor.lines.find((x) => x.key === key);
    if (!l) return;
    const t = performance.now();
    const h = el("h3", "", lineTitle(l));
    h.id = "sheet-title";
    const parts = [h, el("p", "lead", `${lineSub(l)} · ${plural(l.count, "run")} and ${usd(l.usd)} in ${plural(floor.days, "day")}`)];
    for (const a of attention(l)) parts.push(el("p", a.cls === "bad" ? "error" : "", `${a.why}: ${a.what}`));
    if (l.repository) {
      const r = l.repository;
      const feeds = floor.program.intake.filter((i) => i.repository === r.path).map((i) => `${i.app} (${i.environment})`);
      parts.push(facts([
        ["Service", r.service], ["Catalog entity", r.entity], ["Work kind", r.work],
        ["Approvers", grants(r.approvers) || grants(floor.program.approvers)],
        ["Protected paths", r.protected.join(", ") || "none"],
        ["Apps that send to it", feeds.length > 6 ? folded(feeds) : feeds.join(", ") || "none"],
      ]));
      parts.push(el("h4", "", "The stop switch"), stopSwitch(l));
      parts.push(el("h4", "", "Try the line"), el("p", "muted", "A test request runs the whole line, as an app's would: screen, investigate, plan, and on."), testRequest(l));
    }
    if (l.template) parts.push(...templateParts(l));
    if (gone(l)) parts.push(el("p", "muted", "The program file no longer names this line. Its runs stay readable."));
    parts.push(el("h4", "", "Runs in the window"), runsTable(l));
    openSheet({ kind: "line", key }, parts);
    if (quiet) return;
    waited("line", t);
    event("sheet.open", { kind: l.kind });
  }

  // folded is a long list, its first few shown and the rest folded.
  function folded(items) {
    const d = el("details");
    d.append(el("summary", "", `${items.slice(0, 4).join(", ")}, and ${items.length - 4} more`), el("p", "", items.slice(4).join(", ")));
    return d;
  }

  function openProgram() {
    const p = floor.program;
    const h = el("h3", "", `The ${p.name} program`);
    h.id = "sheet-title";
    const parts = [h, el("p", "lead", `The program file as Graft ${p.version} loaded it.`)];
    parts.push(facts([
      ["Sandboxes", p.sandbox], ["Forge", p.forge], ["Notices", p.notices === "hold" ? "held on each request" : "sent"],
      ["Ticket shows", [p.ticket.runs ? "runs" : "", p.ticket.screenshots ? "screenshots" : "", p.ticket.cost ? "cost" : ""].filter(Boolean).join(", ") || "nothing more"],
      ["Working hours", p.hours], ["Templates folder", p.templates], ["Models blueprint", p.models], ["Images blueprint", p.images],
      ["Sandbox price", p.sandboxHour !== undefined ? `${usd(p.sandboxHour)} an hour` : "not set: sandbox cost stays unknown"],
      ["Approvers", grants(p.approvers)],
    ]));
    const lim = p.limits;
    parts.push(el("h4", "", "Limits"), facts([
      ["At work at once", `${plural(lim.working, "request")}, ${plural(lim.jobs, "job run")}`],
      ["A prompt may spend", `investigate ${usd(lim.investigate)}, revise ${usd(lim.revise)}, build ${usd(lim.build)}, prove ${usd(lim.prove)}`],
      ["Unpriced tokens", lim.tokens ? lim.tokens.toLocaleString() : ""],
      ["Spend before it asks", lim.spendUsd ? usd(lim.spendUsd) : ""],
      ["Plan rounds", lim.planRounds], ["Small fix", lim.smallFixLines ? `${lim.smallFixLines} lines` : ""],
      ["Requests an hour", lim.requestsPerHour], ["Context", lim.contextDays ? plural(lim.contextDays, "day") : ""],
    ]));
    parts.push(el("h4", "", "Lanes"));
    const tb = el("table", "runs");
    const hr = el("tr");
    for (const x of ["Lane", "Who", "May", "Retries"]) hr.append(el("th", "", x));
    tb.append(hr);
    for (const l of p.lanes) {
      const may = [l.smallFix ? "ship small fixes" : "", l.selfApprove ? "approve its own plans" : "", l.protected ? "touch protected paths" : "", l.review ? "be reviewed" : "", l.outside ? "outside people" : "", l.waits ? "" : "go unasked"].filter(Boolean).join(", ");
      const tr = el("tr");
      tr.append(el("td", "", l.id), el("td", "", l.fallback ? "everyone else" : grants(l.members)), el("td", "", may || "nothing unasked"), el("td", "", `${l.unasked} unasked, ${l.asked} asked, ${l.retryHours}h to answer`));
      tb.append(tr);
    }
    parts.push(tb);
    parts.push(el("h4", "", "Intake apps"), p.intake.length ? bullets(p.intake, (i) => `${i.app}: ${i.repository}, ${i.environment}${(i.paths || []).length ? `, starting at ${i.paths.join(", ")}` : ""}`) : el("p", "muted", "None."));
    if (p.items.length) parts.push(el("h4", "", "Items handed to agents"), bullets(p.items, (i) => `${i.kind} in ${i.repository}: ${Object.entries(i.lanes || {}).map(([s, l]) => `${s} to ${l}`).join(", ")}`));
    openSheet({ kind: "program", key: "" }, parts);
    event("sheet.open", { kind: "program" });
  }

  // ---- The map: who calls each line, and what each line reaches. --------
  // Three columns. A column past FOLD nodes folds the quietest into one
  // "more" node, so an estate with many apps, templates, and tools stays
  // readable; pick a node to see only what it touches.
  const expanded = new Set();
  let graph = null;
  let picked = "";
  const cam = { x: 0, y: 0, k: 1 };

  function buildGraph() {
    const nodes = new Map();
    const edges = new Map();
    const node = (id, col, label, sub, cls = "") => {
      if (!nodes.has(id)) nodes.set(id, { id, col, label, sub, cls, vol: 0, facts: [] });
      return nodes.get(id);
    };
    const edge = (from, to, vol, kind) => {
      const k = `${from}>${to}`;
      const e = edges.get(k) || { from, to, runs: 0, usd: 0, kind };
      if (kind === "spend") e.usd += vol; else e.runs += vol;
      if (kind !== "config") e.kind = kind;
      edges.set(k, e);
    };
    const p = floor.program;
    const intake = new Set(p.intake.map((i) => i.app));
    for (const l of floor.lines) {
      node(l.key, 1, lineTitle(l), lineSub(l), `line${gone(l) ? " gone" : ""}`).line = l;
    }
    for (const i of p.intake) {
      node(`app:${i.app}`, 0, i.app, "intake app");
      edge(`app:${i.app}`, `repo:${i.repository}`, 0, "config");
    }
    for (const it of p.items) {
      node(`kind:${it.kind}`, 0, `${it.kind} items`, "handed to an agent");
      edge(`kind:${it.kind}`, `repo:${it.repository}`, 0, "config");
    }
    for (const l of floor.lines) {
      const t = l.template;
      if (t) {
        for (const k of t.offered || []) { node(`kind:${k}`, 0, `${k} items`, "handed to an agent"); edge(`kind:${k}`, l.key, 0, "config"); }
        if (t.model) { node(`model:${t.model}`, 2, t.model, "model"); edge(l.key, `model:${t.model}`, 0, "config"); }
        for (const x of t.tools) {
          const id = `tool:${x.product || x.authority}`;
          const n = node(id, 2, x.product || x.authority, x.product ? `tools, as ${x.authority}` : "tools");
          n.facts.push(`${t.name}: ${x.id}`);
          edge(l.key, id, 0, "config");
        }
        if (t.runs === "live") { node("live", 0, "The hub's agent", "live sessions"); edge("live", l.key, 0, "config"); }
      }
      if (l.repository) { node(`forge:${p.forge}`, 2, p.forge, "forge: pushes and pipelines"); edge(l.key, `forge:${p.forge}`, 0, "config"); }
      for (const r of l.runs) {
        let from;
        if (r.job) from = r.job.mode === "personal" ? node("personal", 0, "People's own installs", "personal jobs") : node(`ws:${r.job.workspace}`, 0, r.job.workspace || "a workspace", "workspace installs");
        else if (r.handed) from = node(`kind:${r.handed}`, 0, `${r.handed} items`, "handed to an agent");
        else if (r.app === "graft") from = node("app:graft", 0, "This page", "test requests");
        else from = node(`app:${r.app}`, 0, r.app, intake.has(r.app) ? "intake app" : "not in the program file", intake.has(r.app) ? "" : "gone");
        edge(from.id, l.key, 1, "runs");
      }
    }
    for (const [t, n] of Object.entries(floor.live.byTemplate)) {
      node("live", 0, "The hub's agent", "live sessions");
      edge("live", `template:${t}`, n, "runs");
    }
    for (const h of floor.hours) {
      if (!h.model) continue;
      node(`model:${h.model}`, 2, h.model, "model");
      edge(h.line, `model:${h.model}`, h.usd, "spend");
    }
    for (const e of edges.values()) {
      for (const id of [e.from, e.to]) {
        if (!nodes.has(id)) { const [k, ...rest] = id.split(":"); node(id, 1, rest.join(":"), k === "repo" ? "change requests" : "agent template", "line gone"); }
      }
      nodes.get(e.from).vol += e.runs + e.usd;
      nodes.get(e.to).vol += e.runs + e.usd;
    }
    return { nodes, edges: [...edges.values()] };
  }

  // The map is read at its own size: fitting it never shrinks its words
  // below READABLE, and a map wider than its canvas is panned instead.
  const NODE_H = 48, GAP = 12, READABLE = 0.92;
  // room is the canvas's width the map may use: all of it, or what the
  // sheet beside it leaves.
  function room() {
    const c = $("canvas");
    const w = c.clientWidth || 1200;
    if (sheet.hidden || !sheet.classList.contains("beside")) return w;
    return Math.max(320, sheet.getBoundingClientRect().left - c.getBoundingClientRect().left);
  }
  function layout() {
    const fold = Math.max(5, Math.floor((($("canvas").clientHeight || 700) / READABLE - 60) / (NODE_H + GAP)) - 1);
    const cols = [[], [], []];
    for (const n of graph.nodes.values()) cols[n.col].push(n);
    const shown = new Map();
    const widths = [];
    cols.forEach((list, c) => {
      const q = $("find").value.trim().toLowerCase();
      const hit = (n) => (q && (n.label + " " + n.sub).toLowerCase().includes(q) ? 1 : 0);
      list.sort((a, b) => hit(b) - hit(a) || b.vol - a.vol || a.label.localeCompare(b.label));
      let keep = list;
      if (list.length > fold + 1 && !expanded.has(c)) {
        keep = list.slice(0, fold);
        const rest = list.slice(fold);
        const more = { id: `more:${c}`, col: c, label: `${rest.length} more`, sub: "the quietest; show them", cls: "more", vol: 0, folded: rest };
        keep = [...keep, more];
        for (const r of rest) shown.set(r.id, more);
      } else if (list.length > fold + 1) {
        keep = [...list, { id: `less:${c}`, col: c, label: "Show fewer", sub: `fold the quietest ${list.length - fold}`, cls: "more", vol: 0 }];
      }
      for (const n of keep) shown.set(n.id, n);
      widths[c] = Math.min(360, Math.max(160, ...keep.map((n) => Math.max(n.label.length * 8.2, n.sub.length * 7) + 28)));
      cols[c] = keep;
    });
    const space = room() / READABLE - 40;
    // In a narrow room the boxes narrow before any column falls off the edge;
    // a cut name keeps its whole in the box's title and its sheet.
    const over = widths.reduce((a, b) => a + b, 0) + 2 * 48 - space;
    if (over > 0) {
      const give = widths.map((w) => w - 160);
      const can = give.reduce((a, b) => a + b, 0);
      if (can > 0) widths.forEach((w, i) => { widths[i] = w - give[i] * Math.min(1, over / can); });
    }
    const COL_GAP = Math.max(48, Math.min(200, (space - widths.reduce((a, b) => a + b, 0)) / 2));
    const tallest = Math.max(...cols.map((l) => l.length * (NODE_H + GAP)));
    let x = 0;
    cols.forEach((list, c) => {
      list.forEach((n, i) => { n.x = x; n.y = 40 + i * (NODE_H + GAP); n.w = widths[c]; });
      x += widths[c] + COL_GAP;
    });
    // An edge to a folded node goes to its column's "more" node.
    const edges = new Map();
    for (const e of graph.edges) {
      const a = shown.get(e.from), b = shown.get(e.to);
      if (!a || !b) continue;
      const k = `${a.id}>${b.id}`;
      const m = edges.get(k) || { from: a, to: b, runs: 0, usd: 0, kind: "config" };
      m.runs += e.runs; m.usd += e.usd;
      if (e.kind !== "config") m.kind = m.kind === "config" || m.kind === e.kind ? e.kind : "runs";
      edges.set(k, m);
    }
    return { cols, edges: [...edges.values()], width: x - COL_GAP, height: tallest + 60, widths, shown };
  }

  let laid = null;
  function drawMap() {
    graph = buildGraph();
    laid = layout();
    const canvas = $("canvas");
    const s = svg("svg", { role: "group", "aria-label": "The program's map" });
    const world = svg("g", { class: "world" });
    const heads = ["Who calls", "Lines", "What they reach"];
    laid.cols.forEach((list, c) => {
      const x = list.length ? list[0].x : 0;
      world.append(svg("text", { x, y: 18, class: "col" }, heads[c].toUpperCase()));
    });
    const maxRuns = Math.max(1, ...laid.edges.map((e) => e.runs));
    const maxUsd = Math.max(0.01, ...laid.edges.map((e) => e.usd));
    for (const e of laid.edges) {
      const x1 = e.from.x + e.from.w, y1 = e.from.y + NODE_H / 2, x2 = e.to.x, y2 = e.to.y + NODE_H / 2;
      const mid = (x1 + x2) / 2;
      const w = e.kind === "spend" ? 1.5 + 9 * Math.sqrt(e.usd / maxUsd) : e.runs ? 1.5 + 9 * Math.sqrt(e.runs / maxRuns) : 1.25;
      const cls = e.runs || e.usd ? (e.kind === "spend" ? "edge spend" : "edge") : "edge config";
      const path = svg("path", { d: `M${x1},${y1} C${mid},${y1} ${mid},${y2} ${x2},${y2}`, class: cls, "stroke-width": w.toFixed(2) });
      path.dataset.from = e.from.id;
      path.dataset.to = e.to.id;
      const said = [e.runs ? plural(e.runs, "run") : "", e.usd ? `${usd(e.usd)} spent` : ""].filter(Boolean).join(", ") || "set up, carried nothing";
      path.append(svg("title", {}, `${e.from.label} to ${e.to.label}: ${said}`));
      world.append(path);
    }
    for (const list of laid.cols) for (const n of list) {
      const g = svg("g", { class: `node ${n.cls}`, transform: `translate(${n.x},${n.y})`, tabindex: "0", role: "button", "aria-label": `${n.label}, ${n.sub}` });
      g.dataset.id = n.id;
      const label = n.label.length * 8.2 + 28 > n.w ? `${n.label.slice(0, Math.floor((n.w - 34) / 8.2))}…` : n.label;
      g.append(svg("rect", { width: n.w, height: NODE_H, rx: 8 }), svg("text", { x: 12, y: 20 }, label), svg("text", { x: 12, y: 38, class: "sub" }, n.sub.length * 7 + 28 > n.w ? `${n.sub.slice(0, Math.floor((n.w - 34) / 7))}…` : n.sub));
      g.append(svg("title", {}, n.label));
      world.append(g);
    }
    s.append(world);
    canvas.replaceChildren(s);
    applyCam();
    if (picked) focusOn(picked);
    find();
    mapList();
  }
  function applyCam() {
    const w = $("canvas").querySelector(".world");
    if (w) w.setAttribute("transform", `translate(${cam.x},${cam.y}) scale(${cam.k})`);
  }
  function fit() {
    const c = $("canvas");
    if (!laid || !c.clientWidth) return;
    const w = room();
    const k = Math.min(1.25, Math.max(READABLE, Math.min((w - 40) / laid.width, (c.clientHeight - 20) / laid.height)));
    cam.k = k;
    cam.x = Math.max(20, (w - laid.width * k) / 2);
    cam.y = 0;
    applyCam();
  }
  function zoom(by, cx, cy) {
    const c = $("canvas");
    const px = cx === undefined ? c.clientWidth / 2 : cx, py = cy === undefined ? c.clientHeight / 2 : cy;
    const k = Math.min(3, Math.max(0.15, cam.k * by));
    cam.x = px - ((px - cam.x) * k) / cam.k;
    cam.y = py - ((py - cam.y) * k) / cam.k;
    cam.k = k;
    applyCam();
  }
  (() => {
    const c = $("canvas");
    let drag = null;
    c.addEventListener("wheel", (e) => {
      e.preventDefault();
      const r = c.getBoundingClientRect();
      zoom(Math.exp(-e.deltaY * 0.0015), e.clientX - r.left, e.clientY - r.top);
    }, { passive: false });
    c.addEventListener("pointerdown", (e) => {
      if (e.target.closest(".node")) return;
      drag = { x: e.clientX, y: e.clientY, cx: cam.x, cy: cam.y, moved: false };
      c.setPointerCapture(e.pointerId);
      c.classList.add("dragging");
    });
    c.addEventListener("pointermove", (e) => {
      if (!drag) return;
      const dx = e.clientX - drag.x, dy = e.clientY - drag.y;
      if (Math.abs(dx) + Math.abs(dy) > 3) drag.moved = true;
      cam.x = drag.cx + dx;
      cam.y = drag.cy + dy;
      applyCam();
    });
    const end = () => {
      if (drag && !drag.moved) { picked = ""; clearFocus(); }
      drag = null;
      c.classList.remove("dragging");
    };
    c.addEventListener("pointerup", end);
    c.addEventListener("pointercancel", end);
    const choose = (target) => {
      const g = target.closest(".node");
      if (!g) return;
      const id = g.dataset.id;
      if (id.startsWith("more:") || id.startsWith("less:")) {
        const col = Number(id.slice(5));
        if (id.startsWith("more:")) expanded.add(col); else expanded.delete(col);
        drawMap();
        fit();
        return;
      }
      pick(id);
    };
    c.addEventListener("click", (e) => choose(e.target));
    c.addEventListener("keydown", (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); choose(e.target); } });
    for (const b of document.querySelectorAll("[data-zoom]")) {
      b.addEventListener("click", () => {
        const z = b.dataset.zoom;
        if (z === "fit") fit(); else zoom(z === "in" ? 1.25 : 0.8);
      });
    }
    $("find").addEventListener("input", () => (graph ? drawMap() : find()));
  })();

  function near(id) {
    const out = new Set([id]);
    for (const e of laid.edges) {
      if (e.from.id === id) out.add(e.to.id);
      if (e.to.id === id) out.add(e.from.id);
    }
    return out;
  }
  function focusOn(id) {
    if (!laid) return;
    const target = laid.shown.get(id);
    if (!target) return;
    const set = near(target.id);
    const c = $("canvas");
    c.classList.add("focused");
    for (const g of c.querySelectorAll(".node")) {
      g.classList.toggle("near", set.has(g.dataset.id));
      g.classList.toggle("picked", g.dataset.id === target.id);
    }
    for (const p of c.querySelectorAll(".edge")) p.classList.toggle("near", p.dataset.from === target.id || p.dataset.to === target.id);
  }
  function clearFocus() {
    const c = $("canvas");
    c.classList.remove("focused");
    for (const g of c.querySelectorAll(".node")) g.classList.remove("near", "picked");
    for (const p of c.querySelectorAll(".edge")) p.classList.remove("near");
  }
  function pick(id) {
    if (!graph) drawMap();
    const n = graph.nodes.get(id);
    if (!n) return;
    const more = laid.shown.get(id);
    if (more && more.id !== id) { expanded.add(n.col); drawMap(); }
    picked = id;
    focusOn(id);
    if (n.line) openLine(n.line.key); else openNode(n);
    reveal(id);
  }
  // reveal pans the map so a picked node and what it touches sit left of
  // the sheet beside it.
  function reveal(id) {
    if (!$("canvas").clientWidth) return;
    drawMap();
    fit();
    const n = laid.shown.get(id);
    if (n) into(n);
  }
  // into pans the map up or down, and across only when it must, so a node
  // is in view.
  function into(n) {
    const c = $("canvas");
    const w = room();
    const x = n.x * cam.k + cam.x, y = n.y * cam.k + cam.y;
    if (x < 0 || x + n.w * cam.k > w) cam.x = w / 2 - (n.x + n.w / 2) * cam.k;
    if (y < 0 || y + NODE_H * cam.k > c.clientHeight) cam.y = Math.min(0, c.clientHeight / 2 - (n.y + NODE_H / 2) * cam.k);
    applyCam();
  }
  function openNode(n) {
    const h = el("h3", "", n.label);
    h.id = "sheet-title";
    const parts = [h, el("p", "lead", n.sub)];
    const ins = graph.edges.filter((e) => e.to === n.id), outs = graph.edges.filter((e) => e.from === n.id);
    const said = (e) => [e.runs ? plural(e.runs, "run") : "", e.usd ? `${usd(e.usd)} spent` : ""].filter(Boolean).join(", ") || "set up in the program file, carried nothing";
    const list = (es, other) => {
      const ul = el("ul");
      for (const e of es.sort((a, b) => b.runs + b.usd - a.runs - a.usd)) {
        const li = el("li");
        const o = graph.nodes.get(e[other]);
        li.append(button(o ? o.label : e[other], "link", () => pick(e[other])), `: ${said(e)}`);
        ul.append(li);
      }
      return ul;
    };
    if (ins.length) parts.push(el("h4", "", "From"), list(ins, "from"));
    if (outs.length) parts.push(el("h4", "", "To"), list(outs, "to"));
    if (n.facts.length) parts.push(el("h4", "", "Tools"), bullets([...new Set(n.facts)], (f) => f));
    if (n.cls.includes("gone")) parts.push(el("p", "muted", "The program file does not name it, but runs came from it in the window."));
    openSheet({ kind: "node", key: n.id }, parts);
    event("sheet.open", { kind: "node" });
  }
  // find marks what the search box matches and brings the first into view.
  // drawMap calls it, so a new search redraws to pull its matches up.
  function find() {
    const q = $("find").value.trim().toLowerCase();
    const c = $("canvas");
    let first = null;
    for (const g of c.querySelectorAll(".node")) {
      const n = graph && graph.nodes.get(g.dataset.id);
      const hit = !!q && !!n && (n.label + " " + n.sub).toLowerCase().includes(q);
      g.classList.toggle("found", hit);
      if (hit && !first) first = laid.shown.get(n.id);
    }
    if (first && c.clientWidth) into(first);
    for (const s of document.querySelectorAll(".maplist section")) s.hidden = !!q && !s.textContent.toLowerCase().includes(q);
  }
  // mapList is the map on a phone: each line, who calls it, what it reaches.
  function mapList() {
    const box = $("maplist");
    const out = [];
    for (const l of floor.lines) {
      const s = el("section");
      s.append(button(lineTitle(l), "", () => openLine(l.key)));
      const ins = graph.edges.filter((e) => e.to === l.key).map((e) => `${graph.nodes.get(e.from).label}${e.runs ? ` (${plural(e.runs, "run")})` : ""}`);
      const outs = graph.edges.filter((e) => e.from === l.key).map((e) => `${graph.nodes.get(e.to).label}${e.usd ? ` (${usd(e.usd)})` : ""}`);
      s.append(facts([["Called by", ins.join(", ") || "nothing"], ["Reaches", outs.join(", ") || "nothing"]]));
      out.push(s);
    }
    box.replaceChildren(...out);
  }

  // ---- The views, the window, and loading. -------------------------------
  function gauges() {
    const c = floor.capacity;
    const gauge = (label, n, of) => {
      const g = el("div", "gauge");
      g.append(el("span", "", `${label} ${n} of ${of}`));
      if (of <= 16) {
        const s = el("div", "slots");
        s.setAttribute("aria-hidden", "true");
        for (let i = 0; i < of; i++) s.append(el("i", `slot${i < n ? (n >= of ? " full" : " on") : ""}`));
        g.append(s);
      }
      return g;
    };
    $("gauges").replaceChildren(gauge("Requests at work", c.working, c.workingLimit), gauge("Job runs", c.jobs, c.jobsLimit));
  }
  function renderFloor() {
    bench();
    ledger();
    lines();
  }
  function render() {
    $("program").hidden = false;
    $("program").textContent = `${floor.program.name} program · ${floor.program.version}`;
    $("views").hidden = false;
    $("controls").hidden = false;
    gauges();
    $("floor").hidden = view !== "floor";
    $("map").hidden = view !== "map";
    for (const b of document.querySelectorAll("[data-view]")) b.setAttribute("aria-pressed", String(b.dataset.view === view));
    if (view === "floor") renderFloor();
    else {
      const first = !$("canvas").querySelector("svg");
      drawMap();
      if (first) fit();
    }
  }
  function setView(v) {
    if (v === view) return;
    const t = performance.now();
    view = v;
    saved.view = v;
    render();
    waited(v, t);
    event("view.open", { view: v });
  }
  for (const b of document.querySelectorAll("[data-view]")) b.addEventListener("click", () => setView(b.dataset.view));
  $("program").addEventListener("click", () => openProgram());
  $("days").value = String(saved.days);
  $("days").addEventListener("change", async () => {
    const t = performance.now();
    saved.days = Number($("days").value);
    await load();
    waited("window", t);
    event("window.set", { days: String(saved.days) });
  });

  async function load() {
    floor = await api(`/api/floor?days=${saved.days}`);
    status("");
    render();
  }

  // outside is the page for someone who does not run the program: one
  // request they may read, by its link, and nothing else.
  function outside() {
    $("outside").hidden = false;
    $("floor").hidden = true;
    $("map").hidden = true;
    const id = location.hash.slice(1);
    if (id) openRun(id, "inline");
  }

  let resizeTimer = 0;
  window.addEventListener("resize", () => {
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(() => { if (floor && view === "floor") ledger(); }, 150);
  });
  window.addEventListener("hashchange", () => {
    const id = location.hash.slice(1);
    if (!id) return;
    if (floor) openRun(id); else if (!$("outside").hidden) openRun(id, "inline");
  });

  async function start() {
    const t = performance.now();
    try {
      me = await api("/api/me");
      await load();
    } catch (e) {
      if (e instanceof Refused && e.status === 403) { outside(); return; }
      shown(e);
      status(e.message);
      return;
    }
    waited("start", t);
    event("page.open", { view });
    const id = location.hash.slice(1);
    if (id) openRun(id);
    setInterval(() => {
      if (document.hidden) return;
      load().then(() => { if (sheetOf && sheetOf.kind === "line") openLineQuiet(sheetOf.key); }).catch((e) => { shown(e); status(e.message); });
    }, 20000);
  }
  // openLineQuiet refreshes an open line's sheet where the reader left it.
  function openLineQuiet(key) {
    if (sheet.contains(document.activeElement) && document.activeElement.matches("input, textarea, select")) return;
    openLine(key, true);
  }
  start();
})();
