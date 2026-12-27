"use strict";
// Prompts and evals. Shares helpers with app.js.

const act = (label, fn, cls) => el("button", { type: "button", class: "act " + (cls || ""), onclick: async (e) => {
  const b = e.currentTarget; b.disabled = true;
  try { await fn(); $("error").hidden = true; } catch (err) { fail(err); }
  b.disabled = false;
} }, label);
const day = (d) => new Date(d).toLocaleString("en-IN", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit", hour12: false });

// ── prompts ──
async function prompts() {
  const rows = await get("prompts");
  const t = el("table");
  table(t, [["Prompt"], ["For"], ["Live version"], ["Latest version"], ["Used in 24 h", 1], ["Last changed"]], rows.map((p) => el("tr", {},
    el("td", {}, el("a", { href: "#prompt-" + p.slug }, p.slug)), el("td", {}, p.team || el("span", { class: "muted" }, "Every team")), el("td", {}, p.labels.production ? "Version " + p.labels.production : "None"),
    el("td", {}, "Version " + p.latest, p.latest > (p.labels.production || 0) ? el("span", { class: "muted" }, ", not live") : null), num(count(p.used)), el("td", {}, day(p.changed)))), "No prompts yet.");
  const make = () => {
    const slug = el("input", { placeholder: "e.g. menu_writer" });
    openForm("New prompt", me.team ? `It will belong to ${me.team}, and other teams cannot see it. The first version goes live straight away.` : "The first version goes live straight away, for every team. You can give it to one team afterwards.", el("label", { class: "stack" }, el("span", {}, "Name"), slug), editor(null, (v) => save(slug.value.trim(), v)));
  };
  $("prompts").replaceChildren(head("Prompts", "Teams ask for a prompt by name and get whichever version is live. A new version goes live at once, with nothing to deploy.", can("prompts") || can("own prompts") ? act("New prompt", make, "main") : null), el("div", { class: "scroll" }, t));
}
async function save(slug, v) {
  if (!slug) throw new Error("Give the prompt a name.");
  const saved = await get(`prompts/${encodeURIComponent(slug)}/versions`, { body: v });
  closeForm();
  if (location.hash === "#prompt-" + slug) await refresh(); else location.hash = "prompt-" + slug;
  $("fresh").textContent = saved.run ? `Version ${saved.version} saved. It is being tested; see Evals.` : `Version ${saved.version} saved. ${saved.not_tested}`;
}

const SLOT = /\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}/g;
function editor(from, submit) {
  const b = from ? from.body : { messages: [{ role: "system", content: "" }, { role: "user", content: "" }], variables: {} };
  const kinds = { ...b.variables };
  const boxes = b.messages.map((m) => ({ role: m.role, box: el("textarea", { rows: Math.min(14, 2 + m.content.split("\n").length), "aria-label": m.role + " message" }) }));
  boxes.forEach((x, i) => (x.box.value = b.messages[i].content));
  const vars = el("div", { class: "row" });
  const found = () => [...new Set(boxes.flatMap((x) => [...x.box.value.matchAll(SLOT)].map((m) => m[1])))];
  const draw = () => vars.replaceChildren(...(found().length ? found().map((n) => {
    const s = el("select", { "aria-label": "Type of " + n }, ["string", "number", "boolean"].map((k) => el("option", { value: k }, { string: "text", number: "number", boolean: "yes or no" }[k])));
    s.value = kinds[n] || "string"; kinds[n] = s.value;
    s.addEventListener("change", () => (kinds[n] = s.value));
    return el("label", {}, n, " ", s);
  }) : [el("span", { class: "muted" }, "Write {{name}} in a message to add a variable.")]));
  boxes.forEach((x) => x.box.addEventListener("input", draw)); draw();
  const note = el("input", { "aria-label": "What changed", placeholder: "What changed and why", size: "44" });
  return el("form", { class: "editor", onsubmit: (e) => e.preventDefault() }, boxes.map((x) => el("label", { class: "stack" }, el("span", {}, x.role), x.box)), el("div", { class: "stack" }, el("span", {}, "variables"), vars),
    el("div", { class: "row" }, note, act("Save version", () => submit({ ...b, messages: boxes.filter((x) => x.box.value.trim()).map((x) => ({ role: x.role, content: x.box.value })), variables: Object.fromEntries(found().map((n) => [n, kinds[n] || "string"])), note: note.value }), "main")));
}

