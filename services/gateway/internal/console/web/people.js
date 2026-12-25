"use strict";
// Who may sign in, and as what. Shares helpers with app.js, registry.js and teams.js.

const DOES = { admin: "Everything, including people, teams, budgets and keys", builder: "Prompts, evals and experiments. Sees the rest", viewer: "Sees everything, changes nothing", team: "Sees one team's own spend, requests and settings" };

function personForm(p, submit, label) {
  const name = el("input", { value: p.name, autocomplete: "off" }), mail = el("input", { type: "email", value: p.email, autocomplete: "off" }), role = el("select", {}, Object.entries(ROLES).map(([k, v]) => el("option", { value: k }, v)));
  const team = el("input", { value: p.team || "", autocomplete: "off", placeholder: "e.g. support-chat" }), pick = field("Team", team), about = el("small", { class: "muted" });
  role.value = p.role;
  const explain = () => { about.textContent = DOES[role.value]; pick.hidden = role.value !== "team"; };
  role.addEventListener("change", explain); explain();
  return el("form", { class: "editor", onsubmit: (e) => e.preventDefault() }, el("div", { class: "fields" }, field("Name", name), field("Email", mail), el("label", { class: "stack" }, el("span", {}, "Role"), role, about), pick),
    el("div", { class: "row" }, act(label, () => submit({ name: name.value, email: mail.value, role: role.value, team: role.value === "team" ? team.value : "" }), "main")));
}
function handOver(x) {
  openForm("Pass this on", `${x.email} signs in with this password once, then chooses their own. It is not shown again.`, el("div", { class: "row" }, el("input", { value: x.password, readonly: "", "aria-label": "First password", onfocus: (e) => e.target.select() }), act("Done", async () => { closeForm(); await refresh(); }, "main")));
}
async function people() {
  const rows = await get("people"), t = el("table"), edit = (p, extra) => get("people/" + p.id, { method: "PUT", body: { name: p.name, email: p.email, role: p.role, team: p.team || "", ...extra } });
  table(t, [["Name"], ["Role"], ["Last signed in"], ["State"], [""]], rows.map((p) => el("tr", {}, el("td", {}, el("b", {}, p.name), el("small", {}, p.email)), el("td", {}, ROLES[p.role], p.team ? el("small", {}, p.team) : null), el("td", {}, p.last_login ? day(p.last_login) : el("span", { class: "muted" }, "Never")),
    el("td", {}, el("span", { class: "state " + (p.disabled_at ? "idle" : p.must_change ? "warn" : "") }, p.disabled_at ? "Off" : p.must_change ? "Has a first password" : "Active")),
    el("td", {}, el("div", { class: "row tight" }, act("Change", () => openForm("Change " + p.name, null, personForm(p, async (v) => { await get("people/" + p.id, { method: "PUT", body: { ...v, enabled: !p.disabled_at } }); closeForm(); await refresh(); }, "Save"))),
      act("New password", async () => { if (confirm(`Give ${p.name} a new first password? They are signed out everywhere.`)) handOver(await get(`people/${p.id}/reset`, { body: {} })); }), act(p.disabled_at ? "Turn on" : "Turn off", async () => { await edit(p, { enabled: !!p.disabled_at }); await refresh(); }))))), "Only the platform password works so far. Add the people who need to look in.");
  $("people").replaceChildren(head("People", "Everyone signs in as themselves, sees what their role allows, and is named beside each change they make.", act("Add a person", () => openForm("Add a person", "They get a first password to use once.", personForm({ name: "", email: "", role: "viewer" }, async (v) => handOver(await get("people", { body: v })), "Add")), "main")),
    el("div", { class: "scroll" }, t), el("section", { class: "card" }, el("h2", {}, "What each role may do"), el("dl", { class: "facts" }, Object.entries(DOES).map(([k, v]) => el("div", {}, el("dt", {}, ROLES[k]), el("dd", {}, v))))));
}
Object.assign(PAGES, { people: { tab: "people", load: people } });
