// How a conversation is shown: replies with their formatting, tool calls and JSON as
// fields. Everything is made with el(), so nothing a model writes can become markup.

// inline turns **bold**, *italics*, `code` and [links](https://…) into nodes.
function inline(text) {
  const out = [];
  for (const p of String(text).split(/(\*\*[^*\n]+\*\*|`[^`\n]+`|\[[^\]\n]+\]\(https?:\/\/[^)\s]+\)|(?<![\w*])\*[^*\s][^*\n]*\*(?![\w*]))/)) {
    const link = /^\[([^\]]+)\]\((https?:\/\/[^)\s]+)\)$/.exec(p);
    if (!p) continue;
    if (p.length > 4 && p.startsWith("**") && p.endsWith("**")) out.push(el("b", {}, marked(p.slice(2, -2))));
    else if (p.length > 2 && p.startsWith("`") && p.endsWith("`")) out.push(el("code", {}, p.slice(1, -1)));
    else if (link) out.push(el("a", { href: link[2], target: "_blank", rel: "noopener noreferrer" }, link[1]));
    else if (p.length > 2 && p.startsWith("*") && p.endsWith("*")) out.push(el("i", {}, marked(p.slice(1, -1))));
    else out.push(...marked(p));
  }
  return out;
}

// prose shows the part of Markdown that models write: headings, lists, tables, code.
function prose(text) {
  const lines = String(text).split("\n"), out = [], cells = (l) => l.trim().replace(/^\||\|$/g, "").split("|").map((c) => c.trim());
  const item = /^\s*(?:[-*•]|(\d+)[.)])\s+(.*)$/, special = (l) => /^\s*(#{1,6} |```|\|)/.test(l) || item.test(l) || /^\s*([-*_])(\s*\1){2,}\s*$/.test(l);
  for (let i = 0; i < lines.length; ) {
    const l = lines[i];
    if (!l.trim()) { i++; continue; }
    if (/^\s*```/.test(l)) {
      const from = ++i;
      while (i < lines.length && !/^\s*```/.test(lines[i])) i++;
      out.push(el("pre", { class: "code" }, marked(lines.slice(from, i++).join("\n"))));
    } else if (/^\s*#{1,6} /.test(l)) { out.push(el("h3", {}, inline(l.replace(/^\s*#+ /, "")))); i++; }
    else if (/^\s*([-*_])(\s*\1){2,}\s*$/.test(l)) { out.push(el("hr")); i++; }
    else if (/^\s*\|/.test(l) && /^\s*\|?[\s:|-]+\|[\s:|-]*$/.test(lines[i + 1] || "")) {
      const rows = [];
      for (i += 2; i < lines.length && /^\s*\|/.test(lines[i]); i++) rows.push(cells(lines[i]));
      out.push(el("div", { class: "scroll" }, el("table", {}, el("thead", {}, el("tr", {}, cells(l).map((c) => el("th", {}, inline(c))))), el("tbody", {}, rows.map((r) => el("tr", {}, r.map((c) => el("td", {}, inline(c.replace(/<br\s*\/?>/gi, " "))))))))));
    } else if (item.test(l)) {
      const first = item.exec(l), kids = [];
      while (i < lines.length && item.test(lines[i]) && !item.exec(lines[i])[1] === !first[1]) {
        let t = item.exec(lines[i++])[2];
        while (i < lines.length && lines[i].trim() && !special(lines[i])) t += " " + lines[i++].trim();
        kids.push(el("li", {}, inline(t)));
        while (i + 1 < lines.length && !lines[i].trim() && item.test(lines[i + 1])) i++;
      }
      out.push(first[1] ? el("ol", { start: first[1] }, kids) : el("ul", {}, kids));
    } else {
      const part = [lines[i++]];
      while (i < lines.length && lines[i].trim() && !special(lines[i])) part.push(lines[i++]);
      out.push(el("p", {}, part.flatMap((x, k) => (k ? [el("br"), ...inline(x)] : inline(x)))));
    }
  }
  return el("div", { class: "prose" }, out);
}

// fields shows a JSON value as names and values.
function fields(v) {
  if (v === null || typeof v !== "object") return el("span", {}, marked(v === null ? "none" : v === true ? "yes" : v === false ? "no" : v));
  if (Array.isArray(v)) return v.every((x) => x === null || typeof x !== "object") ? el("span", {}, marked(v.join(", ") || "none")) : el("ol", {}, v.map((x) => el("li", {}, fields(x))));
  const keys = Object.entries(v);
  return keys.length ? el("dl", {}, keys.map(([k, x]) => el("div", {}, el("dt", {}, k.replace(/_/g, " ")), el("dd", {}, fields(x))))) : el("span", { class: "muted" }, "nothing");
}

const asData = (s) => { try { const v = JSON.parse(s); return v && typeof v === "object" ? v : null; } catch { return null; } };
const toolCall = (name, args) => { const v = asData(args || "{}"); return el("div", { class: "call" }, el("b", {}, name), v ? (Object.keys(v).length ? fields(v) : null) : el("pre", {}, marked(args))); };

// replyView shows one reply or tool result. A tool call is stored as name({…}), one on a line.
function replyView(text) {
  const data = asData(text);
  if (data) return [fields(data)];
  const calls = String(text).split("\n").map((l) => /^([\w-]+)\((\{.*\})\)$/.exec(l)), first = calls.findIndex((c) => c);
  if (first < 0 || calls.slice(first).some((c) => !c)) return [prose(text)];
  const before = String(text).split("\n").slice(0, first).join("\n");
  return [before.trim() ? prose(before) : null, ...calls.slice(first).map((c) => toolCall(c[1], c[2]))];
}
