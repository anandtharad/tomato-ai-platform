"use strict";
const $ = (id) => document.getElementById(id);
const SVG = "http://www.w3.org/2000/svg";

// Everything shown comes from requests, so it only ever enters the page as text.
function el(tag, props = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (k === "class") n.className = v;
    else if (k === "style") n.style.cssText = v;
    else if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else n.setAttribute(k, v);
  }
  n.append(...kids.flat().filter((x) => x !== null && x !== undefined).map((x) => (x instanceof Node ? x : String(x))));
  return n;
}
function shape(tag, attrs, text) {
  const n = document.createElementNS(SVG, tag);
  for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
  if (text !== undefined) n.textContent = text;
  return n;
}

const int = new Intl.NumberFormat("en-IN");
const count = (n) => int.format(n || 0);
const pct = (a, b) => (b ? ((100 * a) / b).toFixed(a && (100 * a) / b < 10 ? 1 : 0) + "%" : "–");
function rupees(x) {
  if (!x) return "₹0";
  return "₹" + (x >= 100 ? int.format(Math.round(x)) : x >= 1 ? x.toFixed(2) : x.toPrecision(2).replace(/^(0\.0{5,}).*/, "$1…"));
}
const ms = (x) => (x === null || x === undefined ? "–" : x >= 10000 ? (x / 1000).toFixed(1) + " s" : x >= 1000 ? (x / 1000).toFixed(2) + " s" : Math.round(x) + " ms");
const clock = (d, long) => new Date(d).toLocaleString("en-IN", long ? { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false } : state.hours > 24 ? { day: "numeric", month: "short", hour: "2-digit", hour12: false } : { hour: "2-digit", minute: "2-digit", hour12: false });

const REASONS = {
  rate_limit_exceeded: "Over the key's requests per minute", budget_exceeded: "Team budget used up", token_budget_exceeded: "Team token budget used up",
  platform_spend_cap: "Platform daily cap reached", blocked_topic: "Blocked topic", all_providers_unavailable: "No provider available",
  provider_error: "Every provider failed", provider_timeout: "Every provider timed out", providers_rate_limited: "Every provider rate limited us",
  provider_rejected_request: "Provider rejected the request", provider_stream_interrupted: "Provider failed mid-reply", client_closed_request: "Caller hung up",
  schema_validation_failed: "Reply never matched the JSON schema", budget_unavailable: "Budgets could not be checked", pii_check_unavailable: "Strict privacy check was down",
  invalid_json_schema: "Caller's JSON schema was invalid", unsupported_combination: "No model supports the request", invalid_value: "Invalid request",
};
const reason = (c) => REASONS[c] || c.replaceAll("_", " ");
const BRANDS = { groq: "Groq", google: "Google", openai: "OpenAI", anthropic: "Anthropic", openrouter: "OpenRouter", together: "Together" };
const brand = (p) => BRANDS[p] || p;
const outcome = (o) => ({ ok: "answered", http_429: "rate limited", http_401: "key refused", http_402: "out of credit", http_403: "key refused", http_404: "model not found", http_500: "provider errors", http_502: "provider errors", http_503: "unavailable", chaos: "failed on purpose (chaos test)", shared: "shared another request's reply", timeout: "timed out", network: "connection failed", truncated: "reply cut short" }[o] || o.replace(/^http_/, "error ").replace(/^interrupted_/, "stopped mid-reply: ").replaceAll("_", " "));

const state = { hours: 24, tab: "requests", show: "" };

// Who is signed in. The server decides what they may do; this only hides what
// would be refused.
let me = null;
const can = (area) => !!me?.can.includes(area);
const only = (area, node) => (can(area) ? node() : null);

// Every page starts the same way: what it is, one line about it, what you can do.
const head = (title, sub, ...actions) => el("div", { class: "head" }, el("div", {}, el("h1", {}, title), sub ? el("p", {}, sub) : null), actions.some(Boolean) ? el("div", { class: "actions" }, actions.filter(Boolean)) : null);

// Forms open over the page. They live outside it, so a refresh cannot empty one.
let sheet = null;
function openForm(title, sub, ...body) {
  closeForm();
  sheet = el("dialog", { "aria-label": title, onclick: (e) => { if (e.target === sheet) closeForm(); }, onclose: () => closeForm() },
    el("div", { class: "bar-head" }, el("h2", {}, title), el("button", { type: "button", class: "close", "aria-label": "Close", onclick: () => closeForm() }, "×")), sub ? el("p", { class: "sub" }, sub) : null, ...body, el("p", { class: "oops", role: "alert", hidden: "" }));
  document.body.append(sheet);
  sheet.showModal();
}
function closeForm() { const d = sheet; sheet = null; d?.remove(); }

