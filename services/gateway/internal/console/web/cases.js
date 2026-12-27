"use strict";
// Bringing test cases in from a file. Files name their columns in their own way, so a
// person says what each one is; the page only guesses first.

function parseCSV(text) {
  text = text.replace(/^\uFEFF/, "");
  const top = text.split("\n", 1)[0], sep = [",", ";", "\t"].sort((a, b) => top.split(b).length - top.split(a).length)[0];
  const rows = [[]]; let cell = "", quoted = false;
  for (let i = 0; i < text.length; i++) {
    const ch = text[i];
    if (quoted) { if (ch !== '"') cell += ch; else if (text[i + 1] === '"') { cell += '"'; i++; } else quoted = false; }
    else if (ch === '"' && cell === "") quoted = true;
    else if (ch === sep) { rows.at(-1).push(cell); cell = ""; }
    else if (ch === "\n") { rows.at(-1).push(cell.replace(/\r$/, "")); cell = ""; rows.push([]); }
    else cell += ch;
  }
  if (quoted) throw new Error("A quotation mark in the file is never closed.");
  rows.at(-1).push(cell.replace(/\r$/, ""));
  const full = rows.filter((r) => r.some((c) => c.trim() !== "")), heads = (full.shift() || []).map((h, i) => h.trim() || `column ${i + 1}`);
  if (new Set(heads).size < heads.length) throw new Error("Two columns have the same name.");
  full.forEach((r, i) => { if (r.length !== heads.length) throw new Error(`Row ${i + 2} has ${r.length} columns; the first row has ${heads.length}.`); });
  return full.map((r) => Object.fromEntries(heads.map((h, i) => [h, r[i]])));
}
// A JSON array, one object to a line, or an object with one list in it.
function parseJSON(text) {
  let v;
  try { v = JSON.parse(text); } catch {
    try { v = text.split("\n").filter((l) => l.trim()).map((l) => JSON.parse(l)); } catch { throw new Error("The file is not valid JSON."); }
  }
  if (v && !Array.isArray(v) && typeof v === "object") v = Object.values(v).find(Array.isArray) || [v];
  if (!Array.isArray(v) || !v.length || v.some((x) => !x || typeof x !== "object" || Array.isArray(x))) throw new Error("The file needs a list of objects, one for each case.");
  return v;
}
// {"variables": {"a": 1}, "expected": {...}} becomes columns "variables.a", "expected.b".
function flat1(row) {
  const out = {};
  for (const [k, v] of Object.entries(row)) if (/^(variables|inputs?|expected|notes)$/i.test(k) && v && typeof v === "object" && !Array.isArray(v) && !Object.keys(v).some((x) => x[0] === "$")) for (const [n, x] of Object.entries(v)) out[k + "." + n] = x; else out[k] = v;
  return out;
}
const tidy = (s) => s.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, "_").replace(/^_|_$/g, "");
const CHECKS = { is: "is exactly", contains: "contains", any: "contains one of", not: "does not contain", one: "is one of", max: "is at most", min: "is at least", pattern: "matches the pattern", words: "has at most this many words" };
const listed = (v) => (Array.isArray(v) ? v : String(v).split("|").map((x) => x.trim()).filter(Boolean));
function rule(check, v, where) {
  const n = () => { const x = Number(v); if (v === "" || Number.isNaN(x)) throw new Error(`${where} is not a number.`); return x; };
  return { is: () => v, contains: () => ({ $contains: listed(v) }), any: () => ({ $any: listed(v) }), not: () => ({ $not_contains: listed(v) }), one: () => ({ $one_of: listed(v) }), max: () => ({ $max: n() }), min: () => ({ $min: n() }), pattern: () => ({ $matches: String(v) }), words: () => ({ $max_words: n() }) }[check]();
}
// Text from a CSV becomes a number or true/false only if the whole column is.
function typed(rows, col, want) {
  const v = rows.map((r) => r[col]).filter((x) => x !== "" && x !== undefined && x !== null), strings = v.every((x) => typeof x === "string");
  if (want === "string") return (x) => (typeof x === "string" ? x : JSON.stringify(x));
  if (!strings || !v.length) return (x) => x;
  if ((want === "number" || !want) && v.every((x) => !Number.isNaN(Number(x)) && (want || String(Number(x)) === x.trim()))) return (x) => (x === "" ? x : Number(x));
  if ((want === "boolean" || !want) && v.every((x) => /^(true|false)$/i.test(x.trim()))) return (x) => (x === "" ? x : x.trim().toLowerCase() === "true");
  return (x) => x;
}

