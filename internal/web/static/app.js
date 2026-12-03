// Keeps the app list live: every three seconds, ask /api/apps and redraw the
// rows. Also opens an app's logs. No framework; CSP allows only this file.
"use strict";

function el(tag, attrs, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k === "class") e.className = v;
    else if (k.startsWith("data-")) e.setAttribute(k, v);
    else e[k] = v;
  }
  for (const k of kids) e.append(k);
  return e;
}

function row(a, canKeep) {
  const url = a.url
    ? el("a", { href: a.url, target: "_blank", rel: "noopener", textContent: a.url })
    : el("span", { class: "muted", textContent: "private" });
  const del = el("form", { method: "post", action: "/apps/" + encodeURIComponent(a.name) + "/delete" },
    el("button", { type: "submit", class: "quiet danger", textContent: "Delete" }));
  let keep = "";
  if (a.kept) {
    keep = el("a", { class: "quiet", href: a.kept, target: "_blank", rel: "noopener", textContent: "Kept" });
  } else if (canKeep) {
    keep = el("form", { method: "post", action: "/apps/" + encodeURIComponent(a.name) + "/keep" },
      el("button", { type: "submit", class: "quiet", textContent: "Keep it" }));
  }
  return el("tr", { "data-name": a.name },
    el("td", {}, el("span", { class: "dot " + (a.ready ? "ok" : "wait") })),
    el("td", { textContent: a.name }),
    el("td", {}, url),
    el("td", {}, el("code", { textContent: a.image })),
    el("td", { class: "status", textContent: a.ready ? "Ready" : (a.message || "starting") }),
    el("td", { class: "actions" },
      el("button", { type: "button", class: "quiet", "data-logs": a.name, textContent: "Logs" }),
      el("a", { class: "quiet", href: "/apps/" + encodeURIComponent(a.name) + "/app.yaml", target: "_blank", rel: "noopener", textContent: "app.yaml" }),
      keep, del));
}

async function refresh() {
  const poll = document.getElementById("poll");
  if (!poll) return;
  try {
    const r = await fetch("/api/apps", { headers: { Accept: "application/json" } });
    if (!r.ok) return;
    const d = await r.json();
    if (poll.dataset.reload && d.sandboxReady) { location.reload(); return; }
    const body = document.querySelector("#apps tbody");
    if (!body) return;
    const rows = (d.apps || []).map((a) => row(a, d.canKeep));
    if (rows.length === 0) {
      rows.push(el("tr", { class: "empty" }, el("td", { colSpan: 6, textContent: "Nothing yet. Launch something." })));
    }
    body.replaceChildren(...rows);
  } catch (_) { /* try again next tick */ }
}

async function showLogs(name) {
  const box = document.getElementById("logbox");
  document.getElementById("logname").textContent = name;
  const text = document.getElementById("logtext");
  text.textContent = "…";
  box.hidden = false;
  const r = await fetch("/apps/" + encodeURIComponent(name) + "/logs");
  text.textContent = (await r.text()) || "(no output yet)";
  box.scrollIntoView({ behavior: "smooth" });
}

document.addEventListener("click", (e) => {
  const b = e.target.closest("[data-logs]");
  if (b) showLogs(b.getAttribute("data-logs"));
  if (e.target.id === "logclose") document.getElementById("logbox").hidden = true;
});

document.addEventListener("submit", (e) => {
  const f = e.target;
  if (f.action.endsWith("/keep")) {
    // Opening and merging the pull request takes several seconds.
    const b = f.querySelector("button");
    if (f.dataset.sent) { e.preventDefault(); return; }
    f.dataset.sent = "1";
    b.textContent = "Keeping…";
    b.disabled = true;
    return;
  }
  if (f.action.endsWith("/delete") && !f.dataset.confirmed) {
    // A second click within three seconds deletes; no browser dialogs.
    const b = f.querySelector("button");
    e.preventDefault();
    b.textContent = "Really?";
    f.dataset.confirmed = "1";
    setTimeout(() => { delete f.dataset.confirmed; b.textContent = "Delete"; }, 3000);
  }
});

setInterval(refresh, 3000);