// A line diff: the longest common run of lines stays, the rest was added or removed.
function diff(a, b) {
  const A = a.split("\n"), B = b.split("\n"), L = Array.from({ length: A.length + 1 }, () => new Array(B.length + 1).fill(0));
  for (let i = A.length - 1; i >= 0; i--) for (let j = B.length - 1; j >= 0; j--) L[i][j] = A[i] === B[j] ? L[i + 1][j + 1] + 1 : Math.max(L[i + 1][j], L[i][j + 1]);
  const out = [];
  for (let i = 0, j = 0; i < A.length || j < B.length; ) {
    if (i < A.length && j < B.length && A[i] === B[j]) { out.push([" ", A[i++]]); j++; }
    else if (i < A.length && (j >= B.length || L[i + 1][j] >= L[i][j + 1])) out.push(["-", A[i++]]);
    else out.push(["+", B[j++]]);
  }
  return el("pre", { class: "diff" }, out.map(([k, t]) => el("span", { class: k === "+" ? "add" : k === "-" ? "del" : "" }, k + " " + t + "\n")));
}
const flat = (v) => v.body.messages.map((m) => `[${m.role}]\n${m.content}`).join("\n\n");

async function promptPage(slug) {
  const p = await get("prompts/" + encodeURIComponent(slug)), live = p.labels.find((l) => l.label === "production")?.version || 0;
  const versions = p.versions.map((v, i) => {
    const prev = p.versions[i + 1];
    const tag = v.version === live ? el("span", { class: "state" }, "Live") : el("span", { class: "muted" }, v.version > live ? "Not live" : "Replaced");
    const why = el("input", { "aria-label": "Reason", placeholder: "Reason", size: "30" });
    const go = v.version === live || !can("prompts") ? null : v.version < live
      ? el("div", { class: "row" }, why, act("Roll back to version " + v.version, async () => { await get(`prompts/${slug}/labels/production`, { body: { version: v.version, reason: why.value } }); await refresh(); }))
      : el("div", { class: "row" }, el("a", { class: "act", href: `#evals`, onclick: () => (draft = { slug, versions: [live, v.version] }) }, `Test against version ${live}`), why,
        act("Go live without a test", async () => { await get(`prompts/${slug}/labels/production`, { body: { version: v.version, reason: why.value, force: true } }); await refresh(); }));
    return el("section", {}, el("h2", {}, `Version ${v.version} `, tag), el("p", { class: "sub" }, [day(v.created_at) + (v.who ? ", by " + v.who : ""), v.note].filter(Boolean).join(". ")),
      prev ? diff(flat(prev), flat(v)) : el("pre", { class: "diff" }, el("span", {}, flat(v))), prev ? el("p", { class: "sub" }, `Compared with version ${prev.version}`) : null, go);
  });
  const moves = el("table");
  table(moves, [["When"], ["Who"], ["Change"], ["Reason"], ["Evidence"]], p.moves.map((m) => el("tr", {}, el("td", {}, day(m.moved_at)), el("td", {}, m.who || "–"), el("td", {}, `${m.label === "production" ? "Live" : m.label}: ${m.from_version ? `version ${m.from_version} → ` : ""}version ${m.to_version}`),
    el("td", { class: "wrap" }, m.reason), el("td", {}, m.run_id ? el("a", { href: "#run-" + m.run_id }, "Eval") : m.forced ? "None, by choice" : "–"))), "No changes yet.");
  const handed = el("table");
  table(handed, [["When"], ["Who"], ["Change"]], p.handovers.map((h) => el("tr", {}, el("td", {}, day(h.at)), el("td", {}, h.who || "–"), el("td", {}, `${h.from_team || "Every team"} → ${h.to_team || "every team"}`))), "");
  const sets = can("prompts") ? await get("datasets") : [], from = p.scores.dataset, latest = p.versions[0].version;
  const grid = (version) => {
    const mine = p.scores.rows.filter((s) => s.version === version), t = el("table"), top = Math.max(...mine.map((s) => s.correct / (s.cases || 1)));
    table(t, [["Model"], ["Right"], ["Broken JSON", 1], ["No answer", 1], ["Typical time", 1], ["Cost per 1,000", 1], ["Cost per right answer", 1], ["Tested"]], [...mine.map((s) => { const part = s.correct / (s.cases || 1), use = s.cases >= 20 && !s.old && s.correct && part >= top - 0.1; return el("tr", {}, el("td", {}, el("b", {}, s.model), el("small", {}, s.old ? "Too long ago to use" : s.cases < 20 ? "Too few cases to use" : use ? "Tried first" : "Tried last")),
      el("td", {}, el("div", { class: "bar" }, el("span", { style: `width:${Math.round(100 * part)}px` }), pct(s.correct, s.cases))), num(s.bad_json || "–"), num(s.no_answer || "–"), num(ms(s.p50_ms)), num(s.cases ? rupees((1000 * s.cost) / s.cases) : "–"), num(s.correct ? rupees(s.cost / s.correct) : "–"), el("td", {}, el("a", { href: "#run-" + s.run_id }, day(s.measured_at)))); }),
      ...p.scores.served.filter((m) => !mine.some((s) => s.model === m)).map((m) => el("tr", {}, el("td", {}, el("b", {}, m)), el("td", { class: "muted", colspan: "7" }, "Not tested yet. Tried after the good ones, in the usual order.")))], "No gateway is reporting.");
    return el("div", { class: "scroll" }, t);
  };
  const pick = el("select", { "aria-label": "Test cases", onchange: async () => { await get(`prompts/${encodeURIComponent(slug)}/tests`, { method: "PUT", body: { dataset: pick.value } }); await refresh(); } }, el("option", { value: "" }, "Do not test by itself"), sets.map((s) => el("option", { value: s.name }, `${s.name} (${s.size} cases)`)));
  pick.value = from || "";
  const fit = el("section", {}, el("h2", {}, "Which model does this best"), el("p", { class: "sub" }, `Requests with this prompt go first to the models within 10 points of the best. Among those the team's policy decides: cheapest means the lowest cost per right answer.${from ? " Each new version is tested against the live one on two models, within a daily limit." : ""}`),
    can("prompts") ? el("div", { class: "row" }, el("label", {}, "Test cases ", pick), from && live ? act("Test every model", async () => { const cases = sets.find((s) => s.name === from)?.size || 0, n = cases * p.scores.served.length; if (confirm(`That makes ${n} model calls, ${cases} for each model. They count against the free quotas. Go ahead?`)) location.hash = "run-" + (await get(`prompts/${encodeURIComponent(slug)}/score`, { body: {} })).id; }) : null) : null,
    live ? grid(live) : null, latest !== live && p.scores.rows.some((s) => s.version === latest) ? [el("p", { class: "sub" }, `Version ${latest}, not live yet`), grid(latest)] : null);
  const a = p.advice, x = a?.tests, sure = (n) => (n > 0.995 ? "over 99%" : `${Math.round(100 * n)}%`);
  const compared = () => { const t = el("table"), kinds = Object.keys(x.kinds || {}); table(t, [["Model"], ["Right on the same cases"], ["Better or worse than " + x.best], ["Good enough", 1], ["Cost per 1,000", 1], ...kinds.map((k) => [k || "Other", 1])], [...x.opinions].sort((m, n) => n.near - m.near || m.cost - n.cost).map((o) => el("tr", {}, el("td", {}, el("b", {}, o.model), o.model === x.use ? el("small", {}, "Advised") : null),
    el("td", {}, `${pct(o.share, 1)}, between ${pct(o.low, 1)} and ${pct(o.high, 1)}`), el("td", {}, o.model === x.best ? "–" : o.better + o.worse ? `Better on ${o.better}, worse on ${o.worse}` : "The same on every case"), num(sure(o.near)), num(rupees(1000 * o.cost)), ...kinds.map((k) => num(pct(o.kinds[k], 1))))), ""); return el("div", { class: "scroll" }, t); };
  const said = () => { const t = el("table"); table(t, [["Model"], ["Requests in 7 days", 1], ["Cost per 1,000", 1], ["Callers who sent a score", 1], ["Their average", 1]], a.used.map((u) => { const c = a.callers.find((y) => y.model === u.model); return el("tr", {}, el("td", {}, el("b", {}, u.model)), num(count(u.requests)), num(rupees(1000 * u.cost)), num(c ? `${count(c.callers)} (${pct(c.part, 1)})` : "–"), num(c ? pct(c.score, 1) : "–")); }), "Nobody has used this prompt in the last 7 days."); return el("div", { class: "scroll" }, t); };
  const advice = !a ? null : el("section", {}, el("h2", {}, "What we would advise"), el("p", { class: "sub" }, "From the tests alone, with every model on the same cases. This is only advice: requests are routed as described above."),
    x.use ? el("p", {}, el("b", {}, `Use ${x.use}.`), a.then ? ` Over the last 7 days ${count(a.now.requests)} requests cost ${rupees(1000 * a.now.cost)} per 1,000, on models that got ${pct(a.now.right, 1)} of the tests right. With this one it would be about ${rupees(1000 * a.then.cost)} and ${pct(a.then.right, 1)}.` : "")
      : el("p", {}, el("b", {}, "Not enough to go on."), ` ${x.why}${x.best ? ` Until then ${x.best} is the safe choice: it got the most right.` : ""}${x.more ? ` About ${count(x.more)} more test cases would settle it.` : ""}`),
    x.try?.length ? el("p", {}, `${x.try.join(" and ")} ${x.try.length > 1 ? "are" : "is"} cheaper and may be good enough: more test cases would show it.`) : null,
    x.opinions.length ? [compared(), el("p", { class: "sub" }, `${count(x.cases)} cases that every model here was asked. “Good enough” is our estimate of the chance that a model is at most 10 points below the best; one is advised from 90%.${x.left?.length ? ` Left out: ${x.left.map((l) => `${l.model} (${l.why})`).join(", ")}.` : ""}`)] : x.left?.length ? el("p", { class: "sub" }, `Left out: ${x.left.map((l) => `${l.model} (${l.why})`).join(", ")}.`) : null,
    el("h2", {}, "What happened in use"), el("p", { class: "sub" }, "Not part of the advice. Callers choose whether to send a score, and which requests a model gets is not chance, so these models cannot be compared by it. A figure that drops is still worth a look."), said());
  $("prompt").replaceChildren(el("a", { href: "#prompts", class: "back" }, "← All prompts"),
    head(slug, `${live ? `Version ${live} is live` : "No version is live"}, for ${p.team ? p.team + " only" : "every team"}.`, only("prompts", () => act("Who may use it", () => ownerForm(slug, p.team))), !(can("prompts") || (can("own prompts") && p.team === me.team)) ? null : act("New version", () => openForm("New version", "Starts from the latest version. Saving does not make it live.", editor(p.versions[0], (v) => save(slug, v))), "main")), fit, advice || "", ...versions,
    el("section", {}, el("h2", {}, "What went live, and when"), el("div", { class: "scroll" }, moves)),
    ...(p.handovers.length ? [el("section", {}, el("h2", {}, "Who could use it"), el("div", { class: "scroll" }, handed))] : []));
}

