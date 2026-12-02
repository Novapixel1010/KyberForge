import { subscribe, post, del } from "../api.js";
import { esc, icon, fmtDuration, fmtAgo, fmtClock, basename, dirname, resLabel, attempt, nodeBadge, fmtBytes } from "../ui.js";
import { openDrawer } from "./drawer.js";

let historyFilter = "all";

export function mount(el) {
  el.innerHTML = `<div class="page dashboard">
    <div id="warnings"></div>
    <section class="stats" id="stats"></section>
    <section class="panel">
      <div class="panel-head"><h2>${icon("cpu")}Active works</h2><span class="muted small" id="activeMeta"></span></div>
      <div id="active" class="works"></div>
    </section>
    <section class="panel">
      <div class="panel-head">
        <h2>${icon("queue")}Queue <span class="count" id="queueCount"></span></h2>
        <div class="row gap">
          <span class="muted small" id="scanMeta"></span>
          <button class="btn sm" data-act="scan">${icon("scan")}Scan library</button>
        </div>
      </div>
      <div id="queue"></div>
    </section>
    <section class="panel" id="problemsPanel" hidden>
      <div class="panel-head"><h2 class="t-err">${icon("alert")}Library files that could not be probed</h2></div>
      <div id="problems"></div>
    </section>
    <section class="panel">
      <div class="panel-head">
        <h2>${icon("history")}Recent</h2>
        <div class="row gap">
          <div class="seg" id="histSeg">
            ${["all", "completed", "failed", "cancelled"].map((f) => `<button data-filter="${f}">${f}</button>`).join("")}
          </div>
          <button class="btn ghost sm" data-act="clear">${icon("trash")}Clear</button>
        </div>
      </div>
      <div id="recent"></div>
    </section>
  </div>`;

  el.addEventListener("click", async (e) => {
    const t = e.target.closest("[data-act],[data-filter],[data-job]");
    if (!t) return;
    if (t.dataset.filter) {
      historyFilter = t.dataset.filter;
      return lastSnap && render(lastSnap);
    }
    const act = t.dataset.act;
    const id = t.dataset.id;
    if (act === "scan") return attempt(() => post("/library/scan"), "Library scan started");
    if (act === "cancel") return attempt(() => post(`/jobs/${id}/cancel`), "Cancellation requested");
    if (act === "retry") return attempt(() => post(`/jobs/${id}/retry`), "Job re-queued");
    if (act === "remove") return attempt(() => del(`/jobs/${id}`));
    if (act === "filter-failed") {
      historyFilter = "failed";
      render(lastSnap);
      return document.getElementById("recent").scrollIntoView({ behavior: "smooth", block: "center" });
    }
    if (act === "clear") {
      const statuses = historyFilter === "all" ? ["completed", "failed", "cancelled"] : [historyFilter];
      if (!confirm(`Remove ${statuses.join(", ")} jobs from history?`)) return;
      return attempt(() => post("/jobs/clear", { statuses }), "History cleared");
    }
    if (act === "logs" || t.dataset.job) return openDrawer(t.dataset.id || t.dataset.job);
  });

  let lastSnap = null;
  const unsub = subscribe((s) => { lastSnap = s; render(s); });
  // Tick elapsed/ETC labels between snapshots.
  const tick = setInterval(() => lastSnap && renderActive(lastSnap), 1000);
  return { unmount() { unsub(); clearInterval(tick); } };
}

function render(s) {
  renderWarnings(s);
  renderStats(s);
  renderActive(s);
  renderQueue(s);
  renderProblems(s);
  renderRecent(s);
}

function renderWarnings(s) {
  document.getElementById("warnings").innerHTML = s.warnings
    .map((w) => `<div class="alert warn">${icon("alert")}<div>${esc(w)}</div></div>`)
    .join("");
}