async function get(path, send) {
  const r = await fetch("api/" + path, send && { method: send.method || "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(send.body) });
  if (r.status === 401) { signedOut(); throw new Error("Sign in to continue."); }
  if (r.status === 403) await sameUser();
  const body = await r.json().catch(() => ({ error: "The server did not answer properly." }));
  if (!r.ok) throw new Error(body.error);
  return body;
}
// Signing in as somebody else in another tab replaces the session here too, so a refusal
// may mean that this page still shows the first person.
async function sameUser() {
  if (!me) return;
  const now = await fetch("api/me").then((r) => (r.ok ? r.json() : null)).catch(() => null);
  if (now && now.email !== me.email) { sessionStorage.setItem("switched", now.name); location.reload(); await new Promise(() => {}); }
}
document.addEventListener("visibilitychange", () => { if (!document.hidden) sameUser(); });

// ── tooltip ──
function tip(evt, title, rows) {
  const t = $("tip");
  t.replaceChildren(el("div", {}, title), ...rows.map(([v, l, c]) => el("div", {}, c ? el("i", { style: `background:${c}` }) : null, el("b", {}, v), l)));
  t.hidden = false;
  const w = t.offsetWidth, h = t.offsetHeight;
  t.style.left = Math.max(8, Math.min(innerWidth - w - 8, evt.clientX + 14)) + "px";
  t.style.top = (evt.clientY + h + 24 > innerHeight ? evt.clientY - h - 12 : evt.clientY + 14) + "px";
}
const untip = () => ($("tip").hidden = true);

// ── time charts ──
function niceMax(x) {
  if (x <= 0) return 1;
  const p = 10 ** Math.floor(Math.log10(x));
  return [1, 2, 4, 5, 10].map((m) => m * p).find((m) => m >= x);
}
function timeChart(box, data, series, opts) {
  const legend = series.length > 1 ? el("div", { class: "legend" }, series.map((k) => el("span", {}, el("i", { style: `background:${k.color}` }), k.name))) : null;
  box.replaceChildren(...[legend].filter(Boolean));
  const W = box.clientWidth, H = box.clientHeight - (legend ? legend.offsetHeight + 4 : 0), L = 52, R = 10, T = 10, B = 24, n = 60;
  const by = new Map(data.series.map((s) => [s.bucket, s]));
  const val = (s, k) => (k.of ? k.of(s) : s[k.key]) || 0;
  const tops = data.series.map((s) => (opts.bars ? series.reduce((a, k) => a + val(s, k), 0) : Math.max(...series.map((k) => val(s, k)))));
  const max = Math.max(opts.whole ? 4 : 0, niceMax(Math.max(...tops, 0)));
  const x = (i) => L + ((i + 0.5) * (W - L - R)) / n, y = (v) => T + (H - T - B) * (1 - v / max);
  const start = new Date(data.start).getTime(), when = (i) => start + i * data.step * 1000;
  const svg = shape("svg", { viewBox: `0 0 ${W} ${H}`, role: "img", tabindex: "0", "aria-label": opts.label });
  for (let i = 0; i <= 4; i++) {
    const v = (max * i) / 4;
    svg.append(shape("line", { x1: L, x2: W - R, y1: y(v), y2: y(v), stroke: "var(--line)", "stroke-width": i ? 1 : 2 }), shape("text", { x: L - 8, y: y(v) + 4, "text-anchor": "end" }, opts.format(v)));
  }
  const ticks = W < 420 ? 3 : 5;
  for (let i = 0; i < ticks; i++) {
    const b = Math.round((i * (n - 1)) / (ticks - 1));
    svg.append(shape("text", { x: x(b), y: H - 6, "text-anchor": i === 0 ? "start" : i === ticks - 1 ? "end" : "middle" }, clock(when(b))));
  }
  if (opts.bars) {
    const w = Math.max(2, Math.min(24, (W - L - R) / n - 2));
    for (const [i, s] of by) {
      let base = y(0);
      series.forEach((k) => {
        const h = y(0) - y(val(s, k));
        if (h <= 0) return;
        const top = base - Math.max(h, 2); // a single failure must still be visible
        svg.append(shape("rect", { x: x(i) - w / 2, y: top, width: w, height: base - top, rx: Math.min(2, w / 3), fill: k.color }));
        base = top - 1;
      });
    }
  } else {
    for (const k of series) {
      let d = "", prev = -9;
      for (let i = 0; i < n; i++) {
        const v = by.get(i)?.[k.key];
        if (v === null || v === undefined) continue;
        d += (prev === i - 1 ? "L" : "M") + x(i) + "," + y(v); // quiet periods are gaps, not zeros
        if (by.get(i - 1)?.[k.key] == null && by.get(i + 1)?.[k.key] == null) svg.append(shape("circle", { cx: x(i), cy: y(v), r: 4, fill: k.color, stroke: "var(--surface)", "stroke-width": 2 }));
        prev = i;
      }
      svg.append(shape("path", { d, fill: "none", stroke: k.color, "stroke-width": 2.5, "stroke-linejoin": "round", "stroke-linecap": "round" }));
    }
  }
  const hair = shape("line", { y1: T, y2: H - B, stroke: "var(--ink-2)", visibility: "hidden" });
  svg.append(hair);
  let at = n - 1;
  const show = (i, e) => {
    at = Math.max(0, Math.min(n - 1, i));
    hair.setAttribute("x1", x(at)); hair.setAttribute("x2", x(at)); hair.setAttribute("visibility", "visible");
    const s = by.get(at);
    tip(e, clock(when(at)) + " – " + clock(when(at + 1)), s ? opts.rows(s) : [["No requests", ""]]);
  };
  const off = () => { untip(); hair.setAttribute("visibility", "hidden"); };
  svg.addEventListener("pointermove", (e) => show(Math.floor(((e.clientX - svg.getBoundingClientRect().left - L) / (W - L - R)) * n), e));
  svg.addEventListener("pointerleave", off);
  svg.addEventListener("blur", off);
  svg.addEventListener("keydown", (e) => {
    const move = { ArrowLeft: -1, ArrowRight: 1 }[e.key];
    if (!move) return;
    e.preventDefault();
    const r = svg.getBoundingClientRect();
    show(at + move, { clientX: r.left + x(Math.max(0, Math.min(n - 1, at + move))), clientY: r.top + 20 });
  });
  svg.style.height = H + "px";
  if (box.dataset.shown !== state.tab) { svg.setAttribute("class", "draw"); box.dataset.shown = state.tab; }
  box.append(svg);
}

const table = (node, heads, rows, none) => node.replaceChildren(
  ...(rows.length ? [el("thead", {}, el("tr", {}, heads.map(([h, num]) => el("th", num ? { class: "num" } : {}, h)))), el("tbody", {}, rows)] : [el("tbody", {}, el("tr", {}, el("td", { class: "none" }, none)))]));
const num = (x) => el("td", { class: "num" }, x);

// ── overview ──
const COLORS = { ai: "var(--s1)", saved: "var(--s2)", bad: "var(--s3)", near: "var(--warn)" };
const share = (a, b) => { const p = b ? (100 * a) / b : 0; if (a && p < 0.1) return "under 0.1%"; return (a < b && p > 99.9 ? "99.9" : p.toFixed(p % 1 && p < 99.95 ? 1 : 0)) + "%"; };

function headline(d) {
  const t = d.totals[0], fair = t.requests - t.refused, hits = t.cache_exact + t.cache_similar + t.cache_shared;
  const resting = [...new Set((d.health || []).flatMap((g) => g.models.filter((m) => m.breaker === "open").map((m) => m.model)))];
  const span = { 1: "the last hour", 6: "the last 6 hours", 24: "the last 24 hours", 168: "the last 7 days" }[state.hours];
  if (!t.requests) { $("headline").textContent = "No requests yet"; $("headline-sub").textContent = `Nothing has come through in ${span}. Send a request and it appears here within seconds.`; return; }
  $("headline").textContent = resting.length ? `${resting.length === 1 ? resting[0] + " is" : resting.length + " models are"} resting after failures` : `${share(fair - t.failed, fair)} of requests were answered`;
  const facts = [t.rescued ? `${count(t.rescued)} were rescued by another model when a provider failed` : null, hits ? `${count(hits)} were answered from the cache for free` : null].filter(Boolean);
  $("headline-sub").textContent = `In ${span}, ${facts.join(" and ") || "no provider failed and nothing was asked twice"}.`;
}

// Ribbons run from all requests on the left to whoever answered them on the
// right, with a few dots travelling along each: more dots, more traffic.
const calm = matchMedia("(prefers-reduced-motion: reduce)").matches;
const COOL = [["#2f6bff", "#8b5cf6"], ["#12a5e8", "#2f6bff"], ["#6a5cff", "#c45cf0"], ["#3d8bff", "#19c2d8"]];
function ribbon(svg, id, colors, x0, a0, a1, x1, b0, b1, dots) {
  const m = (x0 + x1) / 2, g = shape("linearGradient", { id, gradientUnits: "userSpaceOnUse", x1: x0, x2: x1, y1: 0, y2: 0 });
  colors.forEach((c, i) => g.append(shape("stop", { offset: i / (colors.length - 1), "stop-color": c })));
  svg.append(g, shape("path", { fill: `url(#${id})`, d: `M${x0} ${a0}C${m} ${a0} ${m} ${b0} ${x1} ${b0}V${b1}C${m} ${b1} ${m} ${a1} ${x0} ${a1}Z` }));
  if (calm) return;
  const a = (a0 + a1) / 2, b = (b0 + b1) / 2, r = Math.max(1.4, Math.min(3, (b1 - b0) / 3));
  for (let i = 0; i < dots; i++) {
    const c = shape("circle", { r, fill: "#fff" }), time = 3.4 + (i % 3) * 0.7;
    c.append(shape("animateMotion", { dur: time + "s", begin: -(time * i) / dots + "s", repeatCount: "indefinite", path: `M${x0} ${a}C${m} ${a} ${m} ${b} ${x1} ${b}` }));
    svg.append(c);
  }
}
let flowed = "";
function flow(d) {
  const t = d.totals[0], hits = t.cache_exact + t.cache_similar + t.cache_shared, by = new Map(), tries = new Map();
  for (const m of d.models) { const p = by.get(m.provider) || { n: 0, spend: 0, models: 0 }; p.n += m.requests; p.spend += m.spend; p.models++; by.set(m.provider, p); }
  for (const a of d.attempts) tries.set(a.provider, (tries.get(a.provider) || 0) + a.n);
  const rows = [...by].sort((a, b) => b[1].n - a[1].n).map(([name, p], i) => ({ name: brand(name), n: p.n, colors: COOL[i % 4], note: `${rupees(p.spend)}, ${p.models} model${p.models === 1 ? "" : "s"}`, warn: tries.get(name) ? `Failed ${count(tries.get(name))} times on the way` : null }));
  if (hits) rows.unshift({ name: "Cache", n: hits, colors: ["#0f9d74", "#9bd13c"], note: `Free, saved ${rupees(t.saved)}` });
  if (t.refused) rows.push({ name: "Refused", n: t.refused, colors: ["#8a8a94", "#b9b9c2"], note: "By a limit or policy" });
  if (t.failed) rows.push({ name: "Failed", n: t.failed, colors: ["#ff9a3d", "#e5484d"], note: "Every model tried" });
  const sig = JSON.stringify(rows) + $("flow").clientWidth;
  if (sig === flowed && $("flow").firstChild) return; // nothing new, so let the dots run on
  const first = !flowed;
  flowed = sig;
  if (!rows.length) return $("flow").replaceChildren(el("p", { class: "none" }, "This fills in with the first request."));
  const total = rows.reduce((a, r) => a + r.n, 0), H = rows.map((r) => (r.warn ? 76 : 58)), tall = H.reduce((a, b) => a + b, 0);
  const svg = shape("svg", { role: "img", class: first ? "draw" : "", "aria-label": rows.map((r) => `${r.name} ${r.n}`).join(", ") });
  $("flow").replaceChildren(el("div", { class: "flow", style: `height:${tall}px` }, el("div", { class: "from" }, el("b", {}, count(t.requests)), "requests"), svg,
    el("ul", {}, rows.map((r, i) => el("li", { style: `height:${H[i]}px` }, el("b", {}, `${r.name} ${count(r.n)}`), el("span", {}, `${share(r.n, total)}. ${r.note}`), r.warn ? el("em", {}, r.warn) : null)))));
  // Widths follow the counts, but nothing gets so thin that it disappears.
  const W = svg.clientWidth, w = rows.map((r) => Math.max(3, (tall * 0.52 * r.n) / total));
  svg.setAttribute("viewBox", `0 0 ${W} ${tall}`);
  let left = (tall - w.reduce((a, b) => a + b, 0)) / 2, right = 0;
  rows.forEach((r, i) => {
    const mid = right + H[i] / 2, h = Math.min(w[i], H[i] - 12);
    ribbon(svg, "rb" + i, r.colors, 0, left, left + w[i], W, mid - h / 2, mid + h / 2, r.n / total > 0.3 ? 6 : r.n / total > 0.08 ? 3 : 1);
    left += w[i] + 0.8; right += H[i];
  });
}

function wait(t) {
  if (t.p50 === null) return $("wait").replaceChildren(el("p", { class: "none" }, "No request has been answered in this period."));
  const top = t.p95, lane = (label, all, ours) => [el("span", {}, label), el("div", { class: "lane", style: `width:${Math.max(6, (100 * all) / top)}%` }, el("i", { style: `width:${Math.max(0.6, (100 * ours) / all)}%` }), el("i", { style: "flex:1" })), el("b", {}, ms(all))];
  $("wait").replaceChildren(el("p", { class: "sub" }, `Of a typical ${ms(t.p50)}, this platform adds ${ms(t.overhead_p50)}. The rest is the AI model writing its reply${t.ttft ? `, whose first words arrive after ${ms(t.ttft)}` : ""}.`),
    el("div", { class: "wait" }, lane("Typical", t.p50, t.overhead_p50), lane("Slowest 1 in 20", t.p95, t.overhead_p95)),
    el("p", { class: "keys" }, el("span", {}, el("i", { style: "background:var(--ours)" }), `This platform, ${ms(t.overhead_p50)} typically and ${ms(t.overhead_p95)} at worst for 19 in 20`), el("span", {}, el("i", { style: "background:var(--s1)" }), "AI model")));
}

function money(t) {
  const full = t.spend + t.saved;
  $("money").replaceChildren(el("p", { class: "big" }, rupees(t.spend), el("small", {}, " spent")), el("p", { class: "muted", style: "margin:0 0 14px" }, `${count(t.tokens)} tokens. ${t.requests ? rupees((1000 * t.spend) / t.requests) : "₹0"} per 1,000 requests.`),
    el("p", { class: "big save" }, rupees(t.saved), el("small", {}, " saved by the cache")), el("p", { class: "muted", style: "margin:0" }, full ? `${share(t.saved, full)} off the bill. ${count(t.cache_exact)} repeats, ${count(t.cache_similar)} rewordings and ${count(t.cache_shared)} asked at the same moment.` : "Nothing to save yet."));
}

function teams(rows) {
  const top = Math.max(...rows.map((r) => r.spend || 0), 1e-12);
  table($("teams"), [["Team"], ["Spend"], ["Budget this month"], ["Requests", 1], ["From cache", 1], ["Failed", 1], ["Slow end", 1]], rows.map((r) => {
    let budget = el("span", { class: "muted" }, "No limit");
    if (r.budget_micro >= 0 && r.budget_micro !== null && r.budget_micro !== undefined) {
      const cap = r.budget_micro / 1e6, used = r.month_spend || 0, part = cap ? used / cap : 1;
      budget = el("span", {}, el("span", { class: "meter" + (part >= 1 ? " over" : part >= 0.8 ? " high" : "") }, el("span", { style: `width:${Math.min(100, part * 100)}%` })), `${part > 0 && part < 0.01 ? "under 1" : Math.round(part * 100)}% of ${rupees(cap)}`);
    }
    return el("tr", {}, el("td", {}, el("a", { href: r.team_id ? "#team-" + r.team_id : "#traces", onclick: () => { if (!r.team_id) $("f-q").value = r.team; } }, r.team)),
      el("td", {}, el("div", { class: "bar" }, el("span", { style: `width:${(96 * (r.spend || 0)) / top}px` }), rupees(r.spend))),
      el("td", {}, budget), num(count(r.requests)), num(r.asked ? pct(r.hits, r.asked) : "–"), num(pct(r.failed, r.requests)), num(ms(r.p95)));
  }), "No team has sent a request in this period.");
}

function models(d) {
  const all = new Map();
  for (const g of d.health || []) for (const m of g.models) {
    const k = m.provider + " " + m.model, row = all.get(k) || { ...m, open: 0, half: 0, seen: 0 };
    row.seen++; row.open += m.breaker === "open"; row.half += m.breaker === "half_open";
    all.set(k, row);
  }
  for (const m of d.models) { const k = m.provider + " " + m.model; all.set(k, { ...(all.get(k) || { ...m, seen: 0 }), use: m }); }
  const fails = new Map();
  for (const a of d.attempts) { const k = a.provider + " " + a.model; fails.set(k, [...(fails.get(k) || []), a]); }
  const busy = ([k, m]) => m.use || m.open || m.half || fails.has(k);
  const rows = [...all.entries()].filter(busy).sort((a, b) => (b[1].use?.requests || 0) - (a[1].use?.requests || 0) || a[0].localeCompare(b[0])), idle = [...all.entries()].filter((x) => !busy(x));
  table($("models"), [["Model"], ["State"], ["Answered", 1], ["First words", 1], ["Slowest 1 in 20", 1], ["Spend", 1], ["Failed tries, picked up by another model"]], rows.map(([k, m]) => {
    const [cls, label] = !m.seen ? ["idle", "Not reporting"] : m.open ? ["bad", m.open < m.seen ? `Resting on ${m.open} of ${m.seen} gateways` : "Resting"] : m.half ? ["warn", "Being retried"] : ["", "Healthy"];
    const f = fails.get(k) || [];
    return el("tr", {}, el("td", {}, el("b", {}, m.model), el("small", {}, brand(m.provider))), el("td", {}, el("span", { class: "state " + cls }, label)),
      num(count(m.use?.requests)), num(ms(m.use?.ttft)), num(ms(m.use?.p95)), num(m.use ? rupees(m.use.spend) : "–"),
      el("td", { class: f.length ? "wrap" : "muted" }, f.length ? f.slice(0, 3).map((a) => `${count(a.n)} ${outcome(a.outcome)}`).join(", ") : "None"));
  }), "No model has been used in this period.");
  $("idle").textContent = idle.length ? `${idle.length} more ${idle.length === 1 ? "is" : "are"} ready but unused: ${idle.map(([, m]) => m.model).join(", ")}. A model rests for a while after repeated failures, and traffic goes round it.` : "A model rests for a while after repeated failures, and traffic goes round it.";
}

function bars(node, rows, label, none) {
  if (!rows.length) return node.replaceChildren(el("p", { class: "none" }, none));
  const top = Math.max(...rows.map((r) => r.n));
  node.replaceChildren(el("div", { class: "scroll" }, el("table", {}, el("tbody", {}, rows.map((r) => el("tr", {}, el("td", {}, label(r)), el("td", {}, el("div", { class: "bar" }, el("span", { style: `width:${(150 * r.n) / top}px` }), count(r.n)))))))));
}
const KINDS = { PHONE: "Phone numbers", EMAIL: "Email addresses", AADHAAR: "Aadhaar numbers", PAN: "PAN numbers", UPI: "UPI IDs", CARD: "Card numbers", GSTIN: "GST numbers", PERSON: "Names", ADDRESS: "Postal addresses", DOB: "Dates of birth", ACCOUNT: "Bank accounts", SECRET: "OTPs and passwords", ID: "Other IDs" };

let last = null;
function drawChart() {
  if (!last || $("overview").hidden) return; // a hidden chart has no size to draw to
  document.querySelectorAll("#tabs button").forEach((b) => b.setAttribute("aria-pressed", String(b.dataset.tab === state.tab)));
  const lost = (s) => s.failed + s.refused, ai = (s) => Math.max(0, s.requests - (s.cached || 0) - lost(s));
  const each = { 1: "minute", 6: "6 minutes", 24: "24 minutes", 168: "2.8 hours" }[state.hours];
  if (state.tab === "requests") timeChart($("chart"), last, [{ of: ai, name: "Answered by a model", color: COLORS.ai }, { key: "cached", name: "From the cache", color: COLORS.saved }, { of: lost, name: "Refused or failed", color: COLORS.bad }],
    { bars: true, whole: true, label: `Requests every ${each}`, format: (v) => (v >= 10000 ? v / 1000 + "K" : count(v)), rows: (s) => [[count(ai(s)), "answered by a model", COLORS.ai], [count(s.cached), "from the cache", COLORS.saved], [count(lost(s)), "refused or failed", COLORS.bad]] });
  else if (state.tab === "time") timeChart($("chart"), last, [{ key: "p50", name: "Typical", color: COLORS.ai }, { key: "p95", name: "Slowest 1 in 20", color: COLORS.near }],
    { label: "Response time, start to finish", format: (v) => (v === 0 ? "0" : v >= 1000 ? +(v / 1000).toFixed(2) + " s" : +v.toFixed(1) + " ms"), rows: (s) => [[ms(s.p95), "slowest 1 in 20", COLORS.near], [ms(s.p50), "typical", COLORS.ai]] });
  else timeChart($("chart"), last, [{ key: "spend", name: "Spend", color: COLORS.ai }], { bars: true, label: `Spend every ${each}`, format: (v) => (v ? rupees(v) : "₹0"), rows: (s) => [[rupees(s.spend), "spent", COLORS.ai], [count(s.requests), "requests"]] });
}
async function overview() {
  const d = await get("overview?hours=" + state.hours), t = d.totals[0];
  last = d;
  headline(d); $("alerts").hidden = !d.alerts?.length;
  $("alerts").replaceChildren(...(d.alerts || []).map((a) => el("li", {}, el("span", { class: "state " + a.level }, a.text), el("small", {}, " Since " + clock(a.since)))));
  flow(d); wait(t); money(t); drawChart(); teams(d.teams); models(d);
  bars($("pii"), d.pii, (r) => KINDS[r.kind] || r.kind, "None found in this period.");
  bars($("refusals"), d.refusals, (r) => reason(r.error_type), "Every request was answered.");
  const dropped = (d.health || []).reduce((n, g) => n + g.traces_dropped, 0), q = d.queue, gates = (d.health || []).length;
  $("queue").textContent = [`${gates} gateway${gates === 1 ? "" : "s"} running.`,
    q.waiting === null ? "The queue of records is not answering." : q.waiting ? `${count(q.waiting)} records are waiting to be stored, the oldest for ${Math.round(q.oldest_seconds)} s.` : "Every request is on record.",
    dropped ? `${count(dropped)} records were dropped since the gateways started.` : null,
    t.estimated ? `Usage was estimated for ${count(t.estimated)} requests because the provider sent none.` : null].filter(Boolean).join(" ");
  const pick = $("f-provider"), names = [...new Set((d.health || []).flatMap((g) => g.models.map((m) => m.provider)))].sort();
  if (pick.options.length !== names.length + 1) pick.replaceChildren(el("option", { value: "" }, "Any provider"), ...names.map((n) => el("option", { value: n }, brand(n))));
}

// ── requests ──
function verdictOf(t) {
  if (t.partial && t.status === 200) return ["bad", reason(t.error_type)];
  if (t.status === 200) return ["exact", "similar", "shared"].includes(t.cache) ? ["saved", "From the cache"] : t.fallbacks ? ["near", "Rescued"] : ["", "Answered"];
  return [t.status >= 500 ? "bad" : t.status === 499 ? "" : "near", reason(t.error_type)];
}
const tag = (t) => { const [cls, label] = verdictOf(t); return el("span", { class: "tag " + cls, title: label }, label); };
const SHOW = [["", "Everything"], ["fallback", "Rescued"], ["cache", "From the cache"], ["failed", "Failed"], ["refused", "Refused"], ["pii", "Personal data hidden"], ["repaired", "JSON repaired"]];
function requestRow(t) {
  const at = new Date(t.ts).toLocaleTimeString("en-IN", { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false });
  return el("a", { class: "req", href: "#trace-" + t.request_id }, el("time", {}, at), el("div", {}, el("b", {}, t.asked ? marked(t.asked) : el("span", { class: "muted" }, "Text no longer kept")), el("small", {}, [t.team, t.model].filter(Boolean).join(", "))),
    tag(t), el("span", { class: "took" }, ms(t.latency_ms)), el("span", { class: "cost" }, rupees(t.cost)));
}
async function traces() {
  $("chips").replaceChildren(...SHOW.map(([k, name]) => el("button", { type: "button", role: "radio", "aria-checked": String(state.show === k), onclick: () => { state.show = k; refresh(true); } }, name)));
  const rows = await get("traces?" + new URLSearchParams({ show: state.show, provider: $("f-provider").value, q: $("f-q").value.trim() }));
  $("traces-note").textContent = rows.length === 100 ? "The latest 100, newest first. Open one to see what was said, what it cost and which models were tried." : `${rows.length} match${rows.length === 1 ? "es" : ""}, newest first.`;
  const out = [];
  let day = "";
  for (const t of rows) {
    const d = new Date(t.ts).toLocaleDateString("en-IN", { weekday: "long", day: "numeric", month: "long" });
    if (d !== day) out.push(el("p", { class: "day" }, (day = d)));
    out.push(requestRow(t));
  }
  $("trace-list").replaceChildren(...(out.length ? out : [el("p", { class: "none" }, "Nothing matches. Try Everything, or clear the search.")]));
}

const pretty = (s) => { try { return JSON.stringify(JSON.parse(s), null, 2); } catch { return s; } };
// Placeholders such as [PHONE_1] are marked so it is plain what was hidden.
function marked(text) {
  return String(text).split(/(\[[A-Z]+_\d+\])/).map((p, i) => (i % 2 ? el("mark", {}, p) : p));
}
function messages(raw) {
  const shown = (who, text) => (state.raw || !["assistant", "tool"].includes(who) ? el("pre", {}, marked(text)) : replyView(text));
  const line = (who, text) => el("div", { class: who }, el("span", {}, { system: "Instructions", developer: "Instructions", user: "Asked", assistant: "Earlier reply", tool: "Tool result", input: "Input" }[who] || who), shown(who, text));
  let list;
  try { list = JSON.parse(raw); } catch { return [line("input", raw)]; }
  return list.map((m) => {
    const body = typeof m.content === "string" ? m.content : Array.isArray(m.content) ? m.content.map((p) => p.text || `[${p.type}]`).join("\n") : "";
    const calls = (m.tool_calls || []).map((c) => `${c.function.name}(${c.function.arguments})`).join("\n");
    return line(m.role, [body, calls].filter(Boolean).join("\n"));
  });
}
function waterfall(t) {
  const total = Math.max(t.latency_ms, ...[t.attempts.reduce((a, x) => a + x.ms, 0)], 1);
  let at = Math.max(0, t.latency_ms - t.attempts.reduce((a, x) => a + x.ms, 0));
  if (t.stream) at = Math.min(at, t.overhead_us / 1000);
  return el("div", { class: "fall" }, t.attempts.flatMap((a, i) => {
    // A streamed answer's attempt is timed to its first token; the rest is reading.
    const len = t.stream && i === t.attempts.length - 1 && a.outcome === "ok" ? Math.max(a.ms, t.latency_ms - at) : a.ms;
    const bar = el("span", { class: ["ok", "shared"].includes(a.outcome) ? "" : "bad", style: `left:${Math.min(99, (100 * at) / total)}%;width:${Math.max(0, Math.min(100 - (100 * at) / total, (100 * len) / total))}%` });
    at += len;
    return [el("b", {}, a.model, el("small", {}, brand(a.provider))), el("div", { class: "lane" }, bar), el("span", {}, `${ms(len)}, ${outcome(a.outcome)}`)];
  }));
}
async function detail(id) {
  const t = await get("traces/" + encodeURIComponent(id));
  const fact = (k, v) => el("div", {}, el("dt", {}, k), el("dd", {}, v));
  const run = t.conversation_id ? await get("traces?conversation=" + encodeURIComponent(t.conversation_id)) : [];
  let asked = "";
  try { asked = JSON.parse(t.input).filter((m) => m.role === "user" && typeof m.content === "string").at(-1)?.content || ""; } catch { /* cut short when stored */ }
  const title = asked.length > 110 ? asked.replace(/\s+/g, " ").slice(0, 110).replace(/\[[A-Z]*_?\d*$/, "") + "…" : asked.replace(/\s+/g, " "); // never half a placeholder
  const old = Date.now() - new Date(t.ts) > 3 * 864e5;
  // replaceChildren would print a null as text, so absent sections are filtered out.
  $("detail").replaceChildren(...[
    el("a", { href: "#traces", class: "back" }, "← All requests"),
    head(title ? marked(title) : "Request", `${t.team}, ${clock(t.ts, true)}`, tag(t)),
    el("section", { class: "card" }, el("h2", {}, t.attempts.length ? "What happened" : t.cache_score || t.cache === "shared" ? "Answered from the cache, so no AI provider was called" : "Stopped before any AI provider was called"), t.attempts.length ? waterfall(t) : null),
    why(t),
    el("div", { class: "split" },
      el("section", {}, el("div", { class: "bar-head" }, el("h2", {}, "The conversation"), t.input ? el("button", { type: "button", class: "act", id: "raw", "aria-pressed": String(!!state.raw), onclick: () => { state.raw = !state.raw; refresh(true); } }, state.raw ? "Show formatted" : "Show raw text") : null), el("p", { class: "sub" }, "As the model saw it, with personal data replaced"), t.input ? el("div", { class: "talk" }, messages(t.input), t.output ? el("div", {}, el("span", {}, "Reply"), state.raw ? el("pre", {}, marked(t.output)) : replyView(t.output)) : null, t.settings ? el("details", {}, el("summary", {}, "Tools and settings sent with it"), el("pre", {}, marked(pretty(t.settings)))) : null) : el("p", { class: "none" }, old ? "Prompts and replies are deleted after 3 days." : "The text of this request was not recorded.")),
      el("section", {}, el("h2", {}, "Details"),
        el("dl", { class: "facts" }, fact("Cost", rupees(t.cost) + (t.usage_estimated ? " (estimated)" : "")), t.saved ? fact("Saved", rupees(t.saved)) : null, fact("Total time", ms(t.latency_ms)), t.ttft_ms ? fact("First words", ms(t.ttft_ms)) : null, fact("Added by us", (t.overhead_us / 1000).toFixed(1) + " ms"),
          fact("Tokens", `${count(t.prompt_tokens)} in, ${count(t.completion_tokens)} out`), fact("Asked for", t.requested_model), fact("Routing", t.policy + (t.ranked ? ", from this prompt's test results" : "")), t.schema_repaired ? fact("JSON", "Repaired once") : null,
          fact("Hidden", Object.entries(t.pii).map(([k, n]) => `${n} × ${(KINDS[k] || k).toLowerCase()}`).join(", ") || "Nothing"),
          t.cache ? fact("Cache", { exact: "Same question asked before", similar: `Judged the same question, ${Math.floor(t.cache_score * 100)}% sure`, miss: "Nothing to reuse", shared: "Watched the reply to the same question, asked moments before" }[t.cache]) : null, t.cache_question ? fact("Earlier question", marked(t.cache_question)) : null,
          t.experiment ? fact("Experiment", el("a", { href: "#experiment-" + t.experiment }, `${t.experiment}, ${{ a: "as usual", b: "model on trial", shadow: "shadow copy" }[t.arm]}`)) : null,
          t.breaker_skipped.length ? fact("Skipped, resting", t.breaker_skipped.join(", ")) : null, t.chaos ? fact("Chaos test", t.chaos) : null, t.prompt ? fact("Prompt", el("a", { href: "#prompt-" + t.prompt.split("@")[0] }, t.prompt.replace("@", " version "))) : null,
          t.ledger?.length ? fact("In the ledger", el("span", {}, t.ledger.map((l) => el("span", { class: "entry" }, { settled: l.kind === "cached" ? "Free, from the cache" : `${rupees(l.charged)} for ${l.model}`, estimated: `${rupees(l.charged)} for ${l.model}, counted by us`, released: `Nothing for ${l.model}, which refused`, open: `${l.model}, still running`, unresolved: `${l.model}: unclear, charged ${rupees(l.charged)} of at most ${rupees(l.most)}` }[l.state])))) : null,
          fact("Request id", t.request_id), fact("Settings", "Version " + t.config_version)))),
    run.length > 1 ? el("section", {}, el("h2", {}, "The whole conversation"), el("p", { class: "sub" }, `${run.length} calls, ${rupees(run.reduce((a, r) => a + r.cost, 0))}, ${ms(run.reduce((a, r) => a + r.latency_ms, 0))} in total`), run.reverse().map(requestRow)) : null].filter(Boolean));
}

// Why the cache did not answer, in words. The keys are what the gateway writes down.
const NOT_CACHED = { tools: "it can use tools, which read live data and act", "several choices": "it asked for several answers", temperature: "it asked for variety", personal: "the answer is about the caller's own affairs, and the next person to ask is owed another", off: "the caller switched it off", "off for the team": "it is off for this team",
  "pinned model": "one model was asked for, with no stand-in", chaos: "it was a chaos test", "no question": "it does not end with a question" };
const NOT_SAME = { "numbers or quotes": "they name different numbers or quotes", names: "they name different people or things", "word order": "the same words in another order can mean something else", negation: "one says no where the other does not", opposites: "they ask for opposite or rival things", "one word replaced": "the word that differs changes the question", "a detail only one has": "one of them has a detail that the other lacks",
  "not sure enough": "we were not sure enough that they mean the same", "no time to compare": "there was no time to compare them" };
const STATE = { closed: "Working", open: "Resting", half_open: "Being tried again" };
function why(t) {
  const w = t.why || {}, all = w.models || [], used = t.attempts.map((a) => a.model), lines = [];
  if (w.cache_skip) lines.push(`The cache was not asked, because ${NOT_CACHED[w.cache_skip] || w.cache_skip}.`);
  if (w.refused) lines.push(el("span", {}, w.closest ? ["The closest earlier question was ", el("b", {}, marked(w.closest)), ". Its answer was not reused: "] : "The closest earlier question was not reused: ", `${NOT_SAME[w.refused] || w.refused}${w.sure ? `, at ${Math.floor(100 * w.sure)}%` : ""}.`));
  if (all.length && used.length) {
    const named = all[0].model === t.requested_model, tested = all.some((m) => m.cases), first = all.findIndex((m) => used.includes(m.model));
    lines.push(t.arm === "b" ? "The model on trial came first, as an experiment put this caller there." : named ? "The caller named this model, so it came first." : `The order follows the policy “${t.policy}”${tested ? ", applied to how well each model does this prompt" : ""}, and then changes provider at each step.`);
    if (first > 0) lines.push(`${all.slice(0, first).map((m) => m.model).join(" and ")} came before ${all[first].model}, but could not be asked.`);
  }
  if (!lines.length) return null;
  const list = el("table");
  if (all.length && used.length) table(list, [["Models in the order considered"], ["State then"], ...(all.some((m) => m.cases) ? [["Right on this prompt", 1]] : []), ["First words", 1], ["Price of 1M tokens", 1]], all.map((m) => el("tr", {}, el("td", {}, el("b", {}, m.model), used.includes(m.model) ? el("small", {}, m.model === t.model ? "Answered" : "Asked") : null), el("td", {}, STATE[m.state] || m.state),
    ...(all.some((x) => x.cases) ? [num(m.cases ? `${pct(m.right || 0, m.cases)} of ${m.cases}` : "Not tested")] : []), num(ms(m.ttft_ms)), num(rupees(m.price_micro / 1e6)))), "");
  return el("section", { class: "card" }, el("h2", {}, "Why"), lines.map((l) => el("p", {}, l)), all.length && used.length ? el("div", { class: "scroll" }, list) : null);
}

// ── routing ──
// Each page: which tab it belongs to, how to load it, and whether it refreshes itself.
const PAGES = {
  overview: { tab: "overview", load: overview, live: true },
  traces: { tab: "traces", load: traces, live: true },
  detail: { tab: "traces", load: detail, prefix: "trace-" },
};
function here() {
  const h = decodeURIComponent(location.hash.slice(1));
  for (const [view, p] of Object.entries(PAGES)) if (p.prefix && h.startsWith(p.prefix)) return [view, h.slice(p.prefix.length)];
  const named = Object.entries(PAGES).find(([view, p]) => !p.prefix && (p.hash || view) === h);
  return [named ? named[0] : "overview", ""];
}
let turn = 0;
async function refresh(quiet) {
  const mine = ++turn, [view, id] = here(), page = PAGES[view];
  for (const v of Object.keys(PAGES)) $(v).hidden = v !== view;
  document.querySelectorAll("nav a").forEach((a) => (a.hash === "#" + page.tab ? a.setAttribute("aria-current", "page") : a.removeAttribute("aria-current")));
  document.querySelectorAll(".range button").forEach((b) => b.setAttribute("aria-pressed", String(+b.dataset.hours === state.hours)));
  if (!me) return;
  if ([...document.querySelectorAll("nav a")].some((a) => a.hidden && a.hash === "#" + page.tab)) { location.hash = "overview"; return; } // an old link, or somebody else's page
  if (!quiet) { $(view).classList.add("stale"); scrollTo(0, 0); }
  try {
    await page.load(id);
    if (mine === turn) { $("error").hidden = true; $("fresh").textContent = "Updated " + new Date().toLocaleTimeString("en-IN", { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false }); }
  } catch (e) {
    if (mine === turn) { fail(e); if (page.prefix) $(view).replaceChildren(el("a", { href: "#" + page.tab }, "← Back")); }
  }
  $(view).classList.remove("stale");
  if (!quiet) { $(view).classList.add("enter"); setTimeout(() => $(view).classList.remove("enter"), 1400); }
}
$("tabs").addEventListener("click", (e) => { if (e.target.dataset.tab) { state.tab = e.target.dataset.tab; drawChart(); } });
function fail(e) {
  const oops = sheet?.querySelector(".oops");
  if (oops) { oops.textContent = e.message; oops.hidden = false; return; }
  $("error").textContent = e.message; $("error").hidden = false; scrollTo(0, 0);
}
document.querySelector(".range").addEventListener("click", (e) => { if (e.target.dataset.hours) { state.hours = +e.target.dataset.hours; refresh(); } });
$("filters").addEventListener("submit", (e) => e.preventDefault());
let typing; $("filters").addEventListener("input", () => { clearTimeout(typing); typing = setTimeout(() => refresh(true), 250); });
addEventListener("hashchange", () => { closeForm(); refresh(); });
let sizing; addEventListener("resize", () => { clearTimeout(sizing); sizing = setTimeout(() => { drawChart(); if (last) flow(last); }, 150); });
setInterval(() => { if (!document.hidden && PAGES[here()[0]].live && $("tip").hidden) refresh(true); }, 10000);

// ── signing in ──
const ROLES = { admin: "Admin", builder: "Builder", viewer: "Viewer", team: "Team member" };
function signedOut() {
  me = null; closeForm();
  document.body.classList.add("out"); $("login").hidden = false;
  river();
}
async function boot() {
  const r = await fetch("api/me");
  if (r.status === 401) return signedOut();
  me = await r.json();
  document.body.classList.remove("out"); $("login").hidden = true;
  $("me-name").textContent = me.name; $("me-role").textContent = me.team ? `${ROLES[me.role]}, ${me.team}` : ROLES[me.role];
  $("pw").hidden = !me.own_password;
  document.querySelectorAll("nav a").forEach((a) => (a.hidden = !me.sees.includes(a.dataset.area)));
  if (me.agent) { $("to-agent").href = me.agent; $("to-agent").hidden = false; }
  if (me.must_change) return passwordForm();
  await refresh();
  if (sessionStorage.getItem("switched")) { sessionStorage.removeItem("switched"); $("fresh").textContent = `Now signed in as ${me.name}, from another tab`; }
}
$("signin").addEventListener("submit", async (e) => {
  e.preventDefault();
  const go = $("in-go"), oops = $("in-oops");
  go.disabled = true; oops.hidden = true;
  try {
    const r = await fetch("api/login", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ email: $("in-email").value, password: $("in-pass").value }) });
    if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || "Signing in failed. Try again.");
    $("in-pass").value = "";
    await boot();
  } catch (err) { oops.textContent = err.message; oops.hidden = false; }
  go.disabled = false;
});
$("out").addEventListener("click", async () => { await fetch("api/me/logout", { method: "POST" }); location.hash = ""; signedOut(); });
$("pw").addEventListener("click", () => passwordForm());
function passwordForm() {
  const box = (k) => el("input", { type: "password", autocomplete: k }), old = box("current-password"), next = box("new-password"), again = box("new-password");
  openForm(me.must_change ? "Choose your own password" : "Change your password", me.must_change ? "The one you were given works only once." : "You stay signed in here, and are signed out everywhere else.",
    el("form", { class: "editor", onsubmit: (e) => e.preventDefault() }, el("label", { class: "stack" }, el("span", {}, "Current password"), old), el("label", { class: "stack" }, el("span", {}, "New password, 10 characters or more"), next), el("label", { class: "stack" }, el("span", {}, "New password again"), again),
      el("div", { class: "row" }, act("Save password", async () => { if (next.value !== again.value) throw new Error("The two new passwords differ."); await get("me/password", { body: { old: old.value, new: next.value } }); closeForm(); await boot(); }, "main"))));
}
// The picture beside the form: one gateway, many models.
function river() {
  const svg = $("river");
  if (svg.firstChild) return;
  svg.setAttribute("class", "draw");
  const ends = [["Cache", "answered for free", ["#0f9d74", "#9bd13c"], 40], ["Groq", "", COOL[0], 74], ["Google", "", COOL[1], 48], ["OpenRouter", "steps in if others fail", ["#ff9a3d", "#ff5c8a"], 22]];
  let a = 138;
  ends.forEach(([name, note, colors, w], i) => {
    const y = 62 + i * 108;
    ribbon(svg, "rv" + i, colors, 250, a, a + w, 470, y - w / 2.6, y + w / 2.6, 4);
    svg.append(shape("text", { x: 484, y: note ? y : y + 5 }, name)); if (note) svg.append(shape("text", { x: 484, y: y + 18, class: "s" }, note));
    a += w + 1;
  });
  for (let i = 0; i < 5; i++) ribbon(svg, "ri" + i, ["#d6d6de", "#8a8a94"], 20, 60 + i * 84, 64 + i * 84, 176, 206 + i * 10, 210 + i * 10, 1);
  svg.append(shape("text", { x: 20, y: 32 }, "Every team's app"), shape("rect", { x: 172, y: 130, width: 82, height: 198, rx: 20, fill: "var(--main)" }), shape("text", { x: 213, y: 234, "text-anchor": "middle", style: "fill:var(--on-main)" }, "Gateway"));
}
addEventListener("DOMContentLoaded", () => boot().catch(() => signedOut()));
