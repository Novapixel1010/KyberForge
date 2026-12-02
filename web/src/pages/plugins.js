import { get, post, patch } from "../api.js";
import { esc, icon, attempt, fmtAgo, toast } from "../ui.js";
import { openMarketplace, pluginIcon } from "./marketplace.js";

// Plugins tab: installed plugins with enable toggles and schema-driven
// settings forms; new plugins come from the repository marketplace.
export function mount(el) {
  const open = new Set();
  let plugins = [];
  let repos = [];
  let closed = false;

  el.innerHTML = `<div class="stack">
    <div class="row between wrap gap">
      <div><h2 class="section-title">Installed plugins</h2>
        <p class="muted small">The scanner offers each file to enabled plugins in priority order (lowest first); the first that accepts it gets the job.</p></div>
      <button class="btn primary lg" data-act="market">${icon("plus")}Install Plugin from Repo</button>
    </div>
    <div id="plist" class="stack"></div>
  </div>`;
  const list = el.querySelector("#plist");
  load();

  async function load() {
    try {
      [plugins, repos] = await Promise.all([get("/plugins"), get("/repos")]);
      if (!closed) render();
    } catch (e) {
      list.innerHTML = `<div class="alert err">${icon("alert")}<div>${esc(e.message)}</div></div>`;
    }
  }

  const repoName = (id) => repos.find((r) => r.id === id)?.name || repos.find((r) => r.id === id)?.url || "removed repository";

  function fieldHTML(f, val) {
    const show = f.show_if ? ` data-show-if='${esc(JSON.stringify(f.show_if))}'` : "";
    const help = f.help ? `<small>${esc(f.help)}</small>` : "";
    if (f.type === "bool") {
      return `<label class="switch-row"${show}><input type="checkbox" class="switch" name="${esc(f.key)}" ${val ? "checked" : ""}/><span><b>${esc(f.label)}</b>${help}</span></label>`;
    }
    let input;
    if (f.type === "select") {
      input = `<select name="${esc(f.key)}">${(f.options || []).map((o) => `<option value="${esc(o.value)}" ${o.value === val ? "selected" : ""}>${esc(o.label)}</option>`).join("")}</select>`;
    } else if (f.type === "int") {
      input = `<input type="number" name="${esc(f.key)}" value="${esc(val)}" ${f.min != null ? `min="${f.min}"` : ""} ${f.max != null ? `max="${f.max}"` : ""}/>`;
    } else {
      input = `<input name="${esc(f.key)}" value="${esc(val)}" spellcheck="false"/>`;
    }
    return `<label class="field"${show}><span>${esc(f.label)}</span>${input}${help}</label>`;
  }

  function formHTML(p) {
    if (!p.fields.length) return `<div class="plugin-form muted small">This plugin has no settings.</div>`;
    const groups = new Map();
    for (const f of p.fields) {
      const g = f.group || "Settings";
      if (!groups.has(g)) groups.set(g, []);
      groups.get(g).push(f);
    }
    return `<form class="plugin-form" data-plugin="${esc(p.id)}">
      ${[...groups].map(([g, fs]) => `<fieldset><legend>${esc(g)}</legend><div class="grid2">${fs.map((f) => fieldHTML(f, p.config[f.key])).join("")}</div></fieldset>`).join("")}
      <div class="form-actions">
        <button type="button" class="btn ghost" data-act="defaults">Reset to defaults</button>
        <button type="submit" class="btn primary">${icon("check")}Save ${esc(p.name)} settings</button>
      </div>
    </form>`;
  }

  function card(p) {
    const src = p.source === "repo"
      ? `<span class="chip blue" title="Installed ${fmtAgo(p.installed_ts)}">${icon("server")}${esc(repoName(p.repo_id))}</span>`
      : `<span class="chip">built-in</span>`;
    const nodeErrs = Object.entries(p.node_errors || {});
    return `<section class="card plugin ${p.enabled ? "" : "disabled"}" data-id="${esc(p.id)}">
      <div class="plugin-head">
        ${pluginIcon(p)}
        <div class="plugin-title">
          <div class="row gap wrap"><h3>${esc(p.name)}</h3><span class="chip mini">v${esc(p.version)}</span>${src}
            ${p.enabled ? `<span class="chip green">enabled</span>` : `<span class="chip">disabled</span>`}
            ${p.queued_jobs ? `<span class="chip amber">${p.queued_jobs} queued</span>` : ""}
            ${p.update_version ? `<span class="chip violet">update ${esc(p.update_version)} available</span>` : ""}</div>
          <p class="muted small">${esc(p.description)}</p>
          <div class="small muted">Requires ${p.requires.length ? `<code>${p.requires.map(esc).join("</code> <code>")}</code>` : "nothing"} ·
            ${p.supported_by.length ? `ready on ${p.supported_by.map((n) => `<b>${esc(n)}</b>`).join(", ")}` : p.pending_nodes.length ? "" : `<span class="t-warn">no node can run it yet</span>`}
            ${p.pending_nodes.length ? ` · <span class="t-blue"><span class="spinner xs"></span> syncing to ${p.pending_nodes.map(esc).join(", ")}</span>` : ""}</div>
        </div>
        <div class="plugin-actions">
          ${p.update_version ? `<button class="btn primary sm" data-act="update">${icon("retry")}Update</button>` : ""}
          <label class="switch-row tight"><input type="checkbox" class="switch" data-act="toggle" ${p.enabled ? "checked" : ""} ${p.load_error ? "disabled" : ""}/><span>Enabled</span></label>
          <label class="field tight" title="Lower runs first"><span class="small muted">Priority</span><input type="number" class="prio" data-act="priority" value="${p.priority}"/></label>
          <button class="btn sm" data-act="configure" ${p.load_error ? "disabled" : ""}>${icon("settings")}${open.has(p.id) ? "Hide settings" : "Settings"}</button>
          <button class="btn ghost sm" data-act="uninstall">${icon("trash")}Uninstall</button>
        </div>
      </div>
      ${p.load_error ? `<div class="alert err">${icon("alert")}<div><b>Plugin failed to load on the coordinator</b><div class="mono small">${esc(p.load_error)}</div></div></div>` : ""}
      ${nodeErrs.map(([n, m]) => `<div class="alert err">${icon("alert")}<div><b>Sync failed on ${esc(n)}</b><div class="mono small">${esc(m)}</div></div></div>`).join("")}
      ${open.has(p.id) && !p.load_error ? formHTML(p) : ""}
    </section>`;
  }

  function render() {
    const installed = plugins.filter((p) => p.installed);
    list.innerHTML = installed.length
      ? installed.map(card).join("")
      : `<div class="card empty">${icon("plug")}<div><b>No plugins installed.</b><div class="muted">Use <b>Install Plugin from Repo</b> to add one.</div></div></div>`;
    list.querySelectorAll(".plugin-form").forEach(applyShowIf);
  }

  function applyShowIf(form) {
    const vals = Object.fromEntries(new FormData(form));
    form.querySelectorAll("[data-show-if]").forEach((n) => {
      const cond = JSON.parse(n.dataset.showIf);
      n.hidden = !Object.entries(cond).every(([k, allowed]) => allowed.includes(vals[k]));
    });
  }

  el.addEventListener("change", async (e) => {
    const form = e.target.closest(".plugin-form");
    if (form) return applyShowIf(form);
    const cardEl = e.target.closest(".plugin");
    if (!cardEl) return;
    const id = cardEl.dataset.id;
    if (e.target.dataset.act === "toggle") {
      await attempt(() => patch(`/plugins/${id}`, { enabled: e.target.checked }), `${id} ${e.target.checked ? "enabled" : "disabled"}`).catch(() => {});
      load();
    } else if (e.target.dataset.act === "priority") {
      await attempt(() => patch(`/plugins/${id}`, { priority: parseInt(e.target.value, 10) || 0 }), "Priority updated").catch(() => {});
      load();
    }
  });

  el.addEventListener("click", async (e) => {
    const b = e.target.closest("button[data-act]");
    if (!b) return;
    if (b.dataset.act === "market") return openMarketplace({ onChange: load });
    const cardEl = b.closest(".plugin");
    const id = cardEl?.dataset.id;
    const p = plugins.find((x) => x.id === id);
    switch (b.dataset.act) {
      case "configure":
        open.has(id) ? open.delete(id) : open.add(id);
        return render();
      case "update":
        b.disabled = true;
        b.innerHTML = `<span class="spinner xs"></span>Updating…`;
        await attempt(() => post("/plugins/install", { repo_id: p.repo_id, plugin_id: id }), `${p.name} updated to ${p.update_version}`).catch(() => {});
        return load();
      case "uninstall":
        if (!confirm(`Uninstall ${p.name}?${p.source === "repo" ? " Its files are removed from the coordinator and every node." : ""} Queued jobs for it will wait until it is installed again.`)) return;
        await attempt(() => post(`/plugins/${id}/uninstall`), `${p.name} uninstalled`).catch(() => {});
        return load();
      case "defaults":
        await attempt(() => patch(`/plugins/${id}`, { config: {} }), "Defaults restored").catch(() => {});
        return load();
    }
  });

  el.addEventListener("submit", async (e) => {
    e.preventDefault();
    const form = e.target;
    const p = plugins.find((x) => x.id === form.dataset.plugin);
    const cfg = {};
    for (const f of p.fields) {
      const input = form.elements[f.key];
      if (f.type === "bool") cfg[f.key] = input.checked;
      else if (f.type === "int") cfg[f.key] = parseInt(input.value, 10) || 0;
      else cfg[f.key] = input.value;
    }
    await attempt(() => patch(`/plugins/${p.id}`, { config: cfg }), `${p.name} settings saved`).catch(() => {});
    load();
  });

  // Keep node sync status fresh while the tab is open.
  const timer = setInterval(() => { if (!open.size) load(); }, 5000); // never clobber an open settings form
  return { unmount() { closed = true; clearInterval(timer); } };
}
