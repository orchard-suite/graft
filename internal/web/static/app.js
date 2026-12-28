// Graft's page: its admins' console (GRF-2011). It draws one read of the
// program, /api/floor: what needs a person, what the templates' tests
// spent, and each agent template as Graft loaded it.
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
  const per = (hours) => (hours >= 24 ? plural(Math.round(hours / 24), "day") : plural(Math.round(hours), "hour"));
  const grant = (g) => `${g.path || g.field}: ${(g.values || []).join(", ")}`;
  const grants = (gs) => ((gs || []).length ? gs.map(grant).join("; ") : "");


  // ---- What the page remembers. -----------------------------------------
  const saved = {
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
    if (floor) render();
  });

  let floor = null;
  const status = (text) => { $("status").textContent = text || ""; };

  // ---- The sheet: one template, or the program file. ---------------------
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
    scrim.hidden = false;
    // The same sheet drawn again stays where its reader left it.
    if (same) { sheet.scrollTop = top; return; }
    sheet.scrollTop = 0;
    close.focus({ preventScroll: true });
  }
  function closeSheet() {
    sheet.hidden = true;
    scrim.hidden = true;
    sheetOf = null;
    if (lastFocus && document.contains(lastFocus)) lastFocus.focus({ preventScroll: true });
  }
  scrim.addEventListener("click", closeSheet);
  document.addEventListener("keydown", (e) => { if (e.key === "Escape" && !sheet.hidden) closeSheet(); });

  function bullets(items, line) {
    const ul = el("ul", "bullets");
    for (const i of items) ul.append(el("li", "", line(i)));
    return ul;
  }

  // ---- A line is one agent template, with what it spent. -----------------
  const lineTitle = (l) => (l.template ? `${l.name} v${l.template.version}` : l.name);
  const gone = (l) => !l.template;
  const runsAs = { workspace: "workspace job", personal: "personal job", live: "live tools" };
  function lineSub(l) {
    if (gone(l)) return "agent template · not in the program file";
    const t = l.template;
    const as = runsAs[t.runs] || ((t.repositories || []).length ? `changes ${t.repositories.join(", ")}` : "an agent for conversations");
    return `${as}${t.model ? ` · ${t.model.replace(/^claude-/, "")}` : ""}`;
  }

  // attention is what about a line needs a person.
  function attention(l) {
    const out = [];
    const t = l.template;
    if (t && t.tests.state === "failed") out.push({ cls: "bad", why: "Its tests fail", what: (t.tests.failed || []).join("; ") || "A test task failed.", at: t.tests.at });
    if (t && t.tests.asked && t.tests.asked.error) out.push({ cls: "bad", why: "Its tests could not run", what: t.tests.asked.error, at: t.tests.asked.at });
    if (t && t.tests.state === "untested" && t.tests.unstarted) out.push({ cls: "bad", why: "Its tests could not start", what: t.tests.unstarted, at: null });
    else if (t && t.tests.state === "untested" && t.runs !== "live") out.push({ cls: "wait", why: "Not tested yet", what: "It serves only its first group until its tests pass.", at: null });
    if (t && t.windowUsd && t.spent > t.windowUsd) out.push({ cls: "bad", why: "Past its budget", what: `${usd(t.spent)} of its ${usd(t.windowUsd)} for the last ${per(t.windowHours)}.`, at: null });
    if (gone(l) && l.usd) out.push({ cls: "wait", why: "Not in the program file", what: `${usd(l.usd)} spent in the window, on a template the program file no longer names.`, at: null });
    return out;
  }

  function bench() {
    const rows = [];
    for (const l of floor.lines) for (const a of attention(l)) rows.push({ ...a, title: lineTitle(l), sub: lineSub(l), open: () => openLine(l.key) });
    const rank = { bad: 0, wait: 1 };
    rows.sort((a, b) => rank[a.cls] - rank[b.cls] || (new Date(b.at || 0) - new Date(a.at || 0)));
    const box = $("bench");
    if (!rows.length) {
      box.replaceChildren(el("div", "bench calm", "Nothing needs a person. Every template's tests pass, and none is past its budget."));
      return;
    }
    const ul = el("ul");
    for (const r of rows) {
      const li = el("li");
      const b = el("button", "row");
      b.type = "button";
      const what = el("span", "what", r.title);
      what.append(el("small", "", r.sub), el("small", "", r.what));
      b.append(el("span", `why ${r.cls}`, r.why), what, el("span", "when", r.at ? when(r.at) : ""));
      b.addEventListener("click", r.open);
      li.append(b);
      ul.append(li);
    }
    const wrap = el("div", "bench");
    wrap.append(ul);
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
    const lede = $("lede");
    lede.replaceChildren(`In ${plural(floor.days, "day")}, the templates' tests spent ${usd(floor.totalUsd)} over ${plural(floor.prompts, "agent prompt")}, and the hub opened ${plural(floor.live.opened, "live session")}.`);
    if (ranked.length) lede.append(` Most went to ${names.get(ranked[0][0]) || ranked[0][0]} (${usd(ranked[0][1])}).`);
    lede.append(" A conversation's own spend is on the hub that started it.");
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
  const live = (l) => floor.live.byTemplate[l.name] || 0;
  function side(l) {
    const s = el("div", "side");
    const sum = el("div", "sum");
    sum.append(el("span", "", live(l) ? plural(live(l), "live session") : ""), el("span", "num", l.usd ? `${usd(l.usd)} spent` : "nothing spent"));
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
    const row = el("article", "line");
    const head = el("div", "head");
    const b = el("button");
    b.type = "button";
    b.append(el("div", "name", lineTitle(l)), el("div", "sub", lineSub(l)));
    b.addEventListener("click", () => openLine(l.key));
    head.append(b);
    for (const a of attention(l)) head.append(el("span", `flag ${a.cls}`, a.why));
    if (l.template && l.template.tests.state === "passed") head.append(el("span", "flag ok", "tests pass"));
    row.append(head, side(l));
    return row;
  }
  function lines() {
    const score = (l) => attention(l).length * 1000 + live(l) * 10;
    const all = floor.lines.slice().sort((a, b) => score(b) - score(a) || b.usd - a.usd || a.name.localeCompare(b.name));
    $("lines").replaceChildren(...all.map(lineRow));
    if (!all.length) $("lines").replaceChildren(el("p", "muted", "The program file names no agent template."));
  }

  // ---- A line's sheet. --------------------------------------------------
  function templateParts(l) {
    const t = l.template;
    const parts = [];
    const risks = ["strangers", "private", "acts"].filter((k) => t.risks[k]);
    parts.push(facts([
      ["Runs as", { workspace: "a workspace's job", personal: "a person's own job", live: "tools for the hub's agent, live" }[t.runs] || "an agent a conversation runs on"],
      ["Changes", (t.repositories || []).join(", ")],
      ["Loads as its person", (t.plugins || []).join(", ")],
      ["Covers", t.covers],
      ["Owner", t.owner],
      ["Model", t.model],
      ["Image", t.image],
      ["A run may spend", t.runUsd ? usd(t.runUsd) : ""],
      ["Its budget", t.windowUsd ? `${usd(t.windowUsd)} every ${per(t.windowHours)}; ${usd(t.spent)} spent in the last ${per(t.windowHours)}` : ""],
      ["A run lives", t.livesMinutes ? `${Math.round(t.livesMinutes)} minutes` : ""],
      ["Risks", risks.length ? `${risks.join(", ")}${risks.length === 3 ? ": every act that sends out waits for a person" : ""}` : "none"],
      ["Fits", (t.fits || []).join(", ")],
      ["Fence", t.fence],
      ["Live sessions in the window", live(l) || ""],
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
      else if (a) parts.push(el("p", "muted", `Asked ${when(a.at)}. They run on Graft's next turn.`));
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
        name.append(el("div", "mono", `${x.id}, ${x.level}`), el("div", "muted", x.description));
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
    const parts = [h, el("p", "lead", `${lineSub(l)} · ${usd(l.usd)} spent in ${plural(floor.days, "day")}`)];
    for (const a of attention(l)) parts.push(el("p", a.cls === "bad" ? "error" : "", `${a.why}: ${a.what}`));
    if (l.template) parts.push(...templateParts(l));
    else parts.push(el("p", "muted", "The program file no longer names this template. Its spend stays readable."));
    openSheet({ kind: "line", key }, parts);
    if (quiet) return;
    waited("line", t);
    event("sheet.open", { kind: "template" });
  }

  function openProgram() {
    const p = floor.program;
    const h = el("h3", "", `The ${p.name} program`);
    h.id = "sheet-title";
    const parts = [h, el("p", "lead", `The program file as Graft ${p.version} loaded it. Graft hosts conversations; it plans, approves, and lands nothing.`)];
    parts.push(facts([
      ["Sandboxes", p.sandbox], ["Forge", p.forge], ["Templates folder", p.templates], ["Models blueprint", p.models], ["Images blueprint", p.images],
      ["Sandbox price", p.sandboxHour !== undefined ? `${usd(p.sandboxHour)} an hour` : "not set: sandbox cost stays unknown"],
      ["Admins", grants(p.admins) || "nobody"],
      ["Unpriced tokens a turn may spend", p.limits.tokens ? p.limits.tokens.toLocaleString() : ""],
    ]));
    parts.push(el("h4", "", "Repositories a conversation may land in"), p.repositories.length ? bullets(p.repositories, (r) => r) : el("p", "muted", "None."));
    parts.push(el("h4", "", "Reached as a person, at the forge"), (p.owners || []).length ? bullets(p.owners, (o) => `Every repository under ${o}`) : el("p", "muted", "Only the repositories above."));
    if ((p.withheld || []).length) parts.push(el("h4", "", "Withheld from every sandbox"), bullets(p.withheld, (w) => w));
    openSheet({ kind: "program", key: "" }, parts);
    event("sheet.open", { kind: "program" });
  }

  // ---- The window, and loading. ------------------------------------------
  function render() {
    $("program").hidden = false;
    $("program").textContent = `${floor.program.name} program · ${floor.program.version}`;
    $("controls").hidden = false;
    $("floor").hidden = false;
    bench();
    ledger();
    lines();
  }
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

  let resizeTimer = 0;
  window.addEventListener("resize", () => {
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(() => { if (floor) ledger(); }, 150);
  });

  async function start() {
    const t = performance.now();
    try {
      const me = await api("/api/me");
      if (!me.admin) { $("outside").hidden = false; return; }
      await load();
    } catch (e) {
      shown(e);
      status(e.message);
      return;
    }
    waited("start", t);
    event("page.open", {});
    setInterval(() => {
      if (document.hidden) return;
      load().then(() => { if (sheetOf && sheetOf.kind === "line") openLine(sheetOf.key, true); }).catch((e) => { shown(e); status(e.message); });
    }, 20000);
  }
  start();
})();
