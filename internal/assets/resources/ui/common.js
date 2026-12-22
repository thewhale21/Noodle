// Helpers shared by the settings window and the installer.
const $ = (s, r = document) => r.querySelector(s);
const $$ = (s, r = document) => [...r.querySelectorAll(s)];
const esc = s => String(s).replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

async function api(name, body) {
  const r = await fetch("/api/" + name, { method: "POST", headers: { "X-Noodle-Token": window.__T, "Content-Type": "text/plain" }, body: JSON.stringify(body || {}) });
  const j = await r.json();
  if (!j.ok) throw new Error(j.error || "Something went wrong");
  return j.data;
}

function toast(msg, isErr, ms) {
  const box = $("#toasts");
  const t = document.createElement("div");
  t.className = "toast" + (isErr ? " err" : "");
  t.setAttribute("role", isErr ? "alert" : "status");
  t.textContent = msg;
  box.replaceChildren(t);
  clearTimeout(toast.t);
  toast.t = setTimeout(() => t.remove(), ms || (isErr ? 5000 : 1600));
}

const fig = (char, name, size, cls = "") => `<img class="${cls}" alt="" width="${size}" height="${size}" src="/figures/${esc(char)}/${esc(name)}.svg">`;

// Marks a diff text's +/- lines.
function diffHTML(t) {
  return t.split("\n").map(l => l.startsWith("+") ? `<span class="add">${esc(l)}</span>` : l.startsWith("-") ? `<span class="del">${esc(l)}</span>` : esc(l)).join("\n");
}

// Radio-group keyboard behaviour: arrows move between buttons that share a [role=radiogroup].
document.addEventListener("keydown", e => {
  if (!["ArrowRight", "ArrowDown", "ArrowLeft", "ArrowUp"].includes(e.key)) return;
  const g = e.target.closest && e.target.closest("[role=radiogroup]");
  if (!g || e.target.tagName === "INPUT") return;
  const items = $$("[role=radio]", g), i = items.indexOf(e.target);
  if (i < 0) return;
  e.preventDefault();
  const n = items[(i + (/Right|Down/.test(e.key) ? 1 : items.length - 1)) % items.length];
  n.focus(); n.click();
});

// Runs fn now, or, while the mouse button is down, just after the click it is part of. Leaving a number box by
// clicking a button redraws the page between the press and the release, and the click would be lost.
let pressed = false, afterPress = null;
document.addEventListener("pointerdown", () => { pressed = true; }, true);
for (const ev of ["pointerup", "pointercancel"]) document.addEventListener(ev, () => {
  pressed = false;
  setTimeout(() => { const f = afterPress; afterPress = null; if (f) f(); }, 0);
}, true);
function settled(fn) { if (pressed) afterPress = fn; else fn(); }
