import { get, post, patch, del, api } from "../api.js";
import { esc, icon, attempt, fmtAgo, toast, copyText } from "../ui.js";
import { markdown } from "../markdown.js";
import { openMarketplace, pluginIcon } from "./marketplace.js";
import { openBuildModal } from "./build.js";

const STATUS = {
  active: ["Active in Build", "green", "Compiled into the running binary."],
  pending_add: ["Pending Build", "amber", "Selected — not in the running binary until you rebuild and restart."],
  pending_remove: ["Pending Removal", "red", "Still compiled in; deselected for the next build."],
  pending_change: ["Pending Build", "amber", "Compiled in, but the next build uses a different version or source."],
  available: ["Not in Build", "", "Available to add to the next build."],
};
const SOURCE = { core: "Core", repo: "", custom: "Custom", unlisted: "Unlisted" };

// Plugins tab, modelled on caddyserver.com/download + xcaddy: compiled Go
// modules are chosen here, but only take effect after a rebuild and restart.
export function mount(el) {
  const open = new Set();
  let plugins = [];
  let build = null;
  let repos = [];
  let closed = false;
  const ui = { q: "", source: "all", info: null, customErr: null };

  el.innerHTML = `<div class="stack plugins-page">
    <div id="buildBanner"></div>
    <div id="pendingBar"></div>
    <section><div class="section-head"><h2 class="section-title">${icon("cpu")}Installed in current build</h2>
      <span class="muted small">Compiled into the running binary — toggle and configure live.</span></div>
      <div id="active" class="stack"></div></section>
    <section><div class="section-head"><h2 class="section-title">${icon("plug")}Module catalogue</h2>
      <div class="row gap wrap">
        <div class="search">${icon("scan")}<input id="modQ" placeholder="Search modules…" autocomplete="off"/></div>
        <select id="modSrc"><option value="all">All sources</option><option value="core">Core</option><option value="repo">Repositories</option><option value="custom">Custom</option></select>
      </div></div>
      <div id="catalog" class="market-grid flat"></div></section>
    <section id="custom"></section>
    <section><div class="section-head"><h2 class="section-title">${icon("log")}Script packages <span class="chip green">no rebuild</span></h2>
      <button class="btn sm" data-act="market">${icon("plus")}Browse script packages</button></div>
      <p class="muted small">Script packages (bash/Python entrypoints from repositories) are installed at runtime and synced to nodes automatically — unlike compiled modules.</p>
      <div id="scripts" class="stack"></div></section>
  </div>
  <div class="pinfo" id="modInfoWrap"><div class="pinfo-backdrop" data-act="info-close"></div><aside class="pinfo-panel" id="modInfo"></aside></div>`;
  const $ = (s) => el.querySelector(s);
  load();

  async function load() {
    try {
      [plugins, build, repos] = await Promise.all([get("/plugins"), get("/build"), get("/repos")]);
      if (!closed) render();
    } catch (e) {
      $("#buildBanner").innerHTML = `<div class="alert err">${icon("alert")}<div>${esc(e.message)}</div></div>`;
    }
  }

  const moduleOfPlugin = (id) => build.running.modules.find((m) => m.plugin_ids.includes(id));
  const catalogEntry = (path) => build.catalog.find((c) => c.path === path);

  function render() {
    renderBanner();
    renderPending();
    renderActive();
    renderCatalog();
    renderCustom();
    renderScripts();
    if (ui.info) renderInfo();
  }

  function renderBanner() {
    const r = build.running;
    $("#buildBanner").innerHTML = `<div class="build-banner">
      <div class="bb-icon">${icon("cpu")}</div>
      <div class="bb-text">
        <b>Go plugins are compiled into KyberForge.</b> Adding, removing or changing a module requires a new build
        (<code>kfbuild</code>, the Go binary, or a Docker image rebuild) and a restart of the coordinator <i>and every worker node</i>.
        Selecting a module here only updates the build plan — no code is hot-loaded into the running server.
        <div class="bb-meta">Running <code>${esc(r.version)}</code> · core <code>${esc(r.core_version)}</code> · ${esc(r.go_version)} ·
          <b>${r.modules.length}</b> module${r.modules.length === 1 ? "" : "s"} compiled in</div>
      </div>
      <button class="btn primary lg" data-act="generate">${icon("cpu")}Generate Build</button>
    </div>`;
  }

  function renderPending() {
    const ch = build.changes;
    $("#pendingBar").innerHTML = ch.length
      ? `<div class="pending-bar">
          <div><b>${icon("alert")}${ch.length} pending build change${ch.length === 1 ? "" : "s"}</b>
            <span class="muted small">— not active until you build and restart</span>
            <div class="row gap wrap">${ch.map((c) => `<span class="chip ${c.kind === "remove" ? "red" : "amber"}">${c.kind === "add" ? "+" : c.kind === "remove" ? "−" : "~"} ${esc(catalogEntry(c.path)?.name || c.path)}${c.kind === "change" ? ` ${esc(c.from)} → ${esc(c.to)}` : ""}</span>`).join("")}</div></div>
          <div class="row gap"><button class="btn ghost sm" data-act="discard">Discard changes</button>
            <button class="btn primary sm" data-act="generate">${icon("cpu")}Generate Build</button></div>
        </div>`
      : `<div class="pending-bar ok"><div>${icon("check")}<b>No pending build changes.</b> <span class="muted small">Your module selection matches the running binary.</span></div></div>`;
  }

  // ---- installed (compiled) plugins: live toggles and settings ----
  function fieldHTML(f, val) {
    const show = f.show_if ? ` data-show-if='${esc(JSON.stringify(f.show_if))}'` : "";
    const help = f.help ? `<small>${esc(f.help)}</small>` : "";
    if (f.type === "bool") return `<label class="switch-row"${show}><input type="checkbox" class="switch" name="${esc(f.key)}" ${val ? "checked" : ""}/><span><b>${esc(f.label)}</b>${help}</span></label>`;
    let input;
    if (f.type === "select") input = `<select name="${esc(f.key)}">${(f.options || []).map((o) => `<option value="${esc(o.value)}" ${o.value === val ? "selected" : ""}>${esc(o.label)}</option>`).join("")}</select>`;
    else if (f.type === "int") input = `<input type="number" name="${esc(f.key)}" value="${esc(val)}" ${f.min != null ? `min="${f.min}"` : ""} ${f.max != null ? `max="${f.max}"` : ""}/>`;
    else input = `<input name="${esc(f.key)}" value="${esc(val)}" spellcheck="false"${f.placeholder ? ` placeholder="${esc(f.placeholder)}"` : ""}/>`;
    // Live, read-only line directly beneath the input (e.g. "Encoder: libsvtav1").
    const note = f.note ? `<div class="field-note" data-note='${esc(JSON.stringify(f.note))}' aria-live="polite"></div>` : "";
    return `<label class="field"${show}><span>${esc(f.label)}</span>${input}${note}${help}</label>`;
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
      <div class="form-actions"><button type="button" class="btn ghost" data-act="defaults">Reset to defaults</button>
        <button type="submit" class="btn primary">${icon("check")}Save ${esc(p.name)} settings</button></div></form>`;
  }
  const repoName = (id) => repos.find((r) => r.id === id)?.name || "removed repository";

  function pluginCard(p) {
    const mod = moduleOfPlugin(p.id);
    const status = mod ? catalogEntry(mod.path)?.status : null;
    const nodeErrs = Object.entries(p.node_errors || {});
    const isScript = p.source === "repo";
    return `<section class="card plugin ${p.enabled ? "" : "disabled"}" data-id="${esc(p.id)}">
      <div class="plugin-head">
        ${pluginIcon(p)}
        <div class="plugin-title">
          <div class="row gap wrap"><h3>${esc(p.name)}</h3><span class="chip mini">v${esc(p.version)}</span>
            ${isScript ? `<span class="chip blue">${icon("server")}${esc(repoName(p.repo_id))}</span>` : `<span class="chip green">Active in Build</span>`}
            ${status === "pending_remove" ? `<span class="chip red">Pending removal</span>` : status === "pending_change" ? `<span class="chip amber">Version change pending</span>` : ""}
            ${p.enabled ? `<span class="chip">enabled</span>` : `<span class="chip">disabled</span>`}
            ${p.queued_jobs ? `<span class="chip amber">${p.queued_jobs} queued</span>` : ""}
            ${p.update_version ? `<span class="chip violet">update ${esc(p.update_version)} available</span>` : ""}</div>
          <p class="muted small">${esc(p.description)}</p>
          <div class="small muted">${mod ? `<code>${esc(mod.path)}</code> · ` : ""}Requires ${p.requires.length ? `<code>${p.requires.map(esc).join("</code> <code>")}</code>` : "nothing"} ·
            ${p.supported_by.length ? `ready on ${p.supported_by.map((n) => `<b>${esc(n)}</b>`).join(", ")}` : p.pending_nodes.length ? "" : `<span class="t-warn">no node can run it yet</span>`}
            ${p.pending_nodes.length ? ` · <span class="t-blue"><span class="spinner xs"></span> syncing to ${p.pending_nodes.map(esc).join(", ")}</span>` : ""}</div>
        </div>
        <div class="plugin-actions">
          ${p.update_version ? `<button class="btn primary sm" data-act="update">${icon("retry")}Update</button>` : ""}
          <label class="switch-row tight"><input type="checkbox" class="switch" data-act="toggle" ${p.enabled ? "checked" : ""} ${p.load_error ? "disabled" : ""}/><span>Enabled</span></label>
          <label class="field tight" title="Lower runs first"><span class="small muted">Priority</span><input type="number" class="prio" data-act="priority" value="${p.priority}"/></label>
          <button class="btn sm" data-act="configure" ${p.load_error ? "disabled" : ""}>${icon("settings")}${open.has(p.id) ? "Hide settings" : "Settings"}</button>
          ${isScript ? `<button class="btn ghost sm" data-act="uninstall">${icon("trash")}Uninstall</button>` : mod ? `<button class="btn ghost sm" data-act="info" data-path="${esc(mod.path)}">${icon("info")}Info</button>` : ""}
        </div>
      </div>
      ${p.load_error ? `<div class="alert err">${icon("alert")}<div><b>Plugin failed to load on the coordinator</b><div class="mono small">${esc(p.load_error)}</div></div></div>` : ""}
      ${nodeErrs.map(([n, m]) => `<div class="alert err">${icon("alert")}<div><b>Sync failed on ${esc(n)}</b><div class="mono small">${esc(m)}</div></div></div>`).join("")}
      ${open.has(p.id) && !p.load_error ? formHTML(p) : ""}
    </section>`;
  }

  function renderActive() {
    const compiled = plugins.filter((p) => p.source !== "repo");
    $("#active").innerHTML = compiled.length
      ? compiled.map(pluginCard).join("")
      : `<div class="card empty">${icon("alert")}<div><b>No compiled plugins in this binary.</b><div class="muted">Select modules below and generate a build.</div></div></div>`;
    $("#active").querySelectorAll(".plugin-form").forEach(applyShowIf);
  }

  function renderScripts() {
    const scripts = plugins.filter((p) => p.source === "repo");
    $("#scripts").innerHTML = scripts.length ? scripts.map(pluginCard).join("") : `<div class="muted small">No script packages installed.</div>`;
    $("#scripts").querySelectorAll(".plugin-form").forEach(applyShowIf);
  }

  // ---- catalogue ----
  function statusBadge(c) {
    const [label, cls, title] = STATUS[c.status] || STATUS.available;
    return `<span class="state-chip ${cls}" title="${esc(title)}">${label}</span>`;
  }
  function selectButton(c) {
    const key = esc(c.path);
    switch (c.status) {
      case "active": return `<button class="btn sm sel on" data-act="deselect" data-path="${key}" title="Remove from the next build">${icon("check")}Selected</button>`;
      case "pending_add": case "pending_change": return `<button class="btn sm sel pending" data-act="deselect" data-path="${key}" title="Undo: don't include in the next build">${icon("check")}Selected · pending</button>`;
      case "pending_remove": return `<button class="btn sm sel" data-act="select" data-path="${key}" title="Keep it in the next build">${icon("retry")}Keep in build</button>`;
      default: return `<button class="btn primary sm" data-act="select" data-path="${key}">${icon("plus")}Select</button>`;
    }
  }
  function moduleCard(c) {
    const src = c.source === "repo" ? c.repo_name : SOURCE[c.source];
    const ver = c.running_version || c.plan_version || c.version || build.plan.core_version;
    return `<article class="mk-card mod-card st-${c.status}" data-path="${esc(c.path)}">
      <div class="mk-card-head">
        ${pluginIcon({ id: c.plugin_ids[0] || c.path, name: c.name })}
        <div class="mk-title"><h3 title="${esc(c.name)}">${esc(c.name)}</h3>
          <div class="muted small mono ellipsis" title="${esc(c.path)}">${esc(c.path.replace(/^github\.com\//, ""))}</div></div>
        <span class="chip mini">${esc(ver)}</span>
      </div>
      <div class="row gap wrap">${statusBadge(c)}
        <span class="chip ${c.source === "repo" ? "blue" : c.source === "custom" ? "violet" : ""}">${esc(src)}</span>
        ${c.standard ? `<span class="chip">standard</span>` : ""}
        ${c.source === "custom" && !c.verified ? `<span class="chip amber" title="${esc(c.note)}">unverified</span>` : ""}</div>
      <p class="mk-summary">${esc(c.summary || "")}</p>
      <div class="mk-actions">${selectButton(c)}<button class="btn sm" data-act="info" data-path="${esc(c.path)}">${icon("info")}Info</button></div>
    </article>`;
  }
  function renderCatalog() {
    const q = ui.q.toLowerCase();
    const list = build.catalog.filter((c) => (ui.source === "all" || c.source === ui.source)
      && (!q || [c.name, c.path, c.summary, ...(c.tags || [])].join(" ").toLowerCase().includes(q)));
    $("#catalog").innerHTML = list.length ? list.map(moduleCard).join("") : `<div class="empty">${icon("scan")}<div class="muted">No modules match.</div></div>`;
  }

  // ---- custom repo / module ----
  function renderCustom() {
    const custom = build.catalog.filter((c) => c.source === "custom");
    const modRepos = repos;
    $("#custom").innerHTML = `<div class="section-head"><h2 class="section-title">${icon("link")}Custom Repo / Module</h2></div>
      <div class="grid2 top">
        <div class="card stack">
          <h3>${icon("plus")}Add a Go module</h3>
          <form id="addMod" class="stack" autocomplete="off">
            <label class="field"><span>Module / import path</span><input name="path" placeholder="github.com/you/kf-plugin-whisper" required spellcheck="false"/>
              <small>A Go package that calls <code>plugin.RegisterModule</code> in <code>init()</code> — passed to the build as <code>--with</code>.</small></label>
            <div class="grid2">
              <label class="field"><span>Version</span><input name="version" placeholder="latest" spellcheck="false"/><small>Tag, branch or commit. Empty = latest.</small></label>
              <label class="field"><span>Local replace (optional)</span><input name="replace" placeholder="../kf-plugin-whisper" spellcheck="false"/><small>Plugin development; CLI builds only.</small></label>
            </div>
            <label class="switch-row tight"><input type="checkbox" class="switch" name="select" checked/><span>Select for the next build</span></label>
            ${ui.customErr ? `<div class="alert err small">${icon("alert")}<div><div class="mono">${esc(ui.customErr.msg)}</div>
              ${ui.customErr.canForce ? `<button type="button" class="btn sm" data-act="force-add">Add anyway (unverified)</button>` : ""}</div></div>` : ""}
            <div class="form-actions"><button class="btn primary" type="submit">${icon("plus")}Add module</button></div>
          </form>
          ${custom.length ? `<div class="repo-list">${custom.map((c) => `<div class="repo-row">
            <span class="dot ${c.verified ? "on" : ""}"></span>
            <div class="repo-meta"><b>${esc(c.name)}</b><code class="small">${esc(c.path)}${c.plan_version || c.version ? "@" + esc(c.plan_version || c.version) : ""}</code>
              <div class="small muted">${esc(c.note || "")}</div></div>
            <div class="repo-actions"><button class="icon-btn danger" title="Remove" data-act="rm-custom" data-path="${esc(c.path)}">${icon("trash")}</button></div></div>`).join("")}</div>` : ""}
        </div>
        <div class="card stack">
          <h3>${icon("server")}Repository manifests</h3>
          <p class="muted small">A <code>repo.json</code> can list Go <code>modules</code> (added to the catalogue above) and script <code>plugins</code>. Errors are shown exactly as received.</p>
          <form id="addRepo" class="row gap" autocomplete="off"><input name="url" placeholder="https://example.com/kyberforge/repo.json" required spellcheck="false"/>
            <button class="btn primary" type="submit">${icon("plus")}Add</button></form>
          <div class="repo-list">${modRepos.map((r) => `<div class="repo-row">
            <span class="dot ${r.status === "ok" ? "on" : r.status === "error" ? "err" : ""}"></span>
            <div class="repo-meta"><div class="row gap wrap"><b>${esc(r.name || "(not synced yet)")}</b>${r.is_default ? `<span class="chip">official</span>` : `<span class="chip blue">custom</span>`}
              <span class="small muted">${r.plugin_count} entr${r.plugin_count === 1 ? "y" : "ies"}</span></div>
              <span class="mono small ellipsis" title="${esc(r.url)}">${esc(r.url)}</span>
              <div class="small muted">${r.last_synced_ts ? `synced ${fmtAgo(r.last_synced_ts)}` : "never synced"}</div>
              ${r.last_error ? `<div class="small t-err mono">${esc(r.last_error)}</div>` : ""}
              ${r.warnings?.length ? `<div class="small t-warn">${r.warnings.map(esc).join("<br/>")}</div>` : ""}</div>
            <div class="repo-actions"><button class="icon-btn" title="Refresh" data-act="refresh-repo" data-id="${r.id}">${icon("retry")}</button>
              ${r.is_default ? "" : `<button class="icon-btn danger" title="Remove" data-act="rm-repo" data-id="${r.id}">${icon("trash")}</button>`}</div></div>`).join("")}</div>
        </div>
      </div>`;
    $("#addMod").addEventListener("submit", (e) => { e.preventDefault(); addModule(false); });
    $("#addRepo").addEventListener("submit", addRepo);
  }

  async function addModule(force) {
    const f = new FormData($("#addMod"));
    const body = { path: f.get("path"), version: f.get("version"), replace: f.get("replace"), select: f.get("select") === "on", force };
    ui.customErr = null;
    try {
      build = await api("POST", "/build/modules", body);
      toast(`Added ${body.path}${body.select ? " — pending build" : ""}`);
      render();
    } catch (e) {
      ui.customErr = { msg: e.message, canForce: !force && /proxy|not found|reach/i.test(e.message) };
      ui.pendingBody = body;
      renderCustom();
      for (const k of ["path", "version", "replace"]) $(`#addMod [name=${k}]`).value = body[k] || "";
    }
  }

  async function addRepo(e) {
    e.preventDefault();
    const url = new FormData(e.target).get("url");
    try {
      const res = await post("/repos", { url });
      res.ok ? toast(`Added ${res.repo.name}`) : toast(`Repository saved but failed to load: ${res.error}`, "err");
    } catch (err) { toast(err.message, "err"); }
    load();
  }

  // ---- info drawer ----
  function impact(c) {
    const plugins = c.plugin_ids.length ? c.plugin_ids.map((p) => `<code>${esc(p)}</code>`).join(", ") : "its plugins";
    switch (c.status) {
      case "active": return `Compiled into the running binary. Enabling, disabling and settings apply immediately; <b>removing</b> it needs a rebuild and restart, and queued ${plugins} jobs would wait until it is compiled in again.`;
      case "pending_add": return `Will be compiled into the <b>next</b> build. Until you build, replace the binary/image and restart, ${plugins} cannot run. Worker nodes need the rebuilt image too — a node only claims jobs for plugins compiled into its own binary.`;
      case "pending_remove": return `Still running, but deselected: the next build drops it. After the restart, ${plugins} disappear and their queued jobs wait.`;
      case "pending_change": return `The next build switches it from <code>${esc(c.running_version)}</code> to <code>${esc(c.replace || c.plan_version)}</code>. Takes effect after rebuild and restart.`;
      default: return `Not in the running binary. Selecting it adds <code>--with ${esc(c.path)}</code> to the next build; nothing changes until you build and restart.`;
    }
  }
  function renderInfo() {
    const c = catalogEntry(ui.info);
    if (!c) return closeInfo();
    const list = (a, empty) => (a?.length ? a.map((x) => `<span class="chip">${esc(x)}</span>`).join("") : `<span class="muted small">${empty}</span>`);
    $("#modInfo").innerHTML = `<div class="drawer-body">
      <div class="drawer-head"><div class="row gap">${pluginIcon({ id: c.plugin_ids[0] || c.path, name: c.name }, "lg")}
        <div><div class="eyebrow">${esc(c.source === "repo" ? c.repo_name : SOURCE[c.source] + " module")}</div><h2>${esc(c.name)}</h2>
        <div class="muted small">${esc(c.author || "")}</div></div></div>
        <button class="icon-btn" data-act="info-close" aria-label="Close">${icon("x")}</button></div>
      <div class="row gap wrap">${statusBadge(c)}${selectButton(c)}</div>
      <div class="impact"><h4>${icon("alert")}Build impact</h4><p>${impact(c)}</p></div>
      <dl class="kv">
        <dt>Module path</dt><dd><code>${esc(c.path)}</code><button class="icon-btn" data-act="copy-path" data-path="${esc(c.path)}" title="Copy">${icon("copy")}</button></dd>
        <dt>--with</dt><dd><code>${esc(c.path)}${c.plan_version || c.version ? "@" + esc(c.plan_version || c.version) : ""}${c.replace ? "=" + esc(c.replace) : ""}</code></dd>
        <dt>Running</dt><dd>${c.running_version ? `<code>${esc(c.running_version)}</code>` : `<span class="muted">not compiled in</span>`}</dd>
        <dt>Next build</dt><dd>${c.selected ? `<code>${esc(c.replace ? "local " + c.replace : c.plan_version || (c.source === "core" ? "core " + build.plan.core_version : "latest"))}</code>` : `<span class="muted">not selected</span>`}</dd>
        <dt>Provides</dt><dd>${list(c.plugin_ids, "unknown until compiled")}</dd>
        <dt>Requires</dt><dd>${list(c.requires, "no external tools")}</dd>
        <dt>Platforms</dt><dd>${list(c.platforms, "not specified")}</dd>
        <dt>GPUs</dt><dd>${list(c.gpus, "none")}</dd>
        <dt>Nodes with it</dt><dd>${list(c.nodes_with, "none")}</dd>
        <dt>Nodes without</dt><dd>${list(c.nodes_without, "none")}</dd>
        ${c.repo_url ? `<dt>Repository</dt><dd><a class="mono small" href="${esc(c.repo_url)}" target="_blank" rel="noopener noreferrer">${esc(c.repo_url)}</a></dd>` : ""}
        ${c.homepage ? `<dt>Homepage</dt><dd><a href="${esc(c.homepage)}" target="_blank" rel="noopener noreferrer">${esc(c.homepage)}</a></dd>` : ""}
        ${c.note ? `<dt>Note</dt><dd class="small">${esc(c.note)}</dd>` : ""}
      </dl>
      ${c.options?.length ? `<h3>Options</h3><ul class="opt-list">${c.options.map((o) => `<li>${esc(o)}</li>`).join("")}</ul>` : ""}
      <h3>Description</h3><div class="md">${c.description ? markdown(c.description) : `<p>${esc(c.summary || "No description.")}</p>`}</div>
    </div>`;
    $("#modInfoWrap").classList.add("open");
  }
  function closeInfo() {
    ui.info = null;
    $("#modInfoWrap").classList.remove("open");
  }

  function applyShowIf(form) {
    const vals = Object.fromEntries(new FormData(form));
    // Checkboxes: FormData omits unchecked boxes and reports "on" for checked
    // ones; show_if conditions on bool fields use "true"/"false".
    form.querySelectorAll('input[type="checkbox"][name]').forEach((c) => { vals[c.name] = c.checked ? "true" : "false"; });
    const matches = (cond) => !cond || Object.entries(cond).every(([k, allowed]) => allowed.includes(vals[k]));
    form.querySelectorAll("[data-show-if]").forEach((n) => { n.hidden = !matches(JSON.parse(n.dataset.showIf)); });
    form.querySelectorAll("[data-note]").forEach((n) => {
      const note = JSON.parse(n.dataset.note);
      const from = vals[note.from];
      n.hidden = !matches(note.show_if) || from == null;
      n.innerHTML = `${esc(note.label)}: <code>${esc(note.map?.[from] ?? from)}</code>`;
    });
  }

  async function select(path, selected) {
    const c = catalogEntry(path);
    try {
      build = await post("/build/plan/select", { path, selected, version: c?.version && c.source !== "core" ? c.version : "", replace: c?.replace || "" });
      const st = build.catalog.find((x) => x.path === path)?.status;
      toast(st === "active" ? `${c.name}: back in sync with the running build` : selected ? `${c.name} selected — pending build` : `${c.name} deselected — pending build`);
      render();
    } catch (e) { toast(e.message, "err"); }
  }

  el.addEventListener("input", (e) => {
    if (e.target.id === "modQ") { ui.q = e.target.value; renderCatalog(); }
  });
  el.addEventListener("change", async (e) => {
    if (e.target.id === "modSrc") { ui.source = e.target.value; return renderCatalog(); }
    const form = e.target.closest(".plugin-form");
    if (form) return applyShowIf(form);
    const card = e.target.closest(".plugin");
    if (!card) return;
    const id = card.dataset.id;
    if (e.target.dataset.act === "toggle") await attempt(() => patch(`/plugins/${id}`, { enabled: e.target.checked }), `${id} ${e.target.checked ? "enabled" : "disabled"}`).catch(() => {});
    if (e.target.dataset.act === "priority") await attempt(() => patch(`/plugins/${id}`, { priority: parseInt(e.target.value, 10) || 0 }), "Priority updated").catch(() => {});
    load();
  });
  el.addEventListener("click", async (e) => {
    const b = e.target.closest("[data-act]");
    if (!b) return;
    const act = b.dataset.act;
    const card = b.closest(".plugin");
    const p = card && plugins.find((x) => x.id === card.dataset.id);
    switch (act) {
      case "generate": return openBuildModal(build, { onDone: load });
      case "market": return openMarketplace({ onChange: load });
      case "discard":
        if (!confirm("Discard all pending build changes and match the running binary again?")) return;
        build = await post("/build/plan/reset");
        toast("Pending changes discarded");
        return render();
      case "select": return select(b.dataset.path, true);
      case "deselect":
        if (catalogEntry(b.dataset.path)?.standard && !confirm("Remove a standard module from the next build? The resulting binary won't include it.")) return;
        return select(b.dataset.path, false);
      case "info": ui.info = b.dataset.path; return renderInfo();
      case "info-close": return closeInfo();
      case "copy-path": return copyText(b.dataset.path);
      case "force-add": return addModule(true);
      case "rm-custom":
        if (!confirm(`Remove custom module ${b.dataset.path}?`)) return;
        try { build = await api("DELETE", `/build/modules?path=${encodeURIComponent(b.dataset.path)}`); render(); } catch (err) { toast(err.message, "err"); }
        return;
      case "refresh-repo": {
        const r = await post("/repos/refresh", { id: Number(b.dataset.id) }).catch((err) => ({ results: [{ ok: false, error: err.message }] }));
        r.results.forEach((x) => (x.ok ? toast("Repository refreshed") : toast(x.error, "err")));
        return load();
      }
      case "rm-repo":
        if (!confirm("Remove this repository?")) return;
        try { await del(`/repos/${b.dataset.id}`); } catch (err) { toast(err.message, "err"); }
        return load();
      case "configure": open.has(p.id) ? open.delete(p.id) : open.add(p.id); return render();
      case "update":
        b.disabled = true;
        await attempt(() => post("/plugins/install", { repo_id: p.repo_id, plugin_id: p.id }), `${p.name} updated`).catch(() => {});
        return load();
      case "uninstall":
        if (!confirm(`Uninstall ${p.name}? Its files are removed from the coordinator and every node.`)) return;
        await attempt(() => post(`/plugins/${p.id}/uninstall`), `${p.name} uninstalled`).catch(() => {});
        return load();
      case "defaults":
        await attempt(() => patch(`/plugins/${p.id}`, { config: {} }), "Defaults restored").catch(() => {});
        return load();
    }
  });
  el.addEventListener("submit", async (e) => {
    const form = e.target.closest(".plugin-form");
    if (!form) return;
    e.preventDefault();
    const p = plugins.find((x) => x.id === form.dataset.plugin);
    const cfg = {};
    for (const f of p.fields) {
      const input = form.elements[f.key];
      cfg[f.key] = f.type === "bool" ? input.checked : f.type === "int" ? parseInt(input.value, 10) || 0 : input.value;
    }
    await attempt(() => patch(`/plugins/${p.id}`, { config: cfg }), `${p.name} settings saved`).catch(() => {});
    load();
  });
  const onKey = (e) => e.key === "Escape" && ui.info && closeInfo();
  document.addEventListener("keydown", onKey);
  const timer = setInterval(() => { if (!open.size && !document.querySelector("#custom input:focus") && !document.querySelector(".kf-modal, #market")) load(); }, 8000);
  return { unmount() { closed = true; clearInterval(timer); document.removeEventListener("keydown", onKey); } };
}
