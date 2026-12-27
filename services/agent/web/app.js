"use strict";
const $ = (id) => document.getElementById(id);
function el(tag, props = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) k.startsWith("on") ? n.addEventListener(k.slice(2), v) : n.setAttribute(k, v);
  n.append(...kids.flat().filter((x) => x !== null && x !== undefined));
  return n;
}
let info, picked;
const BRANDS = { groq: "Groq", google: "Google", openai: "OpenAI", anthropic: "Anthropic", openrouter: "OpenRouter", together: "Together" };
const brand = (p) => BRANDS[p] || p;
const rupees = (x) => "₹" + (x && x < 1 ? x.toPrecision(2) : Math.round(x * 100) / 100);

function choose(o) {
  picked = o;
  $("complaint").value = o.complaint;
  settled();
  document.querySelectorAll(".order").forEach((b) => b.setAttribute("aria-checked", String(b.dataset.id === o.id)));
}
async function load() {
  const r = await fetch("api/orders");
  if (!r.ok) throw new Error("The orders could not be loaded. Reload the page to try again.");
  info = await r.json();
  $("dash").href = info.dashboard;
  $("kept").textContent = info.lasting ? "" : " This copy keeps its records in memory, so a restart clears them.";
  tickets();
  $("orders").replaceChildren(...info.orders.map((o) => el("button", { type: "button", class: "order", role: "radio", "data-id": o.id, onclick: () => choose(o) }, el("b", {}, o.title), el("span", {}, `${o.id}, ${o.restaurant}, ${o.items.map((i) => `${i.name} ₹${i.price}`).join(", ")}`))));
  $("providers").replaceChildren(...info.providers.map((p) => el("label", {}, el("input", { type: "checkbox", value: p }), " " + (BRANDS[p] || p))));
  choose(info.orders[0]);
}

// An order that has been settled stays settled, so the page says so first.
function settled() {
  const o = picked.outcome, what = o.refund_inr ? `₹${o.refund_inr} was refunded` : o.credit_inr ? `₹${o.credit_inr} of credit was given` : o.ticket && !o.ticket_closed ? "It is with a person" : null;
  $("settled").hidden = !what;
  if (what) $("settled").replaceChildren(el("span", {}, `${what} for this order. Ask again to see the rules hold, or `), info.restarts ? el("button", { type: "button", onclick: startAgain }, "start it over") : "pick another", ".");
}
async function startAgain() {
  const r = await fetch(`api/orders/${picked.id}/restart`, { method: "POST" });
  if (r.ok) { picked.outcome = await r.json(); settled(); await refreshTickets(); } else $("settled").textContent = "That did not work. Reload the page and try again.";
}
async function refreshTickets() { info.tickets = (await (await fetch("api/orders")).json()).tickets; tickets(); }
function tickets() {
  const open = info.tickets.filter((t) => !t.closed);
  $("desk").hidden = !info.tickets.length;
  $("tickets").replaceChildren(...info.tickets.slice(0, 8).map((t) => {
    const note = el("input", { "aria-label": `What was done about ${t.order_id}`, placeholder: "What was done", maxlength: "500" });
    return el("li", {}, el("p", {}, el("b", {}, `${t.order_id}, ${t.restaurant}`), el("small", {}, " " + new Date(t.at * 1000).toLocaleString("en-IN", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" }))), el("p", {}, t.summary),
      t.closed ? el("p", {}, el("small", {}, "Closed: " + t.note)) : el("div", { class: "row" }, note, el("button", { type: "button", onclick: async () => {
        const r = await fetch(`api/tickets/${t.order_id}/close`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ note: note.value }) });
        if (r.ok) await refreshTickets(); else { note.value = ""; note.placeholder = "Say what was done first"; note.focus(); }
      } }, "Close")));
  }));
  $("desk-title").textContent = open.length ? `Waiting for a person (${open.length})` : "Handed to a person";
}

