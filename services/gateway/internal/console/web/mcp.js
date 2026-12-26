"use strict";
// The platform's MCP server: keys to connect an assistant, and each tool to try here.

let calls = 0;
async function rpc(method, params) {
  const r = await fetch("mcp", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ jsonrpc: "2.0", id: ++calls, method, params }) });
  const m = await r.json();
  if (!r.ok || m.error) throw new Error(m.error?.message || m.error || "The MCP server did not answer.");
  return m.result;
}
const command = (key) => `claude mcp add --transport http tomato ${new URL("mcp", location.href).href.split("#")[0]} --header "Authorization: Bearer ${key}"`;
const SCOPES = { all: "Everything it can read", numbers: "Totals only, no prompts or replies" };
function showKey(k) {
  const box = el("pre", { class: "copy" }, command(k.key));
  openForm("Connect the assistant", "Run this once on the computer it runs on. The key is not shown again, and it can be cancelled here at any time.", box,
    el("div", { class: "row" }, act("Copy", async () => { try { await navigator.clipboard.writeText(command(k.key)); } catch { getSelection().selectAllChildren(box); } }), act("Done", async () => { closeForm(); await refresh(); }, "main")));
}
function keyForm() {
  const name = el("input", { autocomplete: "off", placeholder: "e.g. Asha's laptop", maxlength: "60" }), scope = el("select", {}, Object.entries(SCOPES).map(([k, v]) => el("option", { value: k }, v))), days = el("select", {}, [["30", "30 days"], ["90", "90 days"], ["365", "A year"]].map(([k, v]) => el("option", { value: k }, v)));
  days.value = "90";
  openForm("New assistant key", "One for each person or computer, so that one can be cancelled without the others.", el("form", { class: "editor", onsubmit: (e) => e.preventDefault() }, el("div", { class: "fields" }, field("Whose is it?", name), field("What may it read?", scope), field("How long does it last?", days)),
    el("div", { class: "row" }, act("Make the key", async () => showKey(await get("keys", { body: { name: name.value, scope: scope.value, days: Number(days.value) } })), "main"))));
}
function keyTable(keys) {
  const t = el("table");
  table(t, [["Key"], ["May read"], ["Last used"], ["State"], [""]], keys.map((k) => {
    const over = k.revoked_at ? "Cancelled by " + k.revoked_by : new Date(k.expires_at) < new Date() ? "Ran out" : null;
    return el("tr", {}, el("td", {}, el("b", {}, k.name), el("small", {}, `Made by ${k.created_by}, ${day(k.created_at)}`)), el("td", {}, SCOPES[k.scope]), el("td", {}, k.last_used ? day(k.last_used) : el("span", { class: "muted" }, "Never")),
      el("td", {}, el("span", { class: "state " + (over ? "idle" : "") }, over || "Works until " + day(k.expires_at))),
      el("td", {}, over ? null : el("div", { class: "row tight" }, act("Replace", async () => { if (confirm(`Give ${k.name} a new key? The old one stops at once.`)) showKey(await get(`keys/${k.id}/rotate`, { body: {} })); }), act("Cancel", async () => { if (confirm(`Cancel the key for ${k.name}? It stops at once.`)) { await get(`keys/${k.id}/cancel`, { body: {} }); await refresh(); } }))));
  }), "No keys yet.");
  return el("div", { class: "scroll" }, t);
}
async function mcpPage() {
  const [{ tools }, keys] = await Promise.all([rpc("tools/list"), can("keys") ? get("keys") : []]);
  const card = (t) => {
    const fields = Object.entries(t.inputSchema.properties).map(([k, p]) => [k, p.enum ? el("select", { "aria-label": k }, el("option", { value: "" }, k.replaceAll("_", " ")), p.enum.map((v) => el("option", { value: v }, v))) : el("input", { "aria-label": k, placeholder: k.replaceAll("_", " "), title: p.description, size: "22" })]);
    const out = el("pre", { hidden: "" });
    return el("div", { class: "tool" }, el("div", {}, el("div", {}, el("b", {}, t.name), el("p", {}, t.description)), act("Run", async () => {
      const r = await rpc("tools/call", { name: t.name, arguments: Object.fromEntries(fields.filter(([, f]) => f.value.trim()).map(([k, f]) => [k, f.value.trim()])) });
      const text = r.content[0].text;
      let shown = text;
      try { shown = JSON.stringify(JSON.parse(text), null, 2); } catch { /* an explanation, not data */ }
      out.textContent = shown.length > 6000 ? shown.slice(0, 6000) + "\n… cut short here" : shown;
      out.hidden = false;
    }), fields.length ? el("div", { class: "row" }, fields.map(([, f]) => f)) : null), out);
  };
  $("mcp").replaceChildren(head("Assistants", "Connect Claude or any MCP client, and ask things like \u201cwhich team spent the most yesterday, and why?\u201d. It can only read.", only("keys", () => act("New key", keyForm, "main"))),
    el("section", {}, el("h2", {}, "Keys"), el("p", { class: "sub" }, can("keys") ? "Each assistant connects with a key of its own. A key opens nothing else here, and stops working on its own." : "Each assistant connects with a key of its own. Ask an admin to make one for you."), can("keys") ? keyTable(keys) : null),
    el("section", {}, el("h2", {}, "Try it here"), el("p", { class: "sub" }, "These are the same calls an assistant makes, with live answers."), ...tools.map(card)));
}
Object.assign(PAGES, { mcp: { tab: "mcp", load: mcpPage } });