function renderStats(s) {
  const st = s.stats;
  const card = (label, value, sub, cls = "", act = "") =>
    `<div class="stat ${cls}" ${act ? `data-act="${act}" role="button" tabindex="0"` : ""}>
      <div class="stat-label">${label}</div><div class="stat-value">${value}</div><div class="stat-sub">${sub}</div></div>`;
  document.getElementById("stats").innerHTML = [
    card("Active workers", `${st.active_workers}<small>/${st.worker_slots}</small>`, `${st.online_nodes}/${st.nodes} nodes online`, "c-blue"),
    card("Queued", st.queued, s.scanning ? "scanning library…" : "waiting for a worker", "c-amber"),
    card("Completed", st.completed, s.file_counts?.done ? `${s.file_counts.done} library files done` : "all time", "c-green"),
    card("Failed", st.failed, st.failed ? "click to inspect" : "nothing hidden here", st.failed ? "c-red clickable" : "c-muted", st.failed ? "filter-failed" : ""),
  ].join("");
}

function etc(j, now) {
  if (j.eta_seconds < 0) return { text: "calculating…", at: "" };
  // Account for time elapsed since the last update so the countdown is smooth.
  const left = Math.max(0, j.eta_seconds - (now - j.updated_ts));
  return { text: fmtDuration(left), at: left > 0 ? `≈ ${fmtClock(now + left)}` : "" };
}

function renderActive(s) {
  const el = document.getElementById("active");
  if (!el) return;
  const now = Date.now() / 1000;
  document.getElementById("activeMeta").textContent = s.active.length ? `${s.active.length} running` : "";
  if (!s.active.length) {
    const idle = s.nodes.filter((n) => n.online && n.workers_enabled).reduce((a, n) => a + n.worker_count, 0);
    el.innerHTML = `<div class="empty">${icon("check")}<div><b>All workers idle.</b><div class="muted">${idle} worker slot${idle === 1 ? "" : "s"} ready across ${s.stats.online_nodes} online node${s.stats.online_nodes === 1 ? "" : "s"}.</div></div></div>`;
    return;
  }
  const localIds = new Set(s.nodes.filter((n) => n.is_local).map((n) => n.id));
  el.innerHTML = s.active.map((j) => {
    const pct = (j.progress * 100).toFixed(1);
    const e = etc(j, now);
    return `<article class="work" data-job="${j.id}">
      <div class="work-main">
        <div class="work-title">
          <span class="file" title="${esc(j.source_path)}">${esc(basename(j.rel_path))}</span>
          ${j.width ? `<span class="chip">${resLabel(j.width, j.height)}</span>` : ""}
          ${j.high_res ? `<span class="chip hr">High-res</span>` : ""}
          ${j.cancel_requested ? `<span class="chip red">cancelling…</span>` : ""}
        </div>
        <div class="muted mono small path">${esc(dirname(j.rel_path) || "library root")}</div>
        <div class="progress"><div class="bar stage-${esc(j.stage)}" style="width:${pct}%"></div></div>
        <div class="work-meta">
          <span class="stage-pill">${esc(j.stage)}</span>
          <b class="pct">${pct}%</b>
          <span title="Estimated time to completion">${icon("clock")}ETC <b>${e.text}</b> <span class="muted">${e.at}</span></span>
          <span class="muted">elapsed ${fmtDuration(now - j.started_ts)}</span>
          ${nodeBadge(j.node_name, localIds.has(j.node_id))}
          <span class="muted small">${esc(j.worker_id)}${j.attempts > 1 ? ` · attempt ${j.attempts}/${j.max_attempts}` : ""}</span>
        </div>
      </div>
      <div class="work-actions">
        <button class="btn sm" data-act="logs" data-id="${j.id}">${icon("log")}Logs</button>
        <button class="btn danger sm" data-act="cancel" data-id="${j.id}">${icon("x")}Cancel</button>
      </div>
    </article>`;
  }).join("");
}

