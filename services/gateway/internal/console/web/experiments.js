"use strict";
// Shadow traffic and A/B tests. Shares helpers with app.js and registry.js.

const KIND = { shadow: "Shadow", ab: "A/B test" };
const where = (e) => e.team || "Every team";
const running = (e) => el("span", { class: "state " + (e.stopped_at ? "idle" : "") }, e.stopped_at ? "Stopped" : "Running");

async function experiments() {
  const [rows, over] = await Promise.all([get("experiments"), get("overview?hours=1")]), t = el("table");
  table(t, [["Experiment"], ["Kind"], ["Model on trial"], ["Where"], ["Share", 1], ["State"], ["Tried", 1]], rows.map((e) => el("tr", {}, el("td", {}, el("a", { href: "#experiment-" + e.name }, e.name)), el("td", {}, KIND[e.kind]), el("td", {}, e.model),
    el("td", {}, where(e)), num(e.percent + "%"), el("td", {}, running(e)), num(count(e.tried)))), "No experiments yet.");
  $("experiments").replaceChildren(head("Experiments", "Try a model on real traffic before relying on it.", only("experiments", () => act("New experiment", () => newExperiment(over), "main"))), el("div", { class: "scroll" }, t));
}
function newExperiment(over) {
  const models = [...new Set((over.health || []).flatMap((g) => g.models.map((m) => m.model)))].sort();
  const name = el("input", { size: "24", placeholder: "e.g. try-gemini", autocomplete: "off" }), kind = el("select", {}, el("option", { value: "shadow" }, "Shadow: compare in private"), el("option", { value: "ab" }, "A/B test: some callers get it"));
  const model = el("select", {}, models.map((m) => el("option", { value: m }, m))), team = el("input", { size: "24", placeholder: "Every team", autocomplete: "off" }), part = el("input", { type: "number", min: 1, max: 100, value: 10 });
  const least = el("input", { type: "number", min: 1, max: 50, value: 5 }), about = el("p", { class: "sub" }), leastField = field("Smallest difference that matters, points", least, "Fixed once the test has started");
  const explain = () => (about.textContent = kind.value === "shadow" ? "The model gets a copy of each chosen request after the caller has been answered. Nobody sees its replies but you. It costs extra, up to the shadow budget." : "Chosen callers are answered by the model on trial, and always the same ones. If it fails, the usual models step in. Callers who name a model are left out.", leastField.hidden = kind.value === "shadow");
  kind.addEventListener("change", explain); explain();
  openForm("New experiment", null, about, el("form", { class: "editor", onsubmit: (e) => e.preventDefault() }, el("div", { class: "fields" }, field("Name", name), field("Kind", kind), field("Model on trial", model), field("Team", team, "Empty for every team"), field("Share of requests, %", part), leastField),
    el("div", { class: "row" }, act("Start", async () => { const e = await get("experiments", { body: { name: name.value.trim(), kind: kind.value, model: model.value, team: team.value.trim(), percent: Number(part.value), matters: Number(least.value) } }); location.hash = "experiment-" + e.name; }, "main"))));
}

async function experimentPage(id) {
  const e = await get("experiments/" + encodeURIComponent(id)), t = el("table"), label = { a: e.kind === "ab" ? "As usual" : "What callers got", b: e.model, shadow: e.model };
  const cell = (f) => e.arms.map((a) => num(f(a))), line = (what, f) => el("tr", {}, el("td", {}, what), cell(f));
  const money = (x) => (x === null ? "–" : rupees(x));
  table(t, [[""], ...e.arms.map((a) => [label[a.arm], 1])], e.arms.some((a) => a.requests) ? [line("Requests", (a) => count(a.requests)), line("Answered from the cache", (a) => count(a.cached)), line("Failed", (a) => pct(a.failed, a.requests)), line("Needed another model", (a) => pct(a.rescued, a.requests)),
    line("Response time, p50", (a) => ms(a.p50)), line("Response time, p95", (a) => ms(a.p95)), line("First token, p50", (a) => ms(a.ttft)), line("Cost per 1,000 requests", (a) => money(a.cost_per_1000)),
    ...(e.kind === "ab" ? [line("Average score from callers", (a) => (a.scores ? `${(100 * a.score).toFixed(0)}% of ${count(a.scores)}` : "None yet"))] : [])] : [], "No request has been part of this yet.");
  const q = e.quality, points = (x) => `${x > 0 ? "+" : ""}${(100 * x).toFixed(1)}`, least = Math.round(100 * e.matters);
  const says = { better: `${label.b} is better.`, worse: `${label.b} is worse.`, same: `They are equally good: any difference is under ${least} points.`, open: "Not settled yet." };
  const quality = e.kind !== "ab" ? null : !q ? el("p", {}, "Quality is compared once both arms have been used.") : q.needed ? el("p", {}, `Quality is compared once ${q.needed} callers in each arm have sent a score to POST /v1/feedback.`)
    : q.verdict === "split" ? el("p", {}, el("span", { class: "state bad" }, "Do not trust this test."), ` ${count(q.callers[0])} callers were answered as usual and ${count(q.callers[1])} by the model on trial, which is not the split that was asked for. Something other than chance decides who gets which.`)
    : el("div", {}, el("p", {}, el("b", {}, says[q.verdict]), ` The difference in score is ${points(q.diff)} points, and somewhere between ${points(q.low)} and ${points(q.high)}.${q.missing ? ` About ${count(q.missing)} more callers would settle a difference of ${least} points.` : ""}`),
      el("p", { class: "sub" }, "You can look as often as you like: this range is right 95% of the time even if you check it after every score. Several scores from one caller count as one opinion."));
  const pairs = (e.pairs || []).map((p) => el("div", { class: "pairs" }, el("div", {}, el("span", { class: "muted" }, "asked"), messages(p.input).at(-1)?.querySelector("pre") || "–"),
    el("div", {}, el("a", { class: "muted", href: "#trace-" + p.request_id }, `${p.model}, ${ms(p.latency_ms)}, ${rupees(p.cost)}`), el("pre", {}, p.output || "–")),
    el("div", {}, el("a", { class: "muted", href: "#trace-" + p.shadow_id }, `${e.model}, ${ms(p.shadow_ms)}, ${rupees(p.shadow_cost)}`), el("pre", {}, p.shadow_output || "No reply"))));
  $("experiment").replaceChildren(...[el("a", { href: "#experiments", class: "back" }, "← All experiments"),
    el("section", {}, head(e.name, `${KIND[e.kind]}: ${e.model} on ${e.percent}% of requests from ${e.team || "every team"}. Started ${day(e.started_at)}${e.stopped_at ? `, stopped ${day(e.stopped_at)}` : ""}.`, running(e), e.stopped_at || !can("experiments") ? null : act("Stop", async () => { await get(`experiments/${id}/stop`, { body: {} }); await refresh(); })),
      el("div", { class: "scroll" }, t), quality, e.comparable ? el("p", {}, `${count(e.same)} of the latest ${count(e.comparable)} replies were identical. Differently worded replies can be just as good, so read some below.`) : null),
    pairs.length ? el("section", {}, el("h2", {}, "Side by side"), pairs) : null].filter(Boolean));
}

Object.assign(PAGES, { experiments: { tab: "experiments", load: experiments, live: true }, experiment: { tab: "experiments", load: experimentPage, prefix: "experiment-", live: true } });
