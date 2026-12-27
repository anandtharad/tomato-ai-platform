"use strict";
// Teams, budgets and keys. Shares helpers with app.js and registry.js.

const POLICY = { cheapest: "Cheapest", fastest: "Fastest", best: "Best quality" };
const field = (label, input, hint) => el("label", { class: "stack" }, el("span", {}, label), input, hint ? el("small", { class: "muted" }, hint) : null);
const check = (label, on) => { const box = el("input", { type: "checkbox", ...(on ? { checked: "" } : {}) }); return { box, node: el("label", {}, box, " " + label) }; };
const opt = (x) => (x.value.trim() === "" ? null : Number(x.value));

function budgetBar(t) {
  if (t.budget_inr === null) return el("span", { class: "muted" }, "No limit");
  const used = t.month_spend || 0, share = t.budget_inr ? used / t.budget_inr : 1;
  return el("span", {}, el("span", { class: "meter" + (share >= 1 ? " over" : share >= 0.8 ? " high" : "") }, el("span", { style: `width:${Math.min(100, share * 100)}%` })), `${rupees(used)} of ${rupees(t.budget_inr)}`);
}

// The settings form, for a new team or an existing one.
function teamForm(t, submit, extra) {
  const numeric = (v, attrs) => el("input", { type: "number", size: "12", ...attrs, ...(v === null || v === undefined ? {} : { value: v }) });
  const name = el("input", { value: t.name, size: "28", autocomplete: "off" }), policy = el("select", {}, Object.entries(POLICY).map(([k, v]) => el("option", { value: k }, v)));
  policy.value = t.policy;
  const budget = numeric(t.budget_inr, { min: 0, step: "any" }), tokens = numeric(t.token_budget, { min: 0 });
  const hard = check("Refuse requests once a limit is reached", t.hard_stop), strict = check("Also hide names and addresses (needs the guard service)", t.strict_pii), cache = check("Reuse answers to repeated questions", t.cache);
  const sure = numeric(Math.round(t.cache_threshold * 100), { min: 50, max: 100 }), keep = numeric(+(t.cache_ttl_seconds / 60).toFixed(2), { min: 0.02, max: 4320, step: "any" });
  const topics = el("input", { value: t.blocked_topics.join(", "), size: "44", placeholder: "e.g. politics, medical advice" });
  return el("form", { class: "editor", onsubmit: (e) => e.preventDefault() },
    el("div", { class: "fields" }, field("Name", name), field("Routing", policy), extra?.node, field("Budget a month, ₹", budget, "Empty for no limit"), field("Tokens a month", tokens, "Empty for no limit"),
      field("Blocked topics", topics, "Separated by commas"), field("Cache: how sure, %", sure, "50 to 100, for reworded questions"), field("Cache: keep for, minutes", keep, "Up to 4,320")),
    el("div", { class: "row" }, hard.node, cache.node, strict.node),
    el("div", { class: "row" }, act(extra ? "Create team" : "Save changes", () => submit({ name: name.value.trim(), policy: policy.value, budget_inr: opt(budget), token_budget: opt(tokens), hard_stop: hard.box.checked, strict_pii: strict.box.checked,
      blocked_topics: topics.value.split(",").map((x) => x.trim()).filter(Boolean), cache: cache.box.checked, cache_threshold: Number(sure.value) / 100, cache_ttl_seconds: Math.round(Number(keep.value) * 60), ...(extra ? extra.value() : {}) }), "main")));
}

// A key is shown once: only a hash of it is stored.
let fresh = null;
function freshKey(id) {
  if (!fresh || fresh.team !== id) return null;
  const box = el("input", { value: fresh.key, readonly: "", size: "54", "aria-label": "New key", onfocus: (e) => e.target.select() });
  return el("section", { class: "notice" }, el("h2", {}, "Copy this key now"), el("p", { class: "sub" }, "It is not stored, so it cannot be shown again."),
    el("div", { class: "row" }, box, act("Copy", async () => { try { await navigator.clipboard.writeText(box.value); } catch { box.focus(); document.execCommand("copy"); } }), act("Done", async () => { fresh = null; await refresh(); })));
}

let teamQuery = "";
async function teamsPage() {
  const rows = await get("teams?q=" + encodeURIComponent(teamQuery)), t = el("table");
  table(t, [["Team"], ["Budget this month"], ["Routing"], ["Cache"], ["Keys", 1], ["Requests in 24 h", 1]], rows.map((x) => el("tr", {}, el("td", {}, el("a", { href: "#team-" + x.id }, x.name)), el("td", {}, budgetBar(x)),
    el("td", {}, POLICY[x.policy]), el("td", {}, x.cache ? "On" : el("span", { class: "muted" }, "Off")), num(x.keys || el("span", { class: "muted" }, "None")), num(count(x.requests)))), "No team matches.");
  const note = rows.length === 60 ? "The 60 busiest and newest. Search to find others." : "";
  if ($("team-list")) { $("team-list").replaceChildren(t); $("team-note").textContent = note; return; } // keep the cursor in the search box
  let wait;
  const find = el("input", { type: "search", placeholder: "Find a team", "aria-label": "Find a team", value: teamQuery, oninput: (e) => { teamQuery = e.target.value; clearTimeout(wait); wait = setTimeout(() => refresh(true), 250); } });
  const make = () => {
    const rpm = el("input", { type: "number", min: 1, value: 60 });
    openForm("New team", "Comes with its first key, which works straight away.", teamForm({ name: "", policy: "cheapest", budget_inr: 500, token_budget: null, hard_stop: true, strict_pii: false, cache: true, cache_threshold: 0.9, cache_ttl_seconds: 3600, blocked_topics: [] },
      async (v) => { const made = await get("teams", { body: v }); fresh = { team: made.id, key: made.api_key }; location.hash = "team-" + made.id; }, { node: field("Requests a minute", rpm, "For the first key"), value: () => ({ rpm: Number(rpm.value) }) }));
  };
  $("teams-page").replaceChildren(head("Teams", "Who may use the platform, how much they may spend, and how their requests are routed.", only("teams", () => act("New team", make, "main"))),
    el("div", {}, el("div", { class: "row", style: "margin:0 0 14px" }, find, el("span", { class: "muted", id: "team-note" }, note)), el("div", { class: "scroll", id: "team-list" }, t)));
}