function ownerForm(slug, team) {
  const box = el("input", { value: team || "", placeholder: "Every team", autocomplete: "off" });
  openForm("Who may use " + slug, "Name a team to keep this prompt to them: others cannot see or use it. Leave it empty to share it.", el("form", { class: "editor", onsubmit: (e) => e.preventDefault() }, el("label", { class: "stack" }, el("span", {}, "Team"), box),
    el("div", { class: "row" }, act("Save", async () => { await get(`prompts/${encodeURIComponent(slug)}/owner`, { method: "PUT", body: { team: box.value.trim() } }); closeForm(); await refresh(); }, "main"))));
}

// ── evals ──
let draft = null;
const STATUS = { queued: ["idle", "Waiting"], running: ["warn", "Running"], done: ["", "Finished"], failed: ["bad", "Failed"], cancelled: ["idle", "Cancelled"] };
const verdict = (r) => (r.summary?.compares?.length ? r.summary.compares.map((k) => `version ${k.version}: ${k.diff >= 0 ? "+" : "−"}${Math.abs(100 * k.diff).toFixed(0)} points`).join(", ") : "–");
async function evals() {
  const [runs, sets, list, over] = await Promise.all([get("runs"), get("datasets"), get("prompts"), get("overview?hours=1")]);
  const t = el("table");
  table(t, [["Started"], ["Prompt"], ["Versions"], ["Models"], ["State"], ["Accuracy change"]], runs.map((r) => el("tr", {}, el("td", {}, el("a", { href: "#run-" + r.id }, day(r.created_at))), el("td", {}, r.slug), el("td", {}, r.versions.join(" vs ")),
    el("td", { class: "wrap" }, r.models.join(", ")), el("td", {}, el("span", { class: "state " + STATUS[r.status][0] }, STATUS[r.status][1], r.status === "running" ? ` ${r.answered} of ${r.calls}` : "")), el("td", {}, verdict(r)))), "No evals yet.");
  $("evals").replaceChildren(head("Evals", "Run the same test cases through different prompt versions and models, and see which gives more right answers, faster or for less.", only("runs", () => act("New eval", () => newEval(list, sets, over), "main"))), el("div", { class: "scroll" }, t), datasets(sets));
  if (draft && !sheet && can("runs")) newEval(list, sets, over);
}
// ── test cases ──
function datasets(sets) {
  const t = el("table");
  table(t, [["Name"], ["Cases", 1], ["Revision", 1], ["Tests by itself"]], sets.map((s) => el("tr", {}, el("td", {}, el("a", { href: "#dataset-" + s.name }, s.name)), num(count(s.size)), num(String(s.revision)), el("td", {}, s.prompts.length ? s.prompts.map((p, i) => [i ? ", " : "", el("a", { href: "#prompt-" + p }, p)]) : el("span", { class: "muted" }, "Nothing")))), "No test cases yet.");
  return el("section", {}, el("div", { class: "head" }, el("div", {}, el("h2", {}, "Test cases"), el("p", { class: "sub" }, "What evals ask, and the answers they expect. Open one to read or change it.")), el("div", { class: "actions" }, only("runs", () => act("Import a file", () => importCases())), only("runs", () => act("Paste JSON", newSet)))), el("div", { class: "scroll" }, t));
}
function newSet() {
  const name = el("input", { autocomplete: "off", placeholder: "e.g. refund_cases_july" }), json = el("textarea", { rows: "8", spellcheck: "false", placeholder: '[{"variables": {"complaint": "Cold food"}, "expected": {"decision": "full_refund"}}]' });
  openForm("New test cases", "Paste a list of cases: the prompt's variables, and the answer you expect. You can add more afterwards. A prompt needs at least 20 before it can go live on them.", el("form", { class: "editor", onsubmit: (e) => e.preventDefault() }, field("Name", name), field("Cases, as JSON", json),
    el("div", { class: "row" }, act("Save", async () => { let items; try { items = JSON.parse(json.value); } catch { throw new Error("That is not valid JSON."); } await get("datasets/" + encodeURIComponent(name.value.trim()), { method: "PUT", body: items }); closeForm(); location.hash = "dataset-" + name.value.trim(); }, "main"))));
}
const MEANS = { hours_since_delivery: "When they complained", minutes_late: "Past the promised time", minutes_left: "Until it arrives" }; // names that puzzle people
// Each variable and each expected field is a column. A cell keeps the type its column has.
async function datasetPage(name) {
  const set = (await get("datasets")).find((s) => s.name === name);
  if (!set) throw new Error("There are no test cases with that name.");
  lastTested[name] = set.prompts[0];
  const ruled = (x) => x && typeof x === "object" && Object.keys(x).some((k) => k[0] === "$");
  const items = structuredClone(set.items), whole = items.every((i) => typeof i.expected !== "object" || ruled(i.expected)), may = can("runs"), keys = (part) => [...new Set(items.flatMap((i) => Object.keys((part === "expected" && whole ? null : i[part]) || {})))];
  const cols = [...keys("variables").map((k) => ["variables", k]), ...(whole ? [["expected", null]] : keys("expected").map((k) => ["expected", k]))];
  const at = (i, [part, k]) => (k === null ? i.expected : i[part]?.[k]), kind = cols.map((c) => { const v = items.map((i) => at(i, c)).find((x) => x !== undefined && x !== null); return typeof v; });
  const read = (text, type, label) => {
    if (/^\s*\{\s*"\$/.test(text)) { try { return JSON.parse(text); } catch { throw new Error(`${label} has a rule that is not valid JSON.`); } }
    if (type === "number") { const n = Number(text); if (!text.trim() || Number.isNaN(n)) throw new Error(`${label} must be a number.`); return n; }
    if (type === "boolean") { if (!/^(true|false)$/i.test(text.trim())) throw new Error(`${label} must be true or false.`); return text.trim().toLowerCase() === "true"; }
    if (type === "object") return JSON.parse(text);
    return text;
  };
  const t = el("table", { class: "cases edit" }), rows = [];
  const line = (item) => {
    const cells = cols.map((c, n) => { const v = at(item, c), text = v === undefined ? "" : typeof v === "object" ? JSON.stringify(v) : String(v); return !may ? text : kind[n] === "string" && c[0] === "variables" ? el("textarea", { rows: "2", "aria-label": c[1] }, text) : el("input", { value: text, "aria-label": c[1] || "Expected", size: kind[n] === "number" ? "6" : "14" }); });
    const row = { item, cells }, tr = el("tr", {}, el("td", { class: "muted" }, ""), cells.map((c, n) => el("td", { class: cols[n][0] === "variables" && kind[n] === "string" ? "wrap" : "" }, c)), may ? el("td", {}, act("Remove", () => { rows.splice(rows.indexOf(row), 1); tr.remove(); number(); })) : null);
    row.tr = tr; rows.push(row); return tr;
  };
  const number = () => { rows.forEach((r, i) => (r.tr.firstChild.textContent = i + 1)); $("dataset").querySelector(".total").textContent = `${rows.length} cases`; };
  const body = el("tbody", {}, items.map(line));
  const given = cols.filter(([part]) => part === "variables").length, title = (k) => { const w = k.replaceAll("_", " "); return w[0].toUpperCase() + w.slice(1); };
  t.append(el("thead", {}, el("tr", { class: "parts" }, el("th", {}), given ? el("th", { colspan: given }, "What the AI is given") : null, el("th", { colspan: cols.length - given }, "The right answer"), may ? el("th", {}) : null),
    el("tr", {}, el("th", {}, "Case"), cols.map(([, k]) => el("th", {}, k === null ? "Reply" : title(k), MEANS[k] ? el("small", {}, MEANS[k]) : null)), may ? el("th", {}) : null)), body);
  const save = async () => {
    const next = rows.map((r, n) => {
      const out = structuredClone(r.item); out.variables ||= {};
      cols.forEach(([part, k], c) => {
        const text = r.cells[c].value, label = `Case ${n + 1}, ${k || "expected"}`;
        if (k === null) out.expected = read(text, kind[c], label);
        else if (text === "" && at(r.item, [part, k]) === undefined) return;
        else (out[part] ||= {})[k] = read(text, kind[c], label);
      });
      return out;
    });
    const saved = await get("datasets/" + encodeURIComponent(name), { method: "PUT", body: next });
    await refresh(true); $("fresh").textContent = saved.revision === set.revision ? "Nothing had changed" : `Saved as revision ${saved.revision}`;
  };
  $("dataset").replaceChildren(el("a", { href: "#evals", class: "back" }, "← All evals"),
    head(name, `Revision ${set.revision}. ${set.prompts.length ? "Tests each new version of " + set.prompts.join(" and ") + "." : "No prompt is tested on these by itself."}`, act("Download CSV", () => exportCases(set, "csv")), act("Download JSON", () => exportCases(set, "json")), may ? act("Import a file", () => importCases(name)) : null, may ? act("Add a case", () => { body.append(line({ variables: {}, expected: whole ? "" : {} })); number(); body.lastChild.querySelector("textarea, input")?.focus(); body.lastChild.scrollIntoView({ block: "center" }); }) : null, may ? act("Save", save, "main") : null),
    el("p", { class: "sub" }, el("span", { class: "total" }, ""), may ? ". Each row is one practice question: the AI is given the first columns, and its reply is marked against the right answer. Finished evals keep the cases they were run on. After a change, scores come from the new cases once you test again." : ""), el("p", { class: "sub" }, "An expected value can be a rule instead, such as {\"$contains\": \"refund\"}, {\"$one_of\": [\"LATE\", \"QUALITY\"]}, {\"$min\": 1, \"$max\": 500}, {\"$matches\": \"^OD-\"} or {\"$max_words\": 40}."), el("div", { class: "scroll" }, t));
  number();
}

function newEval(list, sets, over) {
  const slug = el("select", {}, list.map((p) => el("option", { value: p.slug }, p.slug))), set = el("select", {}, sets.map((s) => el("option", { value: s.name }, `${s.name}, revision ${s.revision} (${s.size} cases)`)));
  const vers = el("div", { class: "row" }), found = new Map((over.health || []).flatMap((g) => g.models.map((m) => [m.model, m.provider]))), names = [...found.keys()],
    first = new Set([names[0], names.find((m) => found.get(m) !== found.get(names[0]))]), cost = el("p", { class: "sub" });
  const models = names.map((m) => el("label", {}, el("input", { type: "checkbox", value: m, ...(first.has(m) ? { checked: "" } : {}) }), " " + m));
  const picked = (box) => [...box.querySelectorAll("input:checked")].map((x) => x.value), mbox = el("div", { class: "row" }, models);
  const drawV = () => {
    const p = list.find((x) => x.slug === slug.value), want = draft?.slug === slug.value ? draft.versions : [p?.labels.production || 1, p?.latest];
    vers.replaceChildren(...Array.from({ length: p?.latest || 0 }, (_, i) => i + 1).map((v) => el("label", {}, el("input", { type: "checkbox", value: v, ...(want.includes(v) ? { checked: "" } : {}) }), ` Version ${v}${v === p.labels.production ? " (live)" : ""}`)));
    tally();
  };
  const tally = () => { const n = (sets.find((s) => s.name === set.value)?.size || 0) * picked(vers).length * picked(mbox).length; cost.textContent = `${count(n)} model calls. They count against provider quotas and the evals team's budget.`; };
  slug.value = draft?.slug || (list.find((p) => p.latest > 1) || list[0])?.slug; // one with something to compare
  slug.addEventListener("change", drawV);
  const form = el("form", { class: "editor", onsubmit: (e) => e.preventDefault(), onchange: tally }, el("label", { class: "stack" }, el("span", {}, "Prompt"), slug), el("div", { class: "stack" }, el("span", {}, "Versions"), vers),
    el("div", { class: "stack" }, el("span", {}, "Models"), mbox), el("label", { class: "stack" }, el("span", {}, "Dataset"), set), cost,
    el("div", { class: "row" }, act("Start eval", async () => {
      const live = list.find((x) => x.slug === slug.value)?.labels.production, v = picked(vers).map(Number).sort((a, b) => (b === live) - (a === live) || a - b); // the live version is the baseline
      const r = await get("runs", { body: { slug: slug.value, versions: v, models: picked(mbox), dataset: set.value } });
      draft = null; location.hash = "run-" + r.id;
    }, "main")));
  openForm("New eval", "Every case runs through each version and model you pick. No other model steps in if one fails.", form);
  drawV();
  draft = null;
}

let watching;
async function runPage(id) {
  clearTimeout(watching);
  const r = await get("runs/" + encodeURIComponent(id)), total = r.items.length * r.versions.length * r.models.length, s = r.summary;
  if (r.status === "queued" || r.status === "running") watching = setTimeout(() => { if (location.hash === "#run-" + id) refresh(true); }, 2000);
  const parts = [el("a", { href: "#evals", class: "back" }, "← All evals"), el("div", {}, head(`${r.slug}, version ${r.versions.join(" vs ")}`, `${r.automatic ? "Started by itself. " : ""}${r.dataset} (revision ${r.revision}), ${r.items.length} cases on ${r.models.join(" and ")}. ${r.results.length} of ${total} calls done.${r.error ? " " + r.error : ""}`, el("span", { class: "state " + STATUS[r.status][0] }, STATUS[r.status][1])),
    r.status === "queued" || r.status === "running" ? el("div", { class: "row" }, el("span", { class: "meter wide" }, el("span", { style: `width:${(100 * r.results.length) / total}%` })), !can("runs") ? null : act("Cancel", async () => { await get(`runs/${id}/cancel`, { body: {} }); await refresh(true); })) : null)];
  if (s) {
    const best = Math.max(...s.cells.map((c) => c.accuracy)), t = el("table");
    table(t, [["Version"], ["Model"], ["Accuracy"], ["p50 time", 1], ["p95 time", 1], ["Cost per 1,000", 1], ["Cost per right answer", 1], ["No answer", 1]], s.cells.map((c) => el("tr", {}, el("td", {}, "Version " + c.version), el("td", {}, c.model),
      el("td", {}, el("div", { class: "bar" }, el("span", { style: `width:${Math.round(100 * c.accuracy)}px` }), c.accuracy === best ? el("strong", {}, pct(c.accuracy, 1)) : pct(c.accuracy, 1))), num(ms(c.p50_ms)), num(ms(c.p95_ms)), num(rupees(c.cost_per_1000)), num(c.cost_per_correct === null ? "–" : rupees(c.cost_per_correct)), num(c.errors || "–"))), "Nothing was answered.");
    parts.push(el("section", {}, el("h2", {}, "Results"), el("p", { class: "sub" }, "A case is right when all of what was expected is there. Text has to match whole, unless the case asks only that it be contained."), el("div", { class: "scroll" }, t)));
    for (const k of s.compares || []) {
      const why = r.gates[k.version], live = r.live === k.version;
      parts.push(el("section", { class: "card" }, el("h2", {}, `Is version ${k.version} better than version ${k.against}?`),
        el("p", {}, `It fixed ${k.better} answers and broke ${k.worse}, out of ${k.pairs} compared. Accuracy changed by ${(100 * k.diff).toFixed(0)} points, with a 95% range of ${(100 * k.low).toFixed(0)} to ${(100 * k.high).toFixed(0)}. It came out ahead in ${k.p_better >= 0.9995 ? "over 99.9%" : (100 * k.p_better).toFixed(1) + "%"} of 10,000 repeated draws from these ${k.items} cases. It costs ${Math.abs(100 * k.cost_diff).toFixed(0)}% ${k.cost_diff >= 0 ? "more" : "less"}.`),
        live ? el("p", {}, el("span", { class: "state" }, `Version ${k.version} is live`)) : why ? el("p", {}, el("span", { class: "state warn" }, "Not ready to go live. "), why)
          : r.live !== k.against ? el("p", {}, `Passed, but version ${r.live} is live now, so this needs a new eval.`)
          : el("div", { class: "row" }, el("span", { class: "state" }, "Passed"), !can("prompts") ? null : act(`Make version ${k.version} live`, async () => { const t0 = performance.now(); await get(`prompts/${r.slug}/labels/production`, { body: { version: k.version, run_id: id } }); await refresh(true); $("fresh").textContent = `Live in ${Math.round(performance.now() - t0)} ms`; }, "main"))));
    }
  }
  if (r.results.length) {
    const by = new Map();
    for (const x of r.results) { const k = x.item + " " + x.model; by.set(k, { ...(by.get(k) || { item: x.item, model: x.model }), [x.version]: x }); }
    const base = r.versions[0], rank = (g) => (r.versions.slice(1).some((v) => g[base]?.correct && g[v] && !g[v].correct) ? 0 : r.versions.some((v) => g[v] && !g[v].correct) ? 1 : 2);
    const rows = [...by.values()].sort((a, b) => rank(a) - rank(b) || a.item - b.item), t = el("table", { class: "cases" });
    const cell = (x, want) => !x ? "…" : el("a", { href: "#trace-" + x.request_id, title: "Open the trace" }, el("span", { class: "state " + (x.error ? "idle" : x.correct ? "" : "bad") }, x.error ? "No answer: " + x.error : x.correct ? "Right" : short(x.output, want)));
    table(t, [["Case"], ["Expected"], ["Model"], ...r.versions.map((v) => ["Version " + v])], rows.map((g) => el("tr", {}, el("td", { class: "wrap" }, Object.entries(r.items[g.item].variables || {}).sort(([, a], [, b]) => (typeof b === "string") - (typeof a === "string")).map(([k, v]) => (typeof v === "string" ? v : `${k.replaceAll("_", " ")}: ${v}`)).join(" · ")), el("td", { class: "wrap" }, show(r.items[g.item].expected)), el("td", {}, g.model),
      r.versions.map((v) => el("td", { class: "wrap" }, cell(g[v], r.items[g.item].expected))))), "");
    parts.push(el("section", {}, el("h2", {}, "Case by case"), el("p", { class: "sub" }, "Answers the new version broke come first"), el("div", { class: "scroll" }, t)));
  }
  $("run").replaceChildren(...parts.filter(Boolean));
}
const said = (x) => (x && typeof x === "object" ? (Object.keys(x).some((k) => k[0] === "$") ? Object.entries(x).map(([k, v]) => `${k.slice(1).replaceAll("_", " ")} ${[v].flat().join(" | ")}`).join(", ") : JSON.stringify(x)) : String(x));
const show = (x) => (x && typeof x === "object" && !Object.keys(x).some((k) => k[0] === "$") ? Object.values(x).map(said).join(", ") : said(x));
function short(output, want) { // for JSON, show only the fields that were tested
  try { const o = JSON.parse(output); return want && typeof want === "object" ? Object.keys(want).map((k) => o[k] ?? "missing").join(", ") : output.slice(0, 160); } catch { return output.slice(0, 160) || "Empty reply"; }
}

Object.assign(PAGES, {
  prompts: { tab: "prompts", load: prompts }, prompt: { tab: "prompts", load: promptPage, prefix: "prompt-" },
  evals: { tab: "evals", load: evals, live: true }, run: { tab: "evals", load: runPage, prefix: "run-" }, dataset: { tab: "evals", load: datasetPage, prefix: "dataset-" },
});
