"use strict";

const POLL_MS = 5000;
const $ = (sel) => document.querySelector(sel);
const fmtDateTime = new Intl.DateTimeFormat("de-DE", { dateStyle: "medium", timeStyle: "short" });
const fmtDate = new Intl.DateTimeFormat("de-DE", { weekday: "short", day: "2-digit", month: "2-digit", year: "numeric", hour: "2-digit", minute: "2-digit" });
const rtf = new Intl.RelativeTimeFormat("de", { numeric: "auto" });

const RESULT_LABEL = { hochgeladen: "Hochgeladen", duplikat: "Duplikat", fehler: "Fehler" };
const RESULT_CLASS = { hochgeladen: "ok", duplikat: "warn", fehler: "err" };

let lastStatus = null;
let history = [];
const cardState = {}; // service -> "connected" | "login", to avoid re-rendering forms while typing

function relative(date) {
  const diff = (date.getTime() - Date.now()) / 1000;
  const abs = Math.abs(diff);
  if (abs < 45) return diff >= 0 ? "gleich" : "gerade eben";
  const sign = diff < 0 ? -1 : 1;
  const minutes = Math.round(abs / 60);
  if (minutes < 60) return rtf.format(sign * minutes, "minute");
  const hours = Math.round(abs / 3600);
  if (hours < 24) return rtf.format(sign * hours, "hour");
  return rtf.format(sign * Math.round(abs / 86400), "day");
}

function when(iso) {
  if (!iso) return "–";
  const d = new Date(iso);
  return `${relative(d)} · ${fmtDateTime.format(d)}`;
}

function setPill(card, text, cls) {
  const pill = card.querySelector('[data-role="pill"]');
  pill.textContent = text;
  pill.className = "pill" + (cls ? " " + cls : "");
}

async function api(method, path, body) {
  const opts = { method, headers: {}, credentials: "same-origin" };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  const res = await fetch(path, opts);
  let data = null;
  try { data = await res.json(); } catch { /* empty body */ }
  if (!res.ok) throw new Error((data && data.error) || `HTTP ${res.status}`);
  return data;
}

function renderService(key, status) {
  const card = $(`#card-${key}`);
  const body = card.querySelector('[data-role="body"]');
  const mode = status.connected ? "connected" : status.mfa_pending ? "mfa" : "login";

  if (status.connected) setPill(card, "Verbunden", "ok");
  else if (status.mfa_pending) setPill(card, "Code erforderlich", "warn");
  else setPill(card, "Login erforderlich", "err");

  if (cardState[key] === mode) {
    if (status.connected) body.querySelector('[data-role="account"]').textContent = status.account || "–";
    return;
  }
  cardState[key] = mode;
  body.replaceChildren();

  if (status.connected) {
    const node = $("#tpl-connected").content.cloneNode(true);
    node.querySelector('[data-role="account"]').textContent = status.account || "–";
    node.querySelector('[data-role="logout"]').addEventListener("click", async (ev) => {
      if (!confirm(`${key === "garmin" ? "Garmin" : "MyWhoosh"} abmelden? Das gespeicherte Token wird gelöscht.`)) return;
      ev.target.disabled = true;
      try { await api("POST", `/api/logout/${key}`, {}); } catch (e) { alert(e.message); }
      refresh();
    });
    body.append(node);
    return;
  }

  if (mode === "mfa") {
    body.append(mfaForm(key, status));
    return;
  }

  if (status.error && status.error !== "Login erforderlich" && !status.error.startsWith("Garmin verlangt den Code")) {
    const p = document.createElement("p");
    p.className = "card-error";
    p.textContent = status.error;
    body.append(p);
  }
  const node = $("#tpl-login").content.cloneNode(true);
  const form = node.querySelector("form");
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const btn = form.querySelector("button");
    const err = form.querySelector(".form-error");
    const email = form.email.value.trim();
    const password = form.password.value;
    if (!email || !password) { err.textContent = "Bitte E-Mail und Passwort eingeben."; return; }
    btn.disabled = true;
    btn.textContent = "Verbinde …";
    err.textContent = "";
    try {
      const res = await api("POST", `/api/login/${key}`, { email, password });
      form.password.value = "";
      if (res && res.mfa_required) { cardState[key] = null; refresh(); return; }
      cardState[key] = null;
      refresh();
    } catch (e) {
      err.textContent = e.message;
      btn.disabled = false;
      btn.textContent = "Verbinden";
    }
  });
  body.append(node);
}

function mfaForm(key, status) {
  const node = $("#tpl-mfa").content.cloneNode(true);
  const form = node.querySelector("form");
  form.querySelector('[data-role="account"]').textContent = status.account || "dein Konto";
  form.querySelector('[data-role="cancel"]').addEventListener("click", async () => {
    try { await api("POST", `/api/logout/${key}`, {}); } catch (e) { alert(e.message); }
    cardState[key] = null;
    refresh();
  });
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const btn = form.querySelector('button[type="submit"]');
    const err = form.querySelector(".form-error");
    const code = form.code.value.trim();
    if (!code) { err.textContent = "Bitte den Code eingeben."; return; }
    btn.disabled = true;
    btn.textContent = "Prüfe …";
    err.textContent = "";
    try {
      await api("POST", `/api/login/${key}/mfa`, { code });
      cardState[key] = null;
      refresh();
    } catch (e) {
      err.textContent = e.message;
      form.code.value = "";
      btn.disabled = false;
      btn.textContent = "Bestätigen";
      // The login may have expired meanwhile: show the password form again.
      if (e.message.startsWith("Keine Garmin-Anmeldung")) { cardState[key] = null; refresh(); }
    }
  });
  setTimeout(() => form.code.focus(), 0);
  return node;
}

