import { patch, subscribe, get } from "../api.js";
import { esc, icon, attempt, fmtAgo } from "../ui.js";
import { transferSegHTML, mountStatusHTML, composeNoteHTML, setTransferMode, pausedHTML, pausedAction } from "./transfer.js";

// The single place to switch workers on/off and set worker count per node.
export function mount(el) {
  let ids = "";
  let nodes = [];
  let lib = null;
  const sigs = {};
  el.innerHTML = `<div class="stack">
    <p class="muted">Each node runs its own pool of workers. Changes apply within a few seconds; workers that are switched off finish their current job first.</p>
    <div id="wlist" class="stack"></div>
  </div>`;
  const list = el.querySelector("#wlist");

  get("/settings/library").then((r) => { lib = r.settings; refreshTransfer(true); }).catch(() => {});

  function transferHTML(n) {
    const mode = n.transfer_mode || "network";
    return `${pausedHTML(n)}<div class="row between gap wrap">
        <span class="small"><b>File transfer</b> · <span class="muted">${n.is_local ? "reads and writes the library in place" : mode === "network"
          ? "downloads the source and uploads the result — adds extra copy time; best for remote/off-site nodes"
          : "uses its own mounts directly — no download or upload"}</span></span>
        ${transferSegHTML(n)}</div>
      ${mountStatusHTML(n)}
      ${!n.is_local && mode === "shared" ? `<details class="small"><summary class="t-warn">${icon("alert")} Container mount paths must match the main server — show example</summary>${composeNoteHTML(lib)}</details>` : ""}`;
  }
  // Re-render a node's transfer section only when something in it changed.
  function refreshTransfer(force = false) {
    for (const n of nodes) {
      const box = list.querySelector(`[data-node="${CSS.escape(n.id)}"] [data-f="transfer"]`);
      if (!box) continue;
      const sig = JSON.stringify([n.paused_reason, n.delivery_failures, n.workers_enabled, n.transfer_mode, n.online, n.hardware?.mounts?.error, n.hardware?.mounts?.source_ok, n.hardware?.mounts?.dest_writable, !!n.hardware?.mounts, lib?.source_dir, lib?.dest_dir]);
      if (!force && sigs[n.id] === sig) continue;
      const open = box.querySelector("details")?.open;
      sigs[n.id] = sig;
      box.innerHTML = transferHTML(n);
      if (open && box.querySelector("details")) box.querySelector("details").open = true;
    }
  }

  list.addEventListener("click", async (e) => {
    const pb = e.target.closest("[data-pause-act]");
    if (pb) {
      const n = nodes.find((x) => x.id === pb.closest("[data-node]").dataset.node);
      return pausedAction(n, pb.dataset.pauseAct).catch(() => {});
    }
    const tb = e.target.closest("[data-transfer]");
    if (tb) {
      const n = nodes.find((x) => x.id === tb.closest("[data-node]").dataset.node);
      return setTransferMode(n, tb.dataset.transfer);
    }
    const b = e.target.closest("[data-step]");
    if (!b) return;
    const row = b.closest("[data-node]");
    const input = row.querySelector("input[type=number]");
    const v = Math.max(0, Math.min(64, (parseInt(input.value, 10) || 0) + parseInt(b.dataset.step, 10)));
    input.value = v;
    await attempt(() => patch(`/nodes/${row.dataset.node}`, { worker_count: v }), `Worker count set to ${v}`);
  });
  list.addEventListener("change", async (e) => {
    const row = e.target.closest("[data-node]");
    if (!row) return;
    if (e.target.name === "enabled") {
      await attempt(() => patch(`/nodes/${row.dataset.node}`, { workers_enabled: e.target.checked }), `Workers ${e.target.checked ? "enabled" : "disabled"}`);
    } else if (e.target.name === "count") {
      const v = Math.max(0, Math.min(64, parseInt(e.target.value, 10) || 0));
      await attempt(() => patch(`/nodes/${row.dataset.node}`, { worker_count: v }), `Worker count set to ${v}`);
    }
  });

  function rowHTML(n) {
    return `<div class="card worker-row" data-node="${esc(n.id)}">
      <div class="wr-id">
        <span class="dot ${n.online ? "on" : ""}" data-f="dot"></span>
        <div><b>${esc(n.name)}</b> ${n.is_local ? `<span class="chip">built-in</span>` : ""}
          <div class="muted small" data-f="seen">${n.online ? "online" : "offline · last seen " + fmtAgo(n.last_seen_ts)}</div></div>
      </div>
      <div class="wr-hw muted small">${icon("cpu")}${n.hardware?.cpus || "?"} threads
        ${n.hardware?.nvidia_gpus?.length ? ` · ${icon("gpu")}${esc(n.hardware.nvidia_gpus.join(", "))}` : ""}
        ${n.hardware?.render_devices?.length ? ` · ${icon("gpu")}${esc(n.hardware.render_devices.map((d) => d.split("/").pop()).join(", "))}` : ""}</div>
      <label class="switch-row tight"><input type="checkbox" class="switch" name="enabled" ${n.workers_enabled ? "checked" : ""}/><span data-f="state">${n.workers_enabled ? "Workers on" : "Workers off"}</span></label>
      <div class="stepper" title="Worker count">
        <button class="icon-btn" data-step="-1" aria-label="Fewer workers">${icon("minus")}</button>
        <input type="number" name="count" min="0" max="64" value="${n.worker_count}"/>
        <button class="icon-btn" data-step="1" aria-label="More workers">${icon("plus")}</button>
      </div>
      <div class="wr-busy" data-f="busy">${busy(n)}</div>
      <div class="wr-transfer" data-f="transfer">${transferHTML(n)}</div>
    </div>`;
  }
  const busy = (n) => `<b>${n.online ? n.active_workers : 0}</b><span class="muted">/${n.workers_enabled ? n.worker_count : 0} busy</span>`;

  const unsub = subscribe((snap) => {
    nodes = snap.nodes;
    const k = snap.nodes.map((n) => n.id).join();
    if (k !== ids) {
      ids = k; // node added/removed: rebuild
      list.innerHTML = snap.nodes.length ? snap.nodes.map(rowHTML).join("") : `<div class="empty">No nodes.</div>`;
      for (const id in sigs) delete sigs[id];
      refreshTransfer();
      return;
    }
    refreshTransfer();
    // Otherwise update live fields without clobbering inputs being edited.
    for (const n of snap.nodes) {
      const row = list.querySelector(`[data-node="${CSS.escape(n.id)}"]`);
      if (!row) continue;
      row.querySelector('[data-f="dot"]').className = `dot ${n.online ? "on" : ""}`;
      row.querySelector('[data-f="seen"]').textContent = n.online ? "online" : "offline · last seen " + fmtAgo(n.last_seen_ts);
      row.querySelector('[data-f="busy"]').innerHTML = busy(n);
      row.querySelector('[data-f="state"]').textContent = n.workers_enabled ? "Workers on" : "Workers off";
      const sw = row.querySelector('input[name="enabled"]');
      if (document.activeElement !== sw) sw.checked = n.workers_enabled;
      const cnt = row.querySelector('input[name="count"]');
      if (document.activeElement !== cnt) cnt.value = n.worker_count;
    }
  });
  return { unmount: unsub };
}