async function importCases(into) {
  const list = await get("prompts"), file = el("input", { type: "file", accept: ".csv,.tsv,.json,.jsonl,text/csv,application/json" }), name = el("input", { autocomplete: "off", value: into || "", placeholder: "e.g. refund_cases_july", ...(into ? { readonly: "" } : {}) });
  const pick = el("select", {}, el("option", { value: "" }, "Not chosen yet"), list.map((p) => el("option", { value: p.slug }, p.slug))), step = el("div"), test = el("input", { type: "checkbox" });
  if (into) pick.value = list.find((p) => p.slug === (into && lastTested[into]))?.slug || "";
  let rows = null, cols = [], vars = {};
  const draw = async () => {
    if (!rows) return;
    vars = {};
    if (pick.value) { const p = await get("prompts/" + encodeURIComponent(pick.value)); vars = p.versions[0].body.variables || {}; }
    const heads = [...new Set(rows.flatMap((r) => Object.keys(r)))], known = Object.keys(vars);
    cols = heads.map((h) => {
      const t = tidy(h), bare = t.replace(/^(variables?|inputs?|expected|expect|want|notes?)_/, ""), hit = known.find((k) => tidy(k) === t || tidy(k) === bare), exp = /^(expected|expect|want)_/.test(t);
      const role = el("select", { "aria-label": `What ${h} is` }, [["var", "Input to the prompt"], ["exp", "Expected field"], ["all", "Expected reply, whole"], ["note", "Note, not sent or marked"], ["skip", "Leave out"]].map(([v, l]) => el("option", { value: v }, l)));
      role.value = /^expected\./i.test(h) ? "exp" : /^(expected|answer|ideal|output|label|expected_(output|answer|reply))$/.test(t) ? "all" : exp ? "exp" : hit ? "var" : /^notes?_/.test(t) || known.length ? "note" : "var";
      const called = el("input", { value: role.value === "var" ? hit || bare : bare, "aria-label": `Name for ${h}`, size: "16" }), check = el("select", { "aria-label": `How to check ${h}` }, Object.entries(CHECKS).map(([v, l]) => el("option", { value: v }, l)));
      const show = () => { called.hidden = !["var", "exp"].includes(role.value); check.hidden = !["exp", "all"].includes(role.value); warn(); };
      role.addEventListener("change", show); called.addEventListener("input", () => warn());
      return { h, role, called, check, show };
    });
    const t = el("table"), eg = (h) => { const v = rows.map((r) => r[h]).find((x) => x !== "" && x !== undefined); return String(typeof v === "object" ? JSON.stringify(v) : v ?? "").slice(0, 60); };
    table(t, [["Column"], ["What it is"], ["Called"], ["The reply"]], cols.map((c) => el("tr", {}, el("td", {}, el("b", {}, c.h), el("small", {}, eg(c.h))), el("td", {}, c.role), el("td", {}, c.called), el("td", {}, c.check))), "");
    step.replaceChildren(el("p", { class: "sub" }, `${count(rows.length)} cases found. Say what each column is.`), el("div", { class: "scroll" }, t), el("p", { class: "sub", id: "import-warn" }), el("p", { class: "sub" }, "Several words in one cell, for contains or one of, are separated by |."));
    cols.forEach((c) => c.show());
  };
  const warn = () => {
    const node = step.querySelector("#import-warn"); if (!node) return;
    const has = cols.filter((c) => c.role.value === "var").map((c) => c.called.value.trim()), need = Object.keys(vars), missing = need.filter((k) => !has.includes(k)), extra = need.length ? has.filter((k) => !need.includes(k)) : [];
    node.textContent = [missing.length ? `${pick.value} also needs ${missing.join(", ")}.` : "", extra.length ? `${pick.value} does not use ${extra.join(", ")}; make it a note.` : "", rows.length < 20 ? "A prompt needs at least 20 cases before it can go live on them." : ""].filter(Boolean).join(" ");
  };
  const build = () => {
    if (!rows) throw new Error("Choose a file first.");
    const of = (r) => cols.filter((c) => c.role.value === r), whole = of("all"), exp = of("exp");
    if (whole.length > 1) throw new Error("Only one column can be the whole expected reply.");
    if (whole.length && exp.length) throw new Error("Expect either the whole reply or fields of it, not both.");
    if (!whole.length && !exp.length) throw new Error("Say which column holds the expected answer.");
    const asked = Object.fromEntries(cols.map((c) => [c.h, typed(rows, c.h, c.role.value === "var" ? vars[c.called.value.trim()] : whole.includes(c) ? "string" : null)]));
    return rows.map((r, i) => {
      const out = { variables: {}, expected: {} }, val = (c) => asked[c.h](r[c.h]), where = (c) => `Case ${i + 1}, ${c.h}`;
      for (const c of of("var")) if (r[c.h] !== undefined) out.variables[c.called.value.trim()] = val(c);
      for (const c of exp) if (r[c.h] !== "" && r[c.h] !== undefined) out.expected[c.called.value.trim()] = typeof r[c.h] === "object" ? r[c.h] : rule(c.check.value, val(c), where(c)); // an empty cell expects nothing
      if (whole[0]) { const v = r[whole[0].h]; out.expected = typeof v === "object" && v ? v : rule(whole[0].check.value, val(whole[0]), where(whole[0])); }
      for (const c of of("note")) if (r[c.h] !== "" && r[c.h] !== undefined) (out.notes ||= {})[c.h.replace(/^notes\./, "")] = r[c.h];
      return out;
    });
  };
  file.addEventListener("change", async () => {
    const f = file.files[0]; if (!f) return;
    try {
      const text = await f.text(); rows = (/^\s*[[{]/.test(text) ? parseJSON(text) : parseCSV(text)).map(flat1);
      if (!rows.length) throw new Error("The file has no cases in it.");
      if (rows.length > 500) throw new Error(`The file has ${rows.length} cases; the most is 500.`);
      if (!name.value) name.value = tidy(f.name.replace(/\.\w+$/, ""));
      sheet.querySelector(".oops").hidden = true; await draw();
    } catch (e) { rows = null; step.replaceChildren(); fail(e); }
  });
  pick.addEventListener("change", draw);
  openForm(into ? "Import into " + into : "Import test cases", into ? "The cases in the file replace the ones here. Finished evals keep theirs." : "From a CSV or JSON file, with one case to a row. Column names can be anything.", el("form", { class: "editor", onsubmit: (e) => e.preventDefault() },
    el("div", { class: "fields" }, field("File", file), field("For the prompt", pick), field("Name", name)), step, el("label", {}, test, " Test each new version of this prompt on these"),
    el("div", { class: "row" }, act("Import", async () => {
      if (test.checked && !pick.value) throw new Error("Choose the prompt to test first.");
      const n = name.value.trim(), items = build();
      if (!into && (await get("datasets")).some((s) => s.name === n) && !confirm(`${n} exists already. Replace its cases?`)) return;
      await get("datasets/" + encodeURIComponent(n), { method: "PUT", body: items });
      if (test.checked) await get(`prompts/${encodeURIComponent(pick.value)}/tests`, { method: "PUT", body: { dataset: n } });
      closeForm(); if (location.hash === "#dataset-" + n) await refresh(); else location.hash = "dataset-" + n;
    }, "main"))));
}
let lastTested = {};
function exportCases(set, kind) {
  const plainRow = (i) => ({ ...Object.fromEntries(Object.entries(i.variables || {})), ...(typeof i.expected === "object" && !Object.keys(i.expected).some((k) => k[0] === "$") ? Object.fromEntries(Object.entries(i.expected).map(([k, v]) => ["expected." + k, v])) : { expected: i.expected }), ...Object.fromEntries(Object.entries(i.notes || {}).map(([k, v]) => ["notes." + k, v])) });
  const rows = set.items.map(plainRow), heads = [...new Set(rows.flatMap(Object.keys))], q = (v) => { const s = v === undefined ? "" : typeof v === "object" ? JSON.stringify(v) : String(v); return /[",\n]/.test(s) ? `"${s.replaceAll('"', '""')}"` : s; };
  const text = kind === "csv" ? "\uFEFF" + [heads, ...rows.map((r) => heads.map((h) => r[h]))].map((r) => r.map(q).join(",")).join("\r\n") : JSON.stringify(set.items, null, 2);
  const a = el("a", { href: URL.createObjectURL(new Blob([text], { type: kind === "csv" ? "text/csv" : "application/json" })), download: `${set.name}.${kind}` });
  a.click(); setTimeout(() => URL.revokeObjectURL(a.href), 1000);
}