async function teamPage(id) {
  const t = await get("teams/" + encodeURIComponent(id)), keys = el("table"), log = el("table");
  const put = async (key, body) => { await get(`teams/${id}/keys/${key}`, { method: "PUT", body }); await refresh(); };
  table(keys, [["Key"], ["State"], ["Requests a minute"], ["Created"], ["Last used"], [""]], t.keys.map((k) => {
    const rpm = el("input", { type: "number", min: 1, value: k.rpm, size: "8", "aria-label": "Requests a minute" });
    return el("tr", {}, el("td", {}, el("code", {}, `tmt_live_${k.key_id}_…`)), el("td", {}, el("span", { class: "state " + (k.disabled_at ? "idle" : "") }, k.disabled_at ? "Off" : "Working")),
      el("td", {}, !can("teams") ? count(k.rpm) : el("div", { class: "row tight" }, rpm, act("Set", () => put(k.key_id, { rpm: Number(rpm.value) })))), el("td", {}, day(k.created_at)), el("td", {}, k.last_used ? day(k.last_used) : el("span", { class: "muted" }, "Not in the last 14 days")),
      el("td", {}, !can("teams") ? null : k.disabled_at ? act("Turn on", () => put(k.key_id, { enabled: true })) : act("Turn off", async () => { if (confirm("Turn this key off? Anything using it stops working at once.")) await put(k.key_id, { enabled: false }); })));
  }), "This team has no keys.");
  table(log, [["When"], ["Who"], ["Change"]], t.changes.map((x) => el("tr", {}, el("td", {}, day(x.changed_at)), el("td", {}, x.who || "–"), el("td", { class: "wrap" }, x.change))), "No changes yet.");
  const rpm = el("input", { type: "number", min: 1, value: 60, size: "8" });
  $("team").replaceChildren(...[el("a", { href: "#teams", class: "back" }, "← All teams"), head(t.name, `${POLICY[t.policy]} model first. ${t.cache ? "Reuses answers to repeated questions." : "Never reuses answers."}`, only("teams", () => act("Change settings", () => openForm("Settings for " + t.name, "Changes reach every gateway within a second.", teamForm(t, async (v) => { await get("teams/" + id, { method: "PUT", body: v }); closeForm(); await refresh(); })), "main"))), freshKey(id),
    el("section", { class: "card" }, el("h2", {}, "This month"), el("dl", { class: "facts" }, el("div", {}, el("dt", {}, "Spend"), el("dd", {}, budgetBar(t))), el("div", {}, el("dt", {}, "Tokens"), el("dd", {}, count(t.month_tokens) + (t.token_budget === null ? "" : " of " + count(t.token_budget)))),
      ...(!t.known || !(t.known.reported + t.known.estimated + t.known.at_most) ? [] : [el("div", {}, el("dt", {}, "How sure that is"), el("dd", {}, el("span", { class: "entry" }, `${rupees(t.known.reported)} as reported by the providers`), t.known.estimated ? el("span", { class: "entry" }, `${rupees(t.known.estimated)} counted by us, as they did not say`) : null,
        t.known.calls ? el("span", { class: "entry" }, `${rupees(t.known.unresolved)} for ${t.known.calls === 1 ? "one call" : count(t.known.calls) + " calls"} that may or may not have been billed, ${rupees(t.known.at_most)} at most`) : null))]),
      el("div", {}, el("dt", {}, "Starts again"), el("dd", {}, t.resets_at ? day(t.resets_at) : "–"))), el("p", { style: "margin:14px 0 0" }, el("a", { href: "#traces", onclick: () => { $("f-q").value = t.name; } }, "See this team's requests"))),
    el("section", {}, el("h2", {}, "Keys"), el("div", { class: "scroll" }, keys), !can("teams") ? null : el("div", { class: "row" }, el("label", {}, "Requests a minute ", rpm), act("Create a key", async () => { const k = await get(`teams/${id}/keys`, { body: { rpm: Number(rpm.value) } }); fresh = { team: id, key: k.api_key }; await refresh(); }))),
    el("section", {}, el("h2", {}, "What changed"), el("div", { class: "scroll" }, log))].filter(Boolean));
}

Object.assign(PAGES, { "teams-page": { tab: "teams", load: teamsPage, hash: "teams", live: true }, team: { tab: "teams", load: teamPage, prefix: "team-" } });
addEventListener("hashchange", () => { if (location.hash !== "#teams") $("teams-page").replaceChildren(); });
