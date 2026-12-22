"use strict";

const COLUMNS = [
  ["backlog", "Backlog"],
  ["in_progress", "In Progress"],
  ["pending", "Pending"],
  ["testing", "Testing"],
  ["done", "Done"],
];
const STALE_MINUTES = 15; // a running session with no heartbeat for this long counts as stuck
const POLL_MS = 5000;

let state = { workspaces: [], tickets: [] };
const ui = { ws: localStorage.getItem("ws"), project: "", query: "", view: "board" };
let draft = null; // ticket being edited in the dialog
let opened = null; // the saved version the dialog was filled from, to notice changes made meanwhile
let knownStuck = null; // stuck session ids already reported; null until the first load

const $ = (sel) => document.querySelector(sel);
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

async function api(method, path, body) {
  const res = await fetch(path, {
    method,
    headers: body ? { "Content-Type": "application/json" } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  const data = res.status === 204 ? null : await res.json().catch(() => null);
  if (!res.ok) throw Object.assign(new Error(data?.error || `${res.status} ${res.statusText}`), { status: res.status });
  return data;
}

function toast(msg) {
  const el = $("#toast");
  el.textContent = msg;
  el.hidden = false;
  clearTimeout(toast.timer);
  toast.timer = setTimeout(() => (el.hidden = true), 4500);
}

function ago(iso) {
  const s = Math.max(0, (Date.now() - Date.parse(iso)) / 1000);
  if (s < 60) return "baru saja";
  if (s < 3600) return `${Math.floor(s / 60)}m lalu`;
  if (s < 86400) return `${Math.floor(s / 3600)}j lalu`;
  return `${Math.floor(s / 86400)}h lalu`;
}

function isStuck(se) {
  return se.status === "stuck" || (se.status === "running" && Date.now() - Date.parse(se.updatedAt) > STALE_MINUTES * 60000);
}

const wsTickets = () => state.tickets.filter((t) => t.workspaceId === ui.ws);
const ticketById = (id) => state.tickets.find((t) => t.id === id);

function visibleTickets() {
  const q = ui.query.toLowerCase();
  return wsTickets().filter((t) =>
    (!ui.project || t.project === ui.project) &&
    (!q || `${t.title} ${t.project} ${t.description}`.toLowerCase().includes(q)));
}

async function load() {
  try {
    state = await api("GET", "/api/state");
  } catch (err) {
    toast(`Gagal memuat data: ${err.message}`);
    return;
  }
  if (!state.workspaces.some((w) => w.id === ui.ws)) ui.ws = state.workspaces[0]?.id;
  render();
  reportStuck();
}

function render() {
  renderTabs();
  renderProjects();
  renderNotch();
  $("#board").hidden = ui.view !== "board";
  $("#sessions-view").hidden = ui.view !== "sessions";
  if (ui.view === "board") renderBoard();
  else renderSessionsView();
  if ($("#ticket-dialog").open && draft?.id) renderSessionPanel();
}

function renderTabs() {
  $("#ws-tabs").innerHTML = state.workspaces
    .map((w) => `<button type="button" data-ws="${esc(w.id)}" class="${w.id === ui.ws ? "active" : ""}">${esc(w.name)}</button>`)
    .join("");
}

function projectsIn(tickets) {
  return [...new Set(tickets.map((t) => t.project))].sort();
}

function renderProjects() {
  const projects = projectsIn(wsTickets());
  if (ui.project && !projects.includes(ui.project)) ui.project = "";
  $("#project-filter").innerHTML = `<option value="">All projects</option>` +
    projects.map((p) => `<option ${p === ui.project ? "selected" : ""}>${esc(p)}</option>`).join("");
  $("#project-list").innerHTML = projects.map((p) => `<option value="${esc(p)}">`).join("");
}

function allSessions(tickets) {
  return tickets.flatMap((t) => t.sessions.map((se) => ({ ...se, ticket: t })));
}

function renderNotch() {
  const sessions = allSessions(state.tickets);
  const stuck = sessions.filter(isStuck).length;
  const running = sessions.filter((se) => se.status === "running" && !isStuck(se)).length;
  const notch = $("#notch");
  notch.classList.toggle("alert", stuck > 0);
  notch.innerHTML = running || stuck
    ? `${running ? `<span class="n-run">${running} running</span>` : ""}${stuck ? `<span class="n-stuck">⚠ ${stuck} stuck</span>` : ""}`
    : `<span class="muted">agents idle</span>`;
}

function cardHTML(t) {
  const stuck = t.sessions.some(isStuck);
  const acDone = t.acceptance.filter((c) => c.done).length;
  const chips = [];
  if (t.sessions.length) chips.push(`<span class="chip sessions">${t.sessions.length} session${t.sessions.length > 1 ? "s" : ""}</span>`);
  if (t.aiAllowed) chips.push(`<span class="chip ai" title="Boleh dikerjakan AI">AI</span>`);
  chips.push(`<span class="chip">${esc(t.project)}</span>`);
  if (t.repo) chips.push(`<span class="chip" title="Repo GitHub">${esc(t.repo)}</span>`);
  if (t.acceptance.length) {
    chips.push(`<span class="chip ${acDone === t.acceptance.length ? "ac-done" : ""}" title="Acceptance criteria">✓ ${acDone}/${t.acceptance.length}</span>`);
  }
  if (t.risk !== "low") chips.push(`<span class="chip" title="Risk level">${t.risk} risk</span>`);
  if (t.approved) chips.push(`<span class="chip approved">approved</span>`);
  if (stuck) chips.push(`<span class="chip stuck">⚠ stuck</span>`);
  return `<article class="card risk-${t.risk}${stuck ? " has-stuck" : ""}" draggable="true" data-id="${esc(t.id)}">
    <div class="card-title">${esc(t.title)}</div>
    <div class="card-meta">${chips.join("")}</div>
  </article>`;
}

function renderBoard() {
  const tickets = visibleTickets();
  $("#board").innerHTML = COLUMNS.map(([status, label]) => {
    const list = tickets.filter((t) => t.status === status).sort((a, b) => a.order - b.order);
    return `<div class="column" data-status="${status}">
      <div class="col-head"><span>${label}</span><span class="count">${list.length}</span>
        <button type="button" class="add" data-add="${status}" title="Tiket baru di ${label}">+</button></div>
      <div class="cards" data-status="${status}">${list.map(cardHTML).join("") || `<div class="empty">Kosong</div>`}</div>
    </div>`;
  }).join("");
}

function renderSessionsView() {
  const sessions = allSessions(wsTickets()).sort((a, b) => (isStuck(b) - isStuck(a)) || Date.parse(b.updatedAt) - Date.parse(a.updatedAt));
  const agentOf = (se) => se.ticket.sessions.find((x) => x.id === se.parentId)?.agent;
  $("#sessions-view").innerHTML = sessions.length ? `<table>
    <thead><tr><th>Agent</th><th>Tiket</th><th>Status</th><th>Catatan</th><th>Heartbeat</th></tr></thead>
    <tbody>${sessions.map((se) => {
      const status = isStuck(se) ? "stuck" : se.status;
      const parent = agentOf(se);
      return `<tr data-open="${esc(se.ticket.id)}">
        <td><strong>${esc(se.agent)}</strong>${parent ? ` <span class="muted">← ${esc(parent)}</span>` : ""}</td>
        <td>${esc(se.ticket.title)}</td>
        <td><span class="status ${status}">${status}</span></td>
        <td class="muted">${esc(se.note)}</td>
        <td class="muted">${ago(se.updatedAt)}</td>
      </tr>`;
    }).join("")}</tbody></table>`
    : `<p class="empty">Belum ada sesi agent di workspace ini.</p>`;
}

/* Stuck notifications: report each session once when it turns stuck. */
function reportStuck() {
  const now = new Set(allSessions(state.tickets).filter(isStuck).map((se) => se.id));
  if (knownStuck) {
    for (const se of allSessions(state.tickets)) {
      if (!now.has(se.id) || knownStuck.has(se.id)) continue;
      const msg = `${se.agent} stuck di "${se.ticket.title}"`;
      toast(`⚠ ${msg}`);
      if ("Notification" in window && Notification.permission === "granted") new Notification("Agent stuck", { body: msg });
    }
  }
  knownStuck = now;
}

/* Drag and drop. The dragged card moves through the DOM as a live preview;
   on drop its new order is the midpoint between its neighbours. */
function setupDragAndDrop() {
  const board = $("#board");
  board.addEventListener("dragstart", (e) => {
    const card = e.target.closest(".card");
    if (!card) return;
    card.classList.add("dragging");
    e.dataTransfer.effectAllowed = "move";
    e.dataTransfer.setData("text/plain", card.dataset.id);
  });
  board.addEventListener("dragend", () => {
    document.querySelectorAll(".dragging").forEach((el) => el.classList.remove("dragging"));
    document.querySelectorAll(".cards.over").forEach((el) => el.classList.remove("over"));
  });
  board.addEventListener("dragover", (e) => {
    const list = e.target.closest(".cards");
    const dragging = $(".card.dragging");
    if (!list || !dragging) return;
    e.preventDefault();
    document.querySelectorAll(".cards.over").forEach((el) => el !== list && el.classList.remove("over"));
    list.classList.add("over");
    list.querySelector(".empty")?.remove();
    const after = [...list.querySelectorAll(".card:not(.dragging)")].find((c) => {
      const r = c.getBoundingClientRect();
      return e.clientY < r.top + r.height / 2;
    });
    if (after) list.insertBefore(dragging, after);
    else list.appendChild(dragging);
  });
  board.addEventListener("drop", async (e) => {
    const list = e.target.closest(".cards");
    const card = $(".card.dragging");
    if (!list || !card) return;
    e.preventDefault();
    const orderOf = (el) => (el?.classList.contains("card") ? ticketById(el.dataset.id).order : null);
    const prev = orderOf(card.previousElementSibling);
    const next = orderOf(card.nextElementSibling);
    const order = prev == null && next == null ? 1 : prev == null ? next - 1 : next == null ? prev + 1 : (prev + next) / 2;
    try {
      await api("POST", `/api/tickets/${card.dataset.id}/move`, { status: list.dataset.status, order });
    } catch (err) {
      toast(err.message);
    }
    await load();
  });
  board.addEventListener("click", (e) => {
    const add = e.target.closest("[data-add]");
    if (add) return openTicket(null, add.dataset.add);
    const card = e.target.closest(".card");
    if (card) openTicket(ticketById(card.dataset.id));
  });
}

/* Ticket dialog */
// Ticket fields the dialog edits, with the names used in messages.
const FIELDS = {
  title: "judul", workspaceId: "workspace", project: "proyek", repo: "repo", risk: "risk", status: "status",
  description: "spec", acceptance: "acceptance criteria", aiAllowed: "izin AI", approved: "approval",
};

function getField(key) {
  if (key === "acceptance") return draft.acceptance;
  const input = $("#ticket-form")[key];
  return input.type === "checkbox" ? input.checked : input.value;
}

function setField(key, value) {
  if (key === "acceptance") {
    draft.acceptance = structuredClone(value);
    return;
  }
  const input = $("#ticket-form")[key];
  if (input.type === "checkbox") input.checked = value;
  else input.value = value ?? "";
}

// The ticket changed on the server while the dialog was open. Take over the
// changes to fields the user left alone; fields both sides changed keep what
// the user typed. Returns the names of both groups.
function mergeLatest(latest) {
  const text = (v) => JSON.stringify(v ?? "").replaceAll("\\r\\n", "\\n"); // a textarea drops the \r
  const same = (a, b) => text(a) === text(b);
  const taken = [];
  const clashes = [];
  for (const [key, name] of Object.entries(FIELDS)) {
    const mine = getField(key);
    if (same(latest[key], opened[key]) || same(latest[key], mine)) continue;
    if (same(mine, opened[key])) {
      setField(key, latest[key]);
      taken.push(name);
    } else {
      clashes.push(name);
    }
  }
  opened = structuredClone(latest);
  renderAcceptance();
  renderApprovalHint();
  return { taken, clashes };
}

function staleMessage({ taken, clashes }) {
  return ["Tiket ini berubah sejak kamu buka.",
    taken.length ? `Diperbarui ke versi terbaru: ${taken.join(", ")}.` : "",
    clashes.length ? `Diubah juga di tempat lain, isianmu dipertahankan: ${clashes.join(", ")}.` : "",
    "Periksa, lalu simpan lagi."].filter(Boolean).join(" ");
}

function openTicket(ticket, status = "backlog") {
  draft = ticket
    ? structuredClone(ticket)
    : { workspaceId: ui.ws, project: ui.project || "", title: "", description: "", acceptance: [], risk: "low", approved: false, aiAllowed: false, repo: "", status };
  opened = structuredClone(draft);
  const f = $("#ticket-form");
  f.workspaceId.innerHTML = state.workspaces.map((w) => `<option value="${esc(w.id)}">${esc(w.name)}</option>`).join("");
  f.status.innerHTML = COLUMNS.map(([v, l]) => `<option value="${v}">${l}</option>`).join("");
  for (const key of Object.keys(FIELDS)) setField(key, draft[key]);
  $("#form-error").hidden = true;
  $("#delete-ticket").hidden = !draft.id;
  $("#sessions-panel").hidden = !draft.id;
  renderAcceptance();
  renderApprovalHint();
  if (draft.id) renderSessionPanel();
  $("#ticket-dialog").showModal();
  if (!draft.id) f.title.focus();
}

function renderAcceptance() {
  const list = draft.acceptance;
  $("#ac-list").innerHTML = list.map((c, i) => `<li class="${c.done ? "done" : ""}">
      <input type="checkbox" data-ac-toggle="${i}" ${c.done ? "checked" : ""}>
      <span>${esc(c.text)}</span>
      <button type="button" class="remove" data-ac-remove="${i}" title="Hapus">×</button>
    </li>`).join("");
  const done = list.filter((c) => c.done).length;
  $("#ac-progress").textContent = list.length ? `${done}/${list.length} terpenuhi` : "";
}

function renderApprovalHint() {
  const risk = $("#ticket-form").risk.value;
  $("#approval-hint").textContent = risk === "low"
    ? "(risk low: cukup acceptance criteria terpenuhi)"
    : `(wajib untuk risk ${risk} sebelum masuk Done)`;
}

function renderSessionPanel() {
  const ticket = ticketById(draft.id);
  if (!ticket) return;
  const sessions = ticket.sessions;
  const byParent = (pid) => sessions.filter((se) => (se.parentId || "") === pid);
  const known = new Set(sessions.map((se) => se.id));
  const rows = [];
  const walk = (pid, depth) => byParent(pid).forEach((se) => { rows.push([se, depth]); walk(se.id, depth + 1); });
  walk("", 0);
  // Sessions whose parent was lost still need to show up.
  sessions.filter((se) => se.parentId && !known.has(se.parentId)).forEach((se) => rows.push([se, 0]));

  $("#session-list").innerHTML = rows.map(([se, depth]) => `<li class="${depth ? "child" : ""} ${isStuck(se) ? "stale" : ""}" style="margin-left:${depth * 22}px">
      <span class="agent">${depth ? "↳ " : ""}${esc(se.agent)}</span>
      <span class="note" title="${esc(se.note)}">${esc(se.note) || "—"}</span>
      <span class="muted">${isStuck(se) && se.status === "running" ? "⚠ tanpa heartbeat " : ""}${ago(se.updatedAt)}</span>
      <select data-session-status="${esc(se.id)}">${["running", "stuck", "done", "failed"].map((s) => `<option ${s === se.status ? "selected" : ""}>${s}</option>`).join("")}</select>
      <button type="button" class="remove" data-session-remove="${esc(se.id)}" title="Hapus sesi">×</button>
    </li>`).join("") || `<li class="muted" style="display:block;border:0;background:none;padding:0">Belum ada sesi. Lead agent dimulai dari sini; sub-agent pilih parent-nya.</li>`;

  const parentSelect = $("#session-parent");
  const keep = parentSelect.value;
  parentSelect.innerHTML = `<option value="">Lead agent (tanpa parent)</option>` +
    sessions.map((se) => `<option value="${esc(se.id)}">sub-agent dari ${esc(se.agent)} · ${esc(se.note).slice(0, 30)}</option>`).join("");
  if (known.has(keep)) parentSelect.value = keep;
}

function setupDialog() {
  const f = $("#ticket-form");
  const dialog = $("#ticket-dialog");
  const showError = (msg) => { $("#form-error").textContent = msg; $("#form-error").hidden = false; };

  const addCriterion = () => {
    const input = $("#ac-input");
    const text = input.value.trim();
    if (!text) return;
    draft.acceptance.push({ text, done: false });
    input.value = "";
    renderAcceptance();
  };
  $("#ac-add").addEventListener("click", addCriterion);
  $("#ac-input").addEventListener("keydown", (e) => {
    if (e.key === "Enter") { e.preventDefault(); addCriterion(); }
  });
  $("#ac-list").addEventListener("click", (e) => {
    const toggle = e.target.closest("[data-ac-toggle]");
    const remove = e.target.closest("[data-ac-remove]");
    if (toggle) draft.acceptance[toggle.dataset.acToggle].done = toggle.checked;
    if (remove) draft.acceptance.splice(remove.dataset.acRemove, 1);
    if (toggle || remove) renderAcceptance();
  });
  f.risk.addEventListener("change", renderApprovalHint);

  const save = async () => {
    const body = Object.fromEntries(Object.keys(FIELDS).map((key) => [key, getField(key)]));
    try {
      if (draft.id) await api("PUT", `/api/tickets/${draft.id}`, { ...body, updatedAt: opened.updatedAt });
      else await api("POST", "/api/tickets", body);
      dialog.close();
      await load();
    } catch (err) {
      if (err.status !== 409 || !draft?.id) return showError(err.message);
      await load();
      if (!draft) return; // closed while loading
      const latest = ticketById(draft.id);
      // The review gate answers 409 too; then the ticket itself did not change.
      if (!latest || latest.updatedAt === opened.updatedAt) return showError(err.message);
      const merged = mergeLatest(latest);
      if (!merged.taken.length && !merged.clashes.length) return save();
      showError(staleMessage(merged));
    }
  };
  f.addEventListener("submit", (e) => {
    e.preventDefault();
    save();
  });

  $("#cancel").addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => { draft = null; });

  $("#delete-ticket").addEventListener("click", async () => {
    if (!confirm(`Hapus tiket "${draft.title}" beserta semua sesinya?`)) return;
    try {
      await api("DELETE", `/api/tickets/${draft.id}`);
      dialog.close();
      await load();
    } catch (err) {
      showError(err.message);
    }
  });

  $("#session-start").addEventListener("click", async () => {
    const agent = $("#session-agent").value.trim();
    if (!agent) return showError("Isi nama agent dulu.");
    try {
      await api("POST", `/api/tickets/${draft.id}/sessions`, {
        agent, parentId: $("#session-parent").value, note: $("#session-note").value,
      });
      $("#session-agent").value = "";
      $("#session-note").value = "";
      $("#form-error").hidden = true;
      await load();
      // Starting a session can move the ticket to In Progress; show that in the form.
      const latest = draft && ticketById(draft.id);
      if (!latest) return;
      const merged = mergeLatest(latest);
      if (merged.clashes.length) showError(staleMessage(merged));
    } catch (err) {
      showError(err.message);
    }
  });

  $("#session-list").addEventListener("change", async (e) => {
    const sel = e.target.closest("[data-session-status]");
    if (!sel) return;
    try {
      await api("PATCH", `/api/sessions/${sel.dataset.sessionStatus}`, { status: sel.value });
    } catch (err) {
      showError(err.message);
    }
    await load();
  });

  $("#session-list").addEventListener("click", async (e) => {
    const btn = e.target.closest("[data-session-remove]");
    if (!btn || !confirm("Hapus sesi ini? Sub-agent-nya akan dipindah ke parent di atasnya.")) return;
    try {
      await api("DELETE", `/api/sessions/${btn.dataset.sessionRemove}`);
    } catch (err) {
      showError(err.message);
    }
    await load();
  });
}

function setupChrome() {
  $("#stale-min").textContent = STALE_MINUTES;
  api("GET", "/api/version").then((v) => ($("#app-version").textContent = v.version)).catch(() => {});
  $("#ws-tabs").addEventListener("click", (e) => {
    const btn = e.target.closest("[data-ws]");
    if (!btn) return;
    ui.ws = btn.dataset.ws;
    localStorage.setItem("ws", ui.ws);
    ui.project = "";
    render();
  });
  $("#add-ws").addEventListener("click", async () => {
    const name = prompt("Nama workspace baru:");
    if (!name?.trim()) return;
    try {
      const ws = await api("POST", "/api/workspaces", { name });
      ui.ws = ws.id;
      localStorage.setItem("ws", ui.ws);
      await load();
    } catch (err) {
      toast(err.message);
    }
  });
  $("#project-filter").addEventListener("change", (e) => { ui.project = e.target.value; render(); });
  $("#search").addEventListener("input", (e) => { ui.query = e.target.value; render(); });
  $("#new-card").addEventListener("click", () => openTicket(null, "backlog"));
  $("#notch").addEventListener("click", () => {
    if ("Notification" in window && Notification.permission === "default") Notification.requestPermission();
    setView("sessions");
  });
  document.querySelectorAll("[data-view]").forEach((btn) => btn.addEventListener("click", () => setView(btn.dataset.view)));
  $("#sessions-view").addEventListener("click", (e) => {
    const row = e.target.closest("[data-open]");
    if (row) openTicket(ticketById(row.dataset.open));
  });

  const theme = localStorage.getItem("theme") || "dark";
  document.documentElement.dataset.theme = theme;
  $("#theme").addEventListener("click", () => {
    const next = document.documentElement.dataset.theme === "dark" ? "light" : "dark";
    document.documentElement.dataset.theme = next;
    localStorage.setItem("theme", next);
  });
}

function setView(view) {
  ui.view = view;
  document.querySelectorAll("[data-view]").forEach((b) => b.classList.toggle("active", b.dataset.view === view));
  render();
}

setupChrome();
setupDragAndDrop();
setupDialog();
load();
// Poll so status changes posted by agents through the API show up without a reload.
setInterval(() => { if (!$(".card.dragging")) load(); }, POLL_MS);
