// Keeps the database list live, and shows a database's connection details
// when asked. No framework; CSP allows only cHeap's own scripts.
"use strict";

function dbRow(d) {
  const action = (path, label, cls) =>
    el("form", { method: "post", action: "/databases/" + encodeURIComponent(d.name) + "/" + path },
      el("button", { type: "submit", class: cls || "quiet", textContent: label }));
  return el("tr", { "data-name": d.name },
    el("td", {}, el("span", { class: "dot " + (d.ready ? "ok" : "wait") })),
    el("td", { textContent: d.name }),
    el("td", {}, el("code", { textContent: d.postgres || "making…" })),
    el("td", { textContent: d.protected ? "yes" : "no" }),
    el("td", { class: "actions" },
      el("button", { type: "button", class: "quiet", "data-db": d.name, textContent: "Connect" }),
      d.protected ? action("unprotect", "Unprotect") : action("protect", "Protect"),
      action("delete", "Delete", "quiet danger")));
}

async function refreshDatabases() {
  const body = document.querySelector("#databases tbody");
  if (!body) return;
  try {
    const r = await fetch("/api/databases", { headers: { Accept: "application/json" } });
    if (!r.ok) return;
    const rows = ((await r.json()).databases || []).map(dbRow);
    if (rows.length === 0) {
      rows.push(el("tr", { class: "empty" }, el("td", { colSpan: 5, textContent: "No databases yet." })));
    }
    body.replaceChildren(...rows);
  } catch (_) { /* try again next tick */ }
}

async function showConnection(name) {
  const box = document.getElementById("dbbox");
  document.getElementById("dbname").textContent = name;
  const url = document.getElementById("dburl");
  const psql = document.getElementById("dbpsql");
  url.textContent = "…";
  psql.textContent = "";
  box.hidden = false;
  const r = await fetch("/databases/" + encodeURIComponent(name) + "/connection", { cache: "no-store" });
  const d = await r.json();
  url.textContent = d.url || d.error;
  psql.textContent = d.psql || "";
  box.scrollIntoView({ behavior: "smooth" });
}

document.addEventListener("click", (e) => {
  const b = e.target.closest("[data-db]");
  if (b) showConnection(b.getAttribute("data-db"));
  if (e.target.id === "dbclose") {
    document.getElementById("dbbox").hidden = true;
    document.getElementById("dburl").textContent = "";
  }
});

setInterval(refreshDatabases, 3000);
