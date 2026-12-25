"use strict";
// The platform's MCP server: how to connect an assistant, and each tool to try here.

let calls = 0;
async function rpc(method, params) {
  const r = await fetch("mcp", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ jsonrpc: "2.0", id: ++calls, method, params }) });
  const m = await r.json();
  if (!r.ok || m.error) throw new Error(m.error?.message || m.error || "The MCP server did not answer.");
  return m.result;
}
async function mcpPage() {
  const { tools } = await rpc("tools/list"), at = new URL("mcp", location.href).href.split("#")[0];
  const command = `claude mcp add --transport http tomato ${at} --header "Authorization: Bearer <platform password>"`, box = el("pre", { class: "copy" }, command);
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
  $("mcp").replaceChildren(head("Assistants", "Connect Claude or any MCP client, and ask things like \u201cwhich team spent the most yesterday, and why?\u201d. It can only read."),
    el("section", { class: "card" }, el("h2", {}, "Connect"), el("p", { class: "sub" }, "The address is for assistants, not for a browser tab. In Claude Code, run this once:"), box, el("div", { class: "row" }, act("Copy", async () => { try { await navigator.clipboard.writeText(command); } catch { getSelection().selectAllChildren(box); } }))),
    el("section", {}, el("h2", {}, "Try it here"), el("p", { class: "sub" }, "These are the same calls an assistant makes, with live answers."), ...tools.map(card)));
}
Object.assign(PAGES, { mcp: { tab: "mcp", load: mcpPage } });
