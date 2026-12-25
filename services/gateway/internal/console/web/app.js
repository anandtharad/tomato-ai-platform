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
const clock = (d, long) => new Date(d).toLocaleString("en-IN", long ? { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit", second: "2-digit" } : state.hours > 24 ? { day: "numeric", month: "short", hour: "2-digit" } : { hour: "2-digit", minute: "2-digit" });

const REASONS = {
  rate_limit_exceeded: "Over the key's requests per minute", budget_exceeded: "Team budget used up", token_budget_exceeded: "Team token budget used up",
  platform_spend_cap: "Platform daily cap reached", blocked_topic: "Blocked topic", all_providers_unavailable: "No provider available",
  provider_error: "Every provider failed", provider_timeout: "Every provider timed out", providers_rate_limited: "Every provider rate limited us",
  provider_rejected_request: "Provider rejected the request", provider_stream_interrupted: "Provider failed mid-reply", client_closed_request: "Caller hung up",
  schema_validation_failed: "Reply never matched the JSON schema", budget_unavailable: "Budgets could not be checked", pii_check_unavailable: "Strict privacy check was down",
  invalid_json_schema: "Caller's JSON schema was invalid", unsupported_combination: "No model supports the request", invalid_value: "Invalid request",
};
const reason = (c) => REASONS[c] || c.replaceAll("_", " ");
const outcome = (o) => ({ ok: "answered", chaos: "failed on purpose (chaos test)", shared: "shared another request's reply", timeout: "timed out", network: "connection failed", truncated: "reply cut short" }[o] || o.replace(/^http_/, "error ").replace(/^interrupted_/, "stopped mid-reply: ").replaceAll("_", " "));

const state = { hours: 24, view: "" };

async function get(path, send) {
  const r = await fetch("api/" + path, send && { method: send.method || "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(send.body) });
  const body = await r.json().catch(() => ({ error: "The server did not answer properly." }));
  if (!r.ok) throw new Error(body.error);
  return body;
}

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
  const max = Math.max(opts.whole ? 4 : 0, niceMax(Math.max(...data.series.flatMap((s) => series.map((k) => s[k.key] || 0)), 0)));
  const x = (i) => L + ((i + 0.5) * (W - L - R)) / n, y = (v) => T + (H - T - B) * (1 - v / max);
  const start = new Date(data.start).getTime(), when = (i) => start + i * data.step * 1000;
  const svg = shape("svg", { viewBox: `0 0 ${W} ${H}`, role: "img", tabindex: "0", "aria-label": opts.label });
  for (let i = 0; i <= 4; i++) {
    const v = (max * i) / 4;
    svg.append(shape("line", { x1: L, x2: W - R, y1: y(v), y2: y(v), stroke: "var(--line)" }), shape("text", { x: L - 8, y: y(v) + 4, "text-anchor": "end" }, opts.format(v)));
  }
  const ticks = W < 420 ? 3 : 5;
  for (let i = 0; i < ticks; i++) {
    const b = Math.round((i * (n - 1)) / (ticks - 1));
    svg.append(shape("text", { x: x(b), y: H - 6, "text-anchor": i === 0 ? "start" : i === ticks - 1 ? "end" : "middle" }, clock(when(b))));
  }
  if (opts.bars) {
    const w = Math.min(24, (W - L - R) / n - 2);
    for (const [i, s] of by) {
      const v = s[series[0].key], top = y(v), r = Math.min(4, w / 2, y(0) - top);
      if (v) svg.append(shape("path", { fill: series[0].color, d: `M${x(i) - w / 2},${y(0)}V${top + r}q0,${-r} ${r},${-r}h${w - 2 * r}q${r},0 ${r},${r}V${y(0)}Z` }));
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
      svg.append(shape("path", { d, fill: "none", stroke: k.color, "stroke-width": 2, "stroke-linejoin": "round", "stroke-linecap": "round" }));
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
  box.append(svg);
}

// ── overview ──
const table = (node, heads, rows, none) => node.replaceChildren(
  ...(rows.length ? [el("thead", {}, el("tr", {}, heads.map(([h, num]) => el("th", num ? { class: "num" } : {}, h)))), el("tbody", {}, rows)] : [el("tbody", {}, el("tr", {}, el("td", { class: "none" }, none)))]));
const num = (x) => el("td", { class: "num" }, x);

function tiles(t) {
  const tile = (label, value, note) => el("div", {}, el("dt", {}, label), el("dd", {}, value, el("small", {}, note)));
  $("tiles").replaceChildren(
    tile("Requests", count(t.requests), `${count(t.refused)} refused by a limit or policy`),
    tile("Spend", rupees(t.spend), `${count(t.tokens)} tokens`),
    tile("Failed", pct(t.failed, t.requests), `${count(t.failed)} requests`),
    tile("Saved by fallback", count(t.rescued), "answered after a provider failed"),
    tile("Reused from cache", pct(t.cache_exact + t.cache_similar + t.cache_shared, t.cache_asked), `${count(t.cache_exact + t.cache_similar + t.cache_shared)} of ${count(t.cache_asked)} lookups, ${rupees(t.saved)} saved`),
    tile("Response time, p95", ms(t.p95), `${ms(t.p50)} at p50`),
    tile("Added by gateway, p95", t.overhead_p95 === null ? "–" : t.overhead_p95.toFixed(1) + " ms", "excludes waiting for providers"));
}

function teams(rows) {
  const top = Math.max(...rows.map((r) => r.spend || 0), 1e-12);
  table($("teams"), [["Team"], ["Spend"], ["Monthly budget used"], ["Requests", 1], ["Tokens", 1], ["Failed", 1], ["p95 time", 1]], rows.map((r) => {
    let budget = el("span", { class: "muted" }, "No budget");
    if (r.budget_micro >= 0 && r.budget_micro !== null) {
      const cap = r.budget_micro / 1e6, used = r.month_spend || 0, share = cap ? used / cap : 1;
      budget = el("span", {}, el("span", { class: "meter" + (share >= 1 ? " over" : share >= 0.8 ? " high" : "") }, el("span", { style: `width:${Math.min(100, share * 100)}%` })),
        `${share > 0 && share < 0.01 ? "under 1" : Math.round(share * 100)}% of ${rupees(cap)}`);
    }
    return el("tr", {}, el("td", {}, el("a", { href: "#traces", onclick: () => { $("f-q").value = r.team; } }, r.team)),
      el("td", {}, el("div", { class: "bar" }, el("span", { style: `width:${(100 * (r.spend || 0)) / top}px` }), rupees(r.spend))),
      el("td", {}, budget), num(count(r.requests)), num(count(r.tokens)), num(pct(r.failed, r.requests)), num(ms(r.p95)));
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
  const rows = [...all.entries()].sort((a, b) => (b[1].use?.requests || 0) - (a[1].use?.requests || 0) || a[0].localeCompare(b[0]));
  table($("models"), [["Model"], ["Provider"], ["State"], ["Requests answered", 1], ["First token, p50", 1], ["p95 time", 1], ["Spend", 1], ["Failed attempts"]], rows.map(([k, m]) => {
    const [cls, label] = !m.seen ? ["idle", "Not reporting"] : m.open ? ["bad", m.open < m.seen ? `Resting on ${m.open} of ${m.seen} gateways` : "Resting"] : m.half ? ["warn", "Being retried"] : ["", "Healthy"];
    const f = fails.get(k) || [];
    return el("tr", {}, el("td", {}, m.model), el("td", {}, m.provider), el("td", {}, el("span", { class: "state " + cls }, label)),
      num(count(m.use?.requests)), num(ms(m.use?.ttft)), num(ms(m.use?.p95)), num(m.use ? rupees(m.use.spend) : "–"),
      el("td", { class: f.length ? "" : "muted" }, f.length ? f.slice(0, 3).map((a) => `${count(a.n)} ${outcome(a.outcome)}`).join(", ") : "None"));
  }), "No gateway is reporting.");
}

function bars(node, rows, label, none) {
  if (!rows.length) return node.replaceChildren(el("p", { class: "none" }, none));
  const top = Math.max(...rows.map((r) => r.n));
  node.replaceChildren(el("div", { class: "scroll" }, el("table", {}, el("tbody", {}, rows.map((r) => el("tr", {}, el("td", {}, label(r)), el("td", {}, el("div", { class: "bar" }, el("span", { style: `width:${(120 * r.n) / top}px` }), count(r.n)))))))));
}
const KINDS = { PHONE: "Phone numbers", EMAIL: "Email addresses", AADHAAR: "Aadhaar numbers", PAN: "PAN numbers", UPI: "UPI IDs", CARD: "Card numbers", GSTIN: "GST numbers", PERSON: "Names", ADDRESS: "Postal addresses", DOB: "Dates of birth", ACCOUNT: "Bank accounts", SECRET: "OTPs and passwords", ID: "Other IDs" };

let last = null;
function drawCharts() {
  if (!last || $("overview").hidden) return; // a hidden chart has no size to draw to
  const css = (v) => `var(${v})`;
  timeChart($("latency"), last, [{ key: "p50", name: "p50, half are faster", color: css("--s1") }, { key: "p95", name: "p95, slowest 1 in 20", color: css("--s2") }],
    { label: "Response time over the period, p50 and p95", format: (v) => (v === 0 ? "0" : v >= 1000 ? +(v / 1000).toFixed(2) + " s" : +v.toFixed(1) + " ms"), rows: (s) => [[ms(s.p95), "p95", css("--s2")], [ms(s.p50), "p50", css("--s1")]] });
  timeChart($("traffic"), last, [{ key: "requests", name: "Requests", color: css("--s1") }],
    { bars: true, whole: true, label: "Requests over the period", format: (v) => (v >= 10000 ? v / 1000 + "K" : count(v)), rows: (s) => [[count(s.requests), "requests"], [count(s.failed), "failed"], [count(s.refused), "refused"], [rupees(s.spend), "spend"]] });
}
async function overview() {
  const d = await get("overview?hours=" + state.hours);
  last = d;
  tiles(d.totals[0]);
  $("traffic-sub").textContent = `Each bar is ${{ 1: "1 minute", 6: "6 minutes", 24: "24 minutes", 168: "2.8 hours" }[state.hours]}`;
  drawCharts();
  teams(d.teams);
  models(d);
  $("cache-sub").textContent = `${count(d.totals[0].cache_exact)} asked in the same words, ${count(d.totals[0].cache_similar)} in different words, ${count(d.totals[0].cache_shared)} shared a reply that was still arriving. Requests with tools or high randomness are never looked up.`;
  table($("cache"), [["Team"], ["Hit rate", 1], ["Hits", 1], ["Lookups", 1], ["Saved", 1]], d.cache_teams.map((r) => el("tr", {}, el("td", {}, r.team), num(pct(r.hits, r.asked)), num(count(r.hits)), num(count(r.asked)), num(rupees(r.saved)))), "No request has looked in the cache in this period.");
  bars($("pii"), d.pii, (r) => KINDS[r.kind] || r.kind, "None found in this period.");
  bars($("refusals"), d.refusals, (r) => reason(r.error_type), "Every request was answered.");
  const dropped = (d.health || []).reduce((n, g) => n + g.traces_dropped, 0), q = d.queue;
  $("queue").textContent = [
    q.waiting === null ? "The trace queue is not answering." : q.waiting ? `${count(q.waiting)} traces are waiting to be stored; the oldest for ${Math.round(q.oldest_seconds)} s.` : "Every trace is stored.",
    dropped ? `${count(dropped)} traces were dropped since the gateways started.` : "None have been dropped.",
    `${(d.health || []).length} gateway${(d.health || []).length === 1 ? "" : "s"} reporting.`,
    d.totals[0].estimated ? `Usage was estimated for ${count(d.totals[0].estimated)} requests because the provider sent none.` : null].filter(Boolean).join(" ");
  const pick = $("f-provider"), names = [...new Set((d.health || []).flatMap((g) => g.models.map((m) => m.provider)))].sort();
  if (pick.options.length !== names.length + 1) pick.replaceChildren(el("option", { value: "" }, "Any"), ...names.map((n) => el("option", { value: n }, n)));
}

// ── traces ──
function result(t) {
  if (t.partial && t.status === 200) return el("span", { class: "state bad" }, reason(t.error_type));
  if (["exact", "similar", "shared"].includes(t.cache) && t.status === 200 && !t.partial) return el("span", { class: "state" }, "Answered from the cache");
  if (t.status === 200) return el("span", { class: "state" }, t.fallbacks ? "Answered after fallback" : "Answered");
  return el("span", { class: "state " + (t.status >= 500 ? "bad" : t.status === 499 ? "idle" : "warn") }, `${reason(t.error_type)}`);
}
async function traces() {
  const q = new URLSearchParams({ show: $("f-show").value, provider: $("f-provider").value, q: $("f-q").value.trim() });
  const rows = await get("traces?" + q);
  $("traces-note").textContent = rows.length === 100 ? "The latest 100 matching requests" : `${rows.length} matching request${rows.length === 1 ? "" : "s"}`;
  table($("trace-list"), [["Time"], ["Team"], ["Result"], ["Model"], ["Time taken", 1], ["Tokens", 1], ["Cost", 1], ["Hidden", 1]], rows.map((t) => {
    const open = () => (location.hash = "trace-" + t.request_id);
    return el("tr", { onclick: open }, el("td", {}, el("a", { href: "#trace-" + t.request_id }, clock(t.ts, true))), el("td", {}, t.team), el("td", {}, result(t)),
      el("td", {}, t.model || "–"), num(ms(t.latency_ms)), num(count(t.prompt_tokens + t.completion_tokens)), num(rupees(t.cost)), num(Object.values(t.pii).reduce((a, b) => a + b, 0) || "–"));
  }), "No request matches these filters.");
}

// Placeholders such as [PHONE_1] are marked so it is plain what was hidden.
function marked(text) {
  return String(text).split(/(\[[A-Z]+_\d+\])/).map((p, i) => (i % 2 ? el("mark", {}, p) : p));
}
function messages(raw) {
  let list;
  try { list = JSON.parse(raw); } catch { return [el("div", { class: "msg" }, el("span", { class: "muted" }, "input"), el("pre", {}, marked(raw)))]; }
  return list.map((m) => {
    const body = typeof m.content === "string" ? m.content : Array.isArray(m.content) ? m.content.map((p) => p.text || `[${p.type}]`).join("\n") : "";
    const calls = (m.tool_calls || []).map((c) => `${c.function.name}(${c.function.arguments})`).join("\n");
    return el("div", { class: "msg" }, el("span", { class: "muted" }, m.role), el("pre", {}, marked([body, calls].filter(Boolean).join("\n"))));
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
    return [el("span", {}, a.model, el("span", { class: "muted" }, " · " + a.provider)), el("div", { class: "lane" }, bar), el("span", {}, `${ms(len)}, ${outcome(a.outcome)}`)];
  }));
}
async function detail(id) {
  const t = await get("traces/" + encodeURIComponent(id));
  const fact = (k, v) => el("div", {}, el("dt", {}, k), el("dd", {}, v));
  const run = t.conversation_id ? await get("traces?conversation=" + encodeURIComponent(t.conversation_id)) : [];
  // replaceChildren would print a null as text, so absent sections are filtered out.
  $("detail").replaceChildren(...[
    el("a", { href: "#traces" }, "← All traces"),
    el("section", {}, el("h2", {}, result(t)), el("p", { class: "sub" }, `${clock(t.ts, true)}, ${t.team}`),
      t.attempts.length ? waterfall(t) : el("p", { class: "none" }, t.cache_score ? "Answered from the cache, so no provider was called." : "Stopped before any provider was called."),
      el("dl", { class: "facts" }, fact("Cost", rupees(t.cost) + (t.usage_estimated ? " (estimated)" : "")), fact("Tokens in", count(t.prompt_tokens)), fact("Tokens out", count(t.completion_tokens)),
        fact("Total time", ms(t.latency_ms)), fact("First token", t.ttft_ms ? ms(t.ttft_ms) : "–"), fact("Added by gateway", (t.overhead_us / 1000).toFixed(1) + " ms"),
        fact("Model asked for", t.requested_model), fact("Routing policy", t.policy), fact("JSON repaired", t.schema_repaired ? "Yes" : "No"),
        fact("Hidden", Object.entries(t.pii).map(([k, n]) => `${n} × ${(KINDS[k] || k).toLowerCase()}`).join(", ") || "Nothing"),
        t.cache ? fact("Cache", { exact: "Same question asked before", similar: `Judged the same question, ${Math.floor(t.cache_score * 100)}% sure`, miss: "Nothing to reuse", shared: "Watched the reply to the same question, asked moments before" }[t.cache]) : null, t.cache_question ? fact("Earlier question", marked(t.cache_question)) : null, t.saved ? fact("Saved", rupees(t.saved)) : null, t.experiment ? fact("Experiment", el("a", { href: "#experiment-" + t.experiment }, `${t.experiment}, ${{ a: "as usual", b: "model on trial", shadow: "shadow copy" }[t.arm]}`)) : null,
        t.breaker_skipped.length ? fact("Skipped while resting", t.breaker_skipped.join(", ")) : null, t.chaos ? fact("Chaos test", t.chaos) : null, t.prompt ? fact("Prompt", el("a", { href: "#prompt-" + t.prompt.split("@")[0] }, t.prompt.replace("@", " version "))) : null,
        fact("Request id", t.request_id), fact("Settings version", t.config_version))),
    run.length > 1 ? el("section", {}, el("h2", {}, "Whole conversation"), el("p", { class: "sub" }, `${run.length} calls, ${rupees(run.reduce((a, r) => a + r.cost, 0))}, ${ms(run.reduce((a, r) => a + r.latency_ms, 0))} in total`),
      el("div", { class: "scroll" }, el("table", {}, el("tbody", {}, run.reverse().map((r) => el("tr", {}, el("td", {}, r.request_id === t.request_id ? el("strong", {}, clock(r.ts, true)) : el("a", { href: "#trace-" + r.request_id }, clock(r.ts, true))),
        el("td", {}, result(r)), el("td", {}, r.model), num(ms(r.latency_ms)), num(rupees(r.cost)))))))) : null,
    el("section", {}, el("h2", {}, "What the model saw"), t.input ? messages(t.input) : el("p", { class: "none" }, Date.now() - new Date(t.ts) > 3 * 864e5 ? "Prompts and replies are deleted after 3 days." : "The text of this request was not recorded."),
      t.output ? el("div", { class: "msg" }, el("span", { class: "muted" }, "reply"), el("pre", {}, marked(t.output))) : null)].filter(Boolean));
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
  document.querySelector(".range").hidden = view !== "overview";
  if (!quiet) { $(view).classList.add("stale"); scrollTo(0, 0); }
  try {
    await page.load(id);
    if (mine === turn) { $("error").hidden = true; $("fresh").textContent = "Updated " + new Date().toLocaleTimeString("en-IN", { hour: "2-digit", minute: "2-digit", second: "2-digit" }); }
  } catch (e) {
    if (mine === turn) { fail(e); if (page.prefix) $(view).replaceChildren(el("a", { href: "#" + page.tab }, "← Back")); }
  }
  $(view).classList.remove("stale");
}
function fail(e) { $("error").textContent = e.message; $("error").hidden = false; scrollTo(0, 0); }
document.querySelector(".range").addEventListener("click", (e) => { if (e.target.dataset.hours) { state.hours = +e.target.dataset.hours; refresh(); } });
$("filters").addEventListener("submit", (e) => e.preventDefault());
let typing; $("filters").addEventListener("input", () => { clearTimeout(typing); typing = setTimeout(() => refresh(true), 250); });
addEventListener("hashchange", () => refresh());
let sizing; addEventListener("resize", () => { clearTimeout(sizing); sizing = setTimeout(drawCharts, 150); });
setInterval(() => { if (!document.hidden && PAGES[here()[0]].live && $("tip").hidden) refresh(true); }, 10000);
addEventListener("DOMContentLoaded", () => refresh());