const NAMES = { lookup_order: "Looked up the order", get_order_history: "Checked past orders and refunds", search_policy: "Read the refund policy", check_refund_eligibility: "Checked whether a refund is due", get_order: "Looked up the order", get_refund_history: "Checked past orders and refunds", issue_refund: "Asked for a refund", offer_credit: "Offered credit", escalate_to_human: "Handed over to a person" };
function result(e) {
  const r = e.result;
  if (r.refused) return el("span", { class: "bad" }, "Refused by the rules: " + r.refused);
  if (r.error) return el("span", { class: "bad" }, r.error);
  if (r.eligible === false) return el("span", { class: "bad" }, "Not due: " + r.why);
  if (r.eligible) return el("span", { class: "good" }, `₹${r.refund_inr} is due. Nothing refunded yet`);
  if (r.refunded_inr) return el("span", { class: "good" }, `Refunded ₹${r.refunded_inr}`);
  if (r.credit_inr) return el("span", { class: "good" }, `₹${r.credit_inr} credit added`);
  if (r.policies) return r.policies.map((p) => p.title).join(", ");
  if (r.items) return `${r.items.map((i) => `${i.name} ₹${i.price_inr}`).join(", ")}. ${r.minutes_late} minutes late, delivered ${r.hours_since_delivery} hours ago`;
  if ("refunds_last_90_days" in r) return `${r.orders_last_90_days} orders and ${r.refunds_last_90_days} refunds in the last 90 days`;
  return "Done";
}
function step(e) {
  if (e.type === "tool") {
    const args = e.args && Object.keys(e.args).length ? el("p", {}, el("code", {}, JSON.stringify(e.args))) : null;
    return el("li", { class: "tool" }, el("span", {}, "Tool"), el("div", {}, el("p", {}, NAMES[e.name] || "Tool", el("small", {}, ` ${e.name}`)), args, el("p", {}, el("small", {}, result(e)))));
  }
  const tries = (e.attempts || "").split(";").filter((a) => !a.endsWith(":ok")).map((a) => { const [p, why] = a.split(":"); return `${brand(p)} ${why === "chaos" ? "down" : why === "timeout" ? "timed out" : why.replace("http_", "error ")}`; });
  const skipped = [...new Set(tries)];
  return el("li", {}, el("span", {}, "Model"), el("div", {}, el("p", {}, `${e.model} on ${brand(e.provider)}`, skipped.length ? el("small", {}, `, after ${skipped.join(", ")}`) : null),
    el("p", {}, el("small", {}, `${((e.latency_ms || 0) / 1000).toFixed(1)} s, ${rupees(e.cost_inr || 0)}. `, el("a", { href: `${info.dashboard}#trace-${e.request_id}`, target: "_blank", rel: "noopener" }, "See the trace")))));
}
function finish(e) {
  $("reply").textContent = e.message; $("answer").classList.remove("idle");
  if (!e.outcome) { $("steps").append(el("li", { class: "stop" }, el("span", {}, "Stopped"), el("div", {}, el("p", {}, e.problem)))); return; } // nothing can be said about the order
  const o = e.outcome, fact = (k, v) => el("div", {}, el("dt", {}, k), el("dd", {}, v));
  $("facts").replaceChildren(fact("Refund", o.refund_inr ? "₹" + o.refund_inr : "None"), ...(o.credit_inr ? [fact("Credit", "₹" + o.credit_inr)] : []), fact("With a person", o.ticket ? "Yes" : "No"), fact("Model calls", String(e.calls)), fact("Model cost", rupees(e.cost_inr)), fact("Model time", (e.model_ms / 1000).toFixed(1) + " s"));
  $("facts").hidden = false;
  picked.outcome = o; settled(); refreshTickets();
  if (e.problem) $("steps").append(el("li", { class: "stop" }, el("span", {}, "Stopped"), el("div", {}, el("p", {}, e.problem + " A person takes over."))));
}
async function resolve() {
  const b = $("go"), reply = $("reply");
  b.disabled = true; document.body.classList.add("busy"); reply.textContent = "Working on it…"; $("answer").classList.add("idle");
  $("facts").hidden = true; $("steps").replaceChildren(); $("steps-title").hidden = false;
  let text = "", done = false;
  try {
    const r = await fetch("api/resolve", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ order_id: picked.id, complaint: $("complaint").value, fail_providers: [...document.querySelectorAll("#providers input:checked")].map((x) => x.value) }) });
    if (!r.ok) throw new Error(r.status === 422 ? "Write a complaint first, up to 2,000 characters." : "The agent did not start. Try again.");
    const reader = r.body.pipeThrough(new TextDecoderStream()).getReader();
    for (let buf = ""; ; ) {
      const { value, done: end } = await reader.read();
      if (end) break;
      buf += value;
      const parts = buf.split("\n\n"); buf = parts.pop();
      for (const p of parts) {
        const e = JSON.parse(p.slice(6));
        if (e.type === "text") { text += e.text; reply.textContent = text; $("answer").classList.remove("idle"); }
        else if (e.type === "aside") { text = ""; reply.textContent = "Working on it…"; $("answer").classList.add("idle"); }
        else if (e.type === "done") { done = true; finish(e); }
        else $("steps").append(step(e));
      }
    }
    if (!done) throw new Error("The connection dropped before the agent finished. Try again.");
  } catch (e) { reply.textContent = e.message; $("answer").classList.add("idle"); }
  b.disabled = false; document.body.classList.remove("busy");
}
$("go").addEventListener("click", resolve);
load().catch((e) => ($("reply").textContent = e.message));