function renderRun(s) {
  const card = $("#card-run");
  const btn = $("#sync-btn");
  const lr = s.last_run;

  if (s.running) setPill(card, "Läuft", "busy warn");
  else if (lr && (lr.error || lr.failed > 0)) setPill(card, "Fehler", "err");
  else if (lr) setPill(card, "OK", "ok");
  else setPill(card, "Bereit", "");

  btn.disabled = s.running;
  btn.textContent = s.running ? "Sync läuft …" : "Jetzt syncen";

  $("#last-run").textContent = lr ? when(lr.finished) : "–";
  if (!lr) $("#last-result").textContent = "–";
  else if (lr.error) $("#last-result").textContent = lr.error;
  else {
    const parts = [`${lr.uploaded} hochgeladen`];
    if (lr.duplicates) parts.push(`${lr.duplicates} Duplikat${lr.duplicates > 1 ? "e" : ""}`);
    if (lr.failed) parts.push(`${lr.failed} Fehler`);
    parts.push(`${lr.skipped} schon gesynct`);
    $("#last-result").textContent = parts.join(" · ");
  }
  $("#next-run").textContent = s.running ? "nach diesem Lauf" : (s.next_run ? when(s.next_run) : "–");
  $("#interval").textContent = `alle ${humanDuration(s.interval)}, letzte ${s.days} Tage`;
  $("#subtitle").textContent = `Version ${s.version}`;
}

function humanDuration(go) {
  // Go duration string such as "30m0s" or "1h30m0s"
  const h = /(\d+)h/.exec(go), m = /(\d+)m/.exec(go);
  const out = [];
  if (h) out.push(`${h[1]} Std.`);
  if (m && m[1] !== "0") out.push(`${m[1]} Min.`);
  return out.join(" ") || go;
}

function renderHistory() {
  const tbody = $("#history-body");
  const onlyErrors = $("#only-errors").checked;
  const rows = onlyErrors ? history.filter((e) => e.result === "fehler") : history;
  tbody.replaceChildren();
  if (!rows.length) {
    const tr = document.createElement("tr");
    const td = document.createElement("td");
    td.colSpan = 4;
    td.className = "empty";
    td.textContent = onlyErrors ? "Keine Fehler. 🎉" : "Noch nichts gesynct. Der erste Lauf startet automatisch.";
    tr.append(td);
    tbody.append(tr);
    return;
  }
  for (const e of rows) {
    const tr = document.createElement("tr");
    if (e.result === "fehler") tr.className = "is-error";

    const tdTime = document.createElement("td");
    tdTime.className = "time";
    const d = new Date(e.time);
    tdTime.textContent = fmtDateTime.format(d);
    tdTime.title = relative(d);

    const tdAct = document.createElement("td");
    if (e.activity_name) {
      tdAct.textContent = e.activity_name;
      if (e.activity_date) {
        const sub = document.createElement("span");
        sub.className = "sub";
        sub.textContent = fmtDate.format(new Date(e.activity_date));
        tdAct.append(sub);
      }
    } else {
      tdAct.innerHTML = '<span class="muted">Sync-Lauf</span>';
    }

    const tdRes = document.createElement("td");
    const pill = document.createElement("span");
    pill.className = "pill " + (RESULT_CLASS[e.result] || "");
    pill.textContent = RESULT_LABEL[e.result] || e.result;
    tdRes.append(pill);

    const tdMsg = document.createElement("td");
    tdMsg.className = "msg";
    tdMsg.textContent = e.message || "";

    tr.append(tdTime, tdAct, tdRes, tdMsg);
    tbody.append(tr);
  }
}

async function refresh() {
  try {
    const [status, hist] = await Promise.all([api("GET", "/api/status"), api("GET", "/api/history")]);
    lastStatus = status;
    history = hist || [];
    renderService("mywhoosh", status.mywhoosh);
    renderService("garmin", status.garmin);
    renderRun(status);
    renderHistory();
    $("#conn-error").textContent = "";
  } catch (e) {
    $("#conn-error").textContent = `Dienst nicht erreichbar: ${e.message}`;
  }
}

$("#sync-btn").addEventListener("click", async () => {
  const btn = $("#sync-btn");
  btn.disabled = true;
  btn.textContent = "Starte …";
  try { await api("POST", "/api/sync", {}); } catch (e) { alert(e.message); }
  refresh();
});
$("#only-errors").addEventListener("change", renderHistory);

refresh();
setInterval(refresh, POLL_MS);
// keep relative times fresh between polls when the tab returns
document.addEventListener("visibilitychange", () => { if (!document.hidden) refresh(); });
