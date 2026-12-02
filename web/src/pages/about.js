import { get } from "../api.js";
import { esc, icon } from "../ui.js";

export function mount(el) {
  el.innerHTML = `<div class="muted pad">Loading…</div>`;
  get("/about").then((a) => {
    const b = a.build;
    const rows = [
      ["Version", `<b class="big">${esc(b.version)}</b>`],
      ["Commit", `<code>${esc(b.commit || "unknown")}</code>${b.modified ? ` <span class="chip amber">modified</span>` : ""}`],
      ["Build date", esc(b.build_date || "unknown")],
      ["Go version", `<code>${esc(b.go_version)}</code>`],
      ["Platform", `${esc(b.os)}/${esc(b.arch)}`],
      ["Uptime", esc(a.uptime)],
      ["Data directory", `<code>${esc(a.data_dir)}</code>`],
      ["Cache directory", `<code>${esc(a.cache_dir)}</code>`],
      ["Library files", Object.entries(a.files || {}).map(([k, v]) => `${esc(k)}: <b>${v}</b>`).join(" · ") || "none scanned yet"],
    ];
    el.innerHTML = `<section class="card about">
      <div class="about-head"><img src="/favicon.svg" width="56" height="56" alt=""/><div><h2>Kyber<b>Forge</b></h2>
      <p class="muted">Self-hosted, distributed media &amp; task worker.</p></div></div>
      <dl class="kv wide">${rows.map(([k, v]) => `<dt>${k}</dt><dd>${v}</dd>`).join("")}</dl>
      <p class="muted small">${icon("info")} API: <code>/api/v1</code> · Health: <code>/healthz</code> · Live events: <code>/api/v1/events</code> (SSE)</p>
    </section>`;
  }).catch((e) => (el.innerHTML = `<div class="alert err">${icon("alert")}<div>${esc(e.message)}</div></div>`));
}