function renderQueue(s) {
  document.getElementById("queueCount").textContent = s.stats.queued || "";
  const scan = s.last_scan;
  document.getElementById("scanMeta").innerHTML = s.scanning
    ? `<span class="spinner"></span> scanning…`
    : scan ? (scan.error ? `<span class="t-err">last scan failed</span>` : `last scan ${fmtAgo(Date.parse(scan.started_at) / 1000)} · ${scan.queued} queued, ${scan.filtered} filtered, ${scan.ignored} ignored`) : "";
  const el = document.getElementById("queue");
  if (!s.queued.length) {
    el.innerHTML = `<div class="empty small">${icon("queue")}<div class="muted">Queue is empty. New files in the watch folder are picked up on the next scan.</div></div>`;
    return;
  }
  el.innerHTML = `<table class="table">
    <thead><tr><th>#</th><th>File</th><th>Resolution</th><th>Plugin</th><th>Queued</th><th>Note</th><th></th></tr></thead>
    <tbody>${s.queued.map((j) => `<tr data-job="${j.id}" class="clickable">
      <td class="muted">${j.id}</td>
      <td><div class="file" title="${esc(j.source_path)}">${esc(basename(j.rel_path))}</div><div class="muted small mono">${esc(dirname(j.rel_path))}</div></td>
      <td>${j.width ? `${resLabel(j.width, j.height)} <span class="muted small">${j.width}×${j.height}</span>` : "—"} ${j.high_res ? `<span class="chip hr">High-res</span>` : ""}</td>
      <td><span class="chip">${esc(j.plugin_id)}</span></td>
      <td class="muted">${fmtAgo(j.created_ts)}</td>
      <td class="small ${j.error ? "t-warn" : "muted"}">${j.error ? esc(j.error) : fmtBytes(j.size)}</td>
      <td class="right"><button class="icon-btn" title="Remove from queue" data-act="cancel" data-id="${j.id}">${icon("x")}</button></td>
    </tr>`).join("")}</tbody></table>
    ${s.stats.queued > s.queued.length ? `<div class="muted small pad">+ ${s.stats.queued - s.queued.length} more</div>` : ""}`;
}

function renderProblems(s) {
  const panel = document.getElementById("problemsPanel");
  panel.hidden = !s.problems?.length;
  if (panel.hidden) return;
  document.getElementById("problems").innerHTML = `<table class="table">
    <tbody>${s.problems.map((p) => `<tr><td><div class="file">${esc(basename(p.path))}</div><div class="muted small mono">${esc(p.path)}</div></td>
      <td class="mono small t-err">${esc(p.probe_error)}</td></tr>`).join("")}</tbody></table>`;
}

function renderRecent(s) {
  document.querySelectorAll("#histSeg button").forEach((b) => b.classList.toggle("active", b.dataset.filter === historyFilter));
  const list = s.recent.filter((j) => historyFilter === "all" || j.status === historyFilter);
  const el = document.getElementById("recent");
  if (!list.length) {
    el.innerHTML = `<div class="empty small">${icon("history")}<div class="muted">No ${historyFilter === "all" ? "" : historyFilter + " "}jobs yet.</div></div>`;
    return;
  }
  const localIds = new Set(s.nodes.filter((n) => n.is_local).map((n) => n.id));
  el.innerHTML = `<div class="history">${list.map((j) => `
    <div class="hist-row s-${j.status}" data-job="${j.id}">
      <span class="hist-icon">${icon(j.status === "completed" ? "check" : j.status === "failed" ? "alert" : "x")}</span>
      <div class="hist-main">
        <div class="row gap wrap"><span class="file" title="${esc(j.source_path)}">${esc(basename(j.rel_path))}</span>${nodeBadge(j.node_name, localIds.has(j.node_id))}</div>
        <div class="small ${j.status === "completed" ? "muted" : "t-err"} hist-note">${esc(j.status === "completed" ? j.note : j.error || j.status)}</div>
      </div>
      <span class="muted small nowrap">${fmtAgo(j.finished_ts || j.updated_ts)}</span>
      <div class="hist-actions">
        <button class="btn ghost sm" data-act="logs" data-id="${j.id}">${icon("log")}Logs</button>
        ${j.status !== "completed" ? `<button class="btn ghost sm" data-act="retry" data-id="${j.id}">${icon("retry")}Retry</button>` : ""}
        <button class="icon-btn" title="Remove" data-act="remove" data-id="${j.id}">${icon("trash")}</button>
      </div>
    </div>`).join("")}</div>`;
}
