import { get, put, subscribe, live } from "../api.js";
import { esc, icon, attempt, toast } from "../ui.js";

export function mount(el) {
  let settings = null;
  el.innerHTML = `<div class="muted pad">Loading…</div>`;
  get("/settings/library").then(({ settings: s, warnings }) => { settings = s; render(warnings); })
    .catch((e) => (el.innerHTML = `<div class="alert err">${icon("alert")}<div>${esc(e.message)}</div></div>`));

  function nodeList() {
    const nodes = live.snap?.nodes || [];
    const allowed = new Set(settings.high_res_nodes.allowed_nodes);
    if (!nodes.length) return `<div class="muted small">No nodes yet.</div>`;
    return nodes.map((n) => `<label class="check-card ${allowed.has(n.id) ? "on" : ""}">
      <input type="checkbox" name="hr_node" value="${esc(n.id)}" ${allowed.has(n.id) ? "checked" : ""}/>
      <span class="dot ${n.online ? "on" : ""}"></span>
      <span><b>${esc(n.name)}</b>${n.is_local ? ` <span class="chip">built-in</span>` : ""}
      <div class="muted small">${n.hardware?.nvidia_gpus?.length ? esc(n.hardware.nvidia_gpus.join(", ")) : n.hardware?.render_devices?.length ? "VAAPI/QSV " + esc(n.hardware.render_devices.join(", ")) : `${n.hardware?.cpus || "?"} CPU threads`}</div></span>
    </label>`).join("");
  }

  function render(warnings = []) {
    const s = settings;
    el.innerHTML = `<form class="stack" id="libForm" autocomplete="off">
      <div id="libWarn">${warnings.map((w) => `<div class="alert warn">${icon("alert")}<div>${esc(w)}</div></div>`).join("")}</div>
      <section class="card">
        <h3>${icon("folder")}Directories</h3>
        <div class="grid2">
          <label class="field"><span>Source / watch directory</span>
            <input name="source_dir" value="${esc(s.source_dir)}" required placeholder="/media/files"/>
            <small>Scanned recursively for files to process. Mounted at <code>/media/files</code> in the container.</small></label>
          <label class="field"><span>Destination / output directory</span>
            <input name="dest_dir" value="${esc(s.dest_dir)}" placeholder="/media/movies"/>
            <small>Finished files are moved here, keeping their sub-folder. Leave empty to write next to the source.</small></label>
        </div>
        <div class="grid3">
          <label class="field"><span>Scan interval (minutes)</span><input type="number" min="0" name="scan_interval_minutes" value="${s.scan_interval_minutes}"/><small>0 = manual scans only.</small></label>
          <label class="field"><span>Minimum file age (seconds)</span><input type="number" min="0" name="min_file_age_seconds" value="${s.min_file_age_seconds}"/><small>Skip files still being copied.</small></label>
          <label class="field"><span>Max attempts per job</span><input type="number" min="1" max="20" name="max_attempts" value="${s.max_attempts}"/><small>Lease expiries are retried up to this many times.</small></label>
        </div>
        <label class="switch-row"><input type="checkbox" class="switch" name="delete_source" ${s.delete_source ? "checked" : ""}/>
          <span><b>Delete source after success</b><small>Only when the output was written to a different path.</small></span></label>
      </section>

      <section class="card">
        <h3>${icon("scan")}Limit library search by FFprobe data</h3>
        <label class="switch-row"><input type="checkbox" class="switch" name="rf_enabled" ${s.resolution_filter.enabled ? "checked" : ""}/>
          <span><b>Only queue high-resolution video</b><small>Files whose first video stream is below the threshold are marked <i>filtered</i> instead of being queued.</small></span></label>
        <div class="grid2">
          <label class="field"><span>Minimum height (px)</span><input type="number" min="0" name="min_height" value="${s.resolution_filter.min_height}"/><small>1080 = 1080p. 0 disables the height check.</small></label>
          <label class="field"><span>Minimum width (px)</span><input type="number" min="0" name="min_width" value="${s.resolution_filter.min_width}"/><small>1920 catches scope / cropped 1080p. 0 disables.</small></label>
        </div>
        <p class="muted small">A file is high-resolution when <code>height ≥ ${s.resolution_filter.min_height}</code> <b>or</b> <code>width ≥ ${s.resolution_filter.min_width}</code>. These thresholds also tag jobs for the node restriction below.</p>
      </section>

      <section class="card">
        <h3>${icon("server")}Nodes permitted to claim high-resolution jobs</h3>
        <label class="switch-row"><input type="checkbox" class="switch" name="hr_enabled" ${s.high_res_nodes.enabled ? "checked" : ""}/>
          <span><b>Restrict high-resolution jobs to selected nodes</b><small>Non-selected nodes skip high-res jobs and keep working on everything else.</small></span></label>
        <div class="check-grid" id="hrNodes">${nodeList()}</div>
      </section>

      <div class="form-actions">
        <button type="submit" class="btn primary">${icon("check")}Save library settings</button>
      </div>
    </form>`;
    el.querySelector("#libForm").addEventListener("submit", save);
    el.querySelectorAll('input[name="hr_node"]').forEach((cb) => cb.addEventListener("change", () => cb.closest("label").classList.toggle("on", cb.checked)));
  }

  async function save(e) {
    e.preventDefault();
    const f = new FormData(e.target);
    const num = (k) => parseInt(f.get(k), 10) || 0;
    const body = {
      source_dir: f.get("source_dir"),
      dest_dir: f.get("dest_dir"),
      scan_interval_minutes: num("scan_interval_minutes"),
      min_file_age_seconds: num("min_file_age_seconds"),
      max_attempts: num("max_attempts"),
      delete_source: f.get("delete_source") === "on",
      resolution_filter: { enabled: f.get("rf_enabled") === "on", min_height: num("min_height"), min_width: num("min_width") },
      high_res_nodes: { enabled: f.get("hr_enabled") === "on", allowed_nodes: f.getAll("hr_node") },
    };
    const res = await attempt(() => put("/settings/library", body), "Library settings saved");
    settings = res.settings;
    render(res.warnings);
    if (res.warnings.length) toast(`${res.warnings.length} warning(s) — see above`, "err");
  }

  // Refresh only the node selector when nodes come and go.
  let nodeKey = "";
  const unsub = subscribe((snap) => {
    const k = snap.nodes.map((n) => n.id + n.online).join();
    if (settings && k !== nodeKey) {
      nodeKey = k;
      const box = el.querySelector("#hrNodes");
      if (box) {
        const checked = new Set([...box.querySelectorAll("input:checked")].map((i) => i.value));
        settings.high_res_nodes.allowed_nodes = [...checked];
        box.innerHTML = nodeList();
        box.querySelectorAll('input[name="hr_node"]').forEach((cb) => cb.addEventListener("change", () => cb.closest("label").classList.toggle("on", cb.checked)));
      }
    }
  });
  return { unmount: unsub };
}
