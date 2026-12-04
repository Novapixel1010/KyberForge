import { get, post, del } from "../api.js";
import { esc, icon, fmtTime, fmtDuration, attempt, basename, nodeBadge, fmtBytes, resLabel } from "../ui.js";

// Slide-over panel with a job's error, captured FFmpeg/FFprobe stderr and
// its structured event log. Auto-refreshes while the job is active.
let timer = null;
let openId = null;

function ensure() {
  let el = document.getElementById("drawer");
  if (el) return el;
  el = document.createElement("div");
  el.id = "drawer";
  el.innerHTML = `<div class="drawer-backdrop" data-close></div><aside class="drawer-panel" role="dialog" aria-label="Job details"><div class="drawer-body"></div></aside>`;
  document.body.appendChild(el);
  el.addEventListener("click", async (e) => {
    const t = e.target.closest("[data-close],[data-act]");
    if (!t) return;
    if (t.hasAttribute("data-close")) return closeDrawer();
    const act = t.dataset.act;
    if (act === "cancel") await attempt(() => post(`/jobs/${openId}/cancel`), "Cancellation requested");
    if (act === "retry") await attempt(() => post(`/jobs/${openId}/retry`), "Job re-queued");
    if (act === "remove") { await attempt(() => del(`/jobs/${openId}`), "Job removed"); return closeDrawer(); }
    refresh();
  });
  document.addEventListener("keydown", (e) => e.key === "Escape" && closeDrawer());
  return el;
}

export function openDrawer(id) {
  openId = id;
  const el = ensure();
  el.classList.add("open");
  el.querySelector(".drawer-body").innerHTML = `<div class="muted pad">Loading job #${id}…</div>`;
  refresh();
}

export function closeDrawer() {
  openId = null;
  clearTimeout(timer);
  document.getElementById("drawer")?.classList.remove("open");
}

async function refresh() {
  clearTimeout(timer);
  if (openId == null) return;
  const id = openId;
  let data;
  try {
    data = await get(`/jobs/${id}`);
  } catch (e) {
    document.querySelector("#drawer .drawer-body").innerHTML = `<div class="alert err">${icon("alert")}<div>${esc(e.message)}</div></div>`;
    return;
  }
  if (openId !== id) return;
  render(data);
  if (["queued", "running"].includes(data.job.status)) timer = setTimeout(refresh, 2000);
}

function render({ job: j, events }) {
  const body = document.querySelector("#drawer .drawer-body");
  const logBox = body.querySelector(".events");
  const stick = !logBox || logBox.scrollTop + logBox.clientHeight >= logBox.scrollHeight - 20;
  const actions = [];
  if (j.status === "running" || j.status === "queued") actions.push(`<button class="btn danger sm" data-act="cancel">${icon("x")}Cancel</button>`);
  if (j.status === "failed" || j.status === "cancelled") actions.push(`<button class="btn sm" data-act="retry">${icon("retry")}Retry</button>`);
  if (["failed", "cancelled", "completed"].includes(j.status)) actions.push(`<button class="btn ghost sm" data-act="remove">${icon("trash")}Remove</button>`);
  const dur = j.finished_ts && j.started_ts ? fmtDuration(j.finished_ts - j.started_ts) : j.started_ts ? fmtDuration(Date.now() / 1000 - j.started_ts) : "—";
  body.innerHTML = `
    <div class="drawer-head">
      <div>
        <div class="eyebrow">Job #${j.id} · ${esc(j.plugin_id)}</div>
        <h2 title="${esc(j.source_path)}">${esc(basename(j.rel_path))}</h2>
        <div class="muted mono small">${esc(j.source_path)}</div>
      </div>
      <button class="icon-btn" data-close aria-label="Close">${icon("x")}</button>
    </div>
    <div class="drawer-meta">
      <span class="status-pill s-${j.status}">${esc(j.status)}</span>
      ${j.status === "running" ? `<span class="stage-pill">${esc(j.stage)} · ${(j.progress * 100).toFixed(1)}%</span>` : ""}
      ${nodeBadge(j.node_name)}
      ${j.width ? `<span class="chip">${resLabel(j.width, j.height)} · ${j.width}×${j.height}</span>` : ""}
      ${j.high_res ? `<span class="chip hr">High-res</span>` : ""}
    </div>
    <dl class="kv">
      <dt>Attempts</dt><dd>${j.attempts} / ${j.max_attempts}</dd>
      <dt>Queued</dt><dd>${fmtTime(j.created_ts)}</dd>
      <dt>Started</dt><dd>${fmtTime(j.started_ts)}</dd>
      <dt>Duration</dt><dd>${dur}</dd>
      <dt>Size</dt><dd>${fmtBytes(j.size)}${j.output_size ? ` → ${fmtBytes(j.output_size)}` : ""}</dd>
      ${j.output_path && !(j.outputs || []).length ? `<dt>Output</dt><dd class="mono small">${esc(j.output_path)}</dd>` : ""}
    </dl>
    ${(j.outputs || []).length ? `<h3>Outputs</h3><div class="outputs">${j.outputs.map((o) => `
      <div class="output-row">
        <div class="row gap wrap"><span class="chip ${o.role === "primary" ? "green" : ""}">${o.role === "primary" ? "Main" : esc(o.role[0].toUpperCase() + o.role.slice(1))}</span>
          ${o.width ? `<span class="chip">${o.width}×${o.height}</span>` : ""}
          ${o.codec ? `<span class="chip">${esc(o.codec)}</span>` : ""}
          ${o.downscaled ? `<span class="chip amber" title="Scaled down to fit the target size; aspect ratio kept">Downscaled</span>` : ""}
          ${o.size ? `<span class="muted small">${fmtBytes(o.size)}</span>` : ""}</div>
        <div class="mono small">${esc(o.path)}</div>
      </div>`).join("")}</div>` : ""}
    ${j.error ? `<div class="alert ${["queued", "running"].includes(j.status) ? "warn" : "err"}">${icon("alert")}<div><b>${["queued", "running"].includes(j.status) ? "Previous attempt" : "Failure reason"}</b><div class="mono small">${esc(j.error)}</div></div></div>` : ""}
    ${j.note ? `<div class="alert ok">${icon("check")}<div>${esc(j.note)}</div></div>` : ""}
    <div class="drawer-actions">${actions.join("")}</div>
    ${j.log_tail ? `<h3>Captured stderr</h3><pre class="stderr">${esc(j.log_tail)}</pre>` : ""}
    <h3>Event log</h3>
    <div class="events">${events.length ? events.map((e) => `
      <div class="ev ev-${e.level}"><time>${new Date(e.ts * 1000).toLocaleTimeString()}</time><span class="lvl">${esc(e.level)}</span><span class="msg">${esc(e.message)}</span></div>`).join("") : `<div class="muted">No events yet.</div>`}
    </div>`;
  const nb = body.querySelector(".events");
  if (stick) nb.scrollTop = nb.scrollHeight;
}
