import { get, post, del } from "../api.js";
import { esc, icon, fmtAgo, fmtBytes, toast } from "../ui.js";
import { markdown } from "../markdown.js";

const DEFAULT_TAGS = ["video", "audio", "compression", "post-process"];

export function pluginIcon(p, cls = "") {
  if (p.icon && /^(data:image\/|https?:\/\/)/.test(p.icon)) {
    return `<img class="plugin-icon img ${cls}" src="${esc(p.icon)}" alt="" loading="lazy" onerror="this.replaceWith(Object.assign(document.createElement('div'),{className:'plugin-icon ${cls}',textContent:'${esc((p.name || p.id || "?")[0].toUpperCase())}'}))"/>`;
  }
  if (p.id === "ffmpeg") return `<div class="plugin-icon ${cls}">${icon("gpu")}</div>`;
  if (p.id === "audio") return `<div class="plugin-icon ${cls}">${icon("music")}</div>`;
  if (p.id === "lz4") return `<div class="plugin-icon ${cls}">${icon("plug")}</div>`;
  return `<div class="plugin-icon letter ${cls}">${esc((p.name || p.id || "?")[0].toUpperCase())}</div>`;
}

// "Install Plugin from Repo" modal: repository selector, refresh with explicit
// errors, repository manager, search + tag filters, card grid and info drawer.
export function openMarketplace({ onChange } = {}) {
  const st = { repo: "all", q: "", tags: new Set(), data: { plugins: [], repos: [] }, busy: new Set(), errors: {}, manage: false, info: null, loading: true };
  document.getElementById("market")?.remove();
  const root = document.createElement("div");
  root.id = "market";
  root.innerHTML = `<div class="modal-backdrop" data-act="close"></div>
    <div class="modal" role="dialog" aria-label="Install plugin from repository">
      <header class="modal-head">
        <div><h2>${icon("plug")}Install Plugin from Repo</h2><p class="muted small">Browse plugins published in your configured repositories.</p></div>
        <button class="icon-btn" data-act="close" aria-label="Close">${icon("x")}</button>
      </header>
      <div class="market-toolbar">
        <select id="mkRepo" aria-label="Repository"></select>
        <div class="search">${icon("scan")}<input id="mkQ" placeholder="Search plugins…" autocomplete="off"/></div>
        <button class="btn" data-act="refresh">${icon("retry")}Refresh Repositories</button>
        <button class="btn" data-act="manage">${icon("server")}Manage Repositories</button>
      </div>
      <div class="tag-bar" id="mkTags"></div>
      <div id="mkErrors"></div>
      <div class="market-body"><div class="market-grid" id="mkGrid"></div></div>
      <aside class="repo-panel" id="mkRepos" hidden></aside>
    </div>
    <div class="pinfo"><div class="pinfo-backdrop" data-act="info-close"></div><aside class="pinfo-panel" id="mkInfo"></aside></div>`;
  document.body.appendChild(root);
  document.body.classList.add("modal-open");
  requestAnimationFrame(() => root.classList.add("open"));
  const $ = (s) => root.querySelector(s);

  function close() {
    root.classList.remove("open");
    document.body.classList.remove("modal-open");
    document.removeEventListener("keydown", onKey);
    setTimeout(() => root.remove(), 200);
    onChange?.();
  }
  function onKey(e) {
    if (e.key !== "Escape") return;
    if (st.info) return closeInfo();
    if (st.manage) { st.manage = false; return renderRepos(); }
    close();
  }
  document.addEventListener("keydown", onKey);

  async function load() {
    try {
      st.data = await get("/repos/plugins");
    } catch (e) {
      st.loadError = e.message;
    }
    st.loading = false;
    render();
  }

  const repoLabel = (r) => r.name || r.url.replace(/^https?:\/\//, "");

  function filtered() {
    const q = st.q.trim().toLowerCase();
    return st.data.plugins.filter((p) => {
      if (st.repo === "builtin" && !p.builtin) return false;
      if (st.repo !== "all" && st.repo !== "builtin" && String(p.repo_id) !== st.repo) return false;
      if (st.tags.size && ![...st.tags].every((t) => (p.tags || []).includes(t))) return false;
      if (!q) return true;
      return [p.name, p.id, p.author, p.summary, ...(p.tags || [])].join(" ").toLowerCase().includes(q);
    });
  }

  function render() {
    const repos = st.data.repos;
    const sel = $("#mkRepo");
    sel.innerHTML = `<option value="all">All repositories (${st.data.plugins.length})</option>
      <option value="builtin">Built-in</option>
      ${repos.map((r) => `<option value="${r.id}">${esc(repoLabel(r))}${r.status === "error" ? " ⚠" : ""} (${r.plugin_count})</option>`).join("")}`;
    sel.value = st.repo;

    const tags = [...new Set([...DEFAULT_TAGS, ...st.data.plugins.flatMap((p) => p.tags || [])])];
    $("#mkTags").innerHTML = tags.map((t) => `<button class="tag-pill ${st.tags.has(t) ? "on" : ""}" data-tag="${esc(t)}">#${esc(t)}</button>`).join("")
      + (st.tags.size ? `<button class="btn ghost sm" data-act="clear-tags">Clear</button>` : "");

    const failed = repos.filter((r) => r.status === "error");
    $("#mkErrors").innerHTML = (st.loadError ? `<div class="alert err">${icon("alert")}<div><b>Could not load the plugin catalog</b><div class="mono small">${esc(st.loadError)}</div></div></div>` : "")
      + failed.map((r) => `<div class="alert err">${icon("alert")}<div><b>${esc(repoLabel(r))} failed to load</b>
        <div class="mono small">${esc(r.last_error)}</div>
        <div class="small">${r.name ? esc(r.url) + " · " : ""}last attempt ${fmtAgo(r.last_attempt_ts)}${r.last_synced_ts ? ` · showing cached index from ${fmtAgo(r.last_synced_ts)}` : " · never synced"}</div></div></div>`).join("")
      + repos.filter((r) => r.warnings?.length).map((r) => `<details class="alert warn">
        <summary>${icon("alert")}<span><b>${esc(repoLabel(r))}</b>: ${r.warnings.length} plugin entr${r.warnings.length === 1 ? "y was" : "ies were"} skipped (click for details)</span></summary>
        <ul class="mono small">${r.warnings.map((w) => `<li>${esc(w)}</li>`).join("")}</ul></details>`).join("");

    const items = filtered();
    $("#mkGrid").innerHTML = st.loading
      ? `<div class="empty"><span class="spinner"></span> Loading repositories…</div>`
      : items.length ? items.map(cardHTML).join("")
      : `<div class="empty">${icon("scan")}<div><b>No plugins match.</b><div class="muted">${st.data.plugins.length ? "Try another search, tag or repository." : "No repository has synced yet — check the errors above or Manage Repositories."}</div></div></div>`;
    renderRepos();
    if (st.info) renderInfo();
  }

  function actionButton(p) {
    const key = `${p.repo_id}:${p.id}`;
    if (st.busy.has(key)) return `<button class="btn primary sm" disabled><span class="spinner xs"></span>Installing…</button>`;
    if ((p.state === "installed" || p.state === "update") && !p.builtin && p.installed_from && p.installed_from !== p.repo_id) {
      const from = st.data.repos.find((r) => r.id === p.installed_from);
      return `<button class="btn sm" data-act="install" data-key="${esc(key)}" title="Installed ${esc(p.installed_version)} from ${esc(from ? repoLabel(from) : "another repository")}; installing replaces it with this repository's build">${icon("retry")}Switch to this repo</button>`;
    }
    switch (p.state) {
      case "installed": return `<span class="state-badge ok">${icon("check")}Installed</span>`;
      case "update": return `<button class="btn primary sm" data-act="install" data-key="${esc(key)}">${icon("retry")}Update to ${esc(p.version)}</button>`;
      case "conflict": return `<span class="state-badge warn" title="A built-in plugin already uses this id">${icon("alert")}Conflicts</span>`;
      default: return `<button class="btn primary sm" data-act="install" data-key="${esc(key)}">${icon("plus")}Install</button>`;
    }
  }

  function cardHTML(p) {
    const key = `${p.repo_id}:${p.id}`;
    const err = st.errors[key];
    return `<article class="mk-card" data-key="${esc(key)}">
      <div class="mk-card-head">
        ${pluginIcon(p)}
        <div class="mk-title"><h3 title="${esc(p.name)}">${esc(p.name)}</h3>
          <div class="muted small">by ${esc(p.author || "unknown")}</div></div>
        <span class="chip mini">v${esc(p.version)}</span>
      </div>
      <div class="row gap wrap"><span class="chip ${p.builtin ? "" : "blue"}">${icon("server")}${esc(p.repo_name)}</span>
        ${(p.tags || []).map((t) => `<span class="chip mini tag">#${esc(t)}</span>`).join("")}</div>
      <p class="mk-summary">${esc(p.summary || "No description.")}</p>
      ${p.state === "update" ? `<div class="small t-violet">Installed ${esc(p.installed_version)} → ${esc(p.version)}</div>` : ""}
      ${err ? `<div class="alert err small">${icon("alert")}<div class="mono">${esc(err)}</div></div>` : ""}
      <div class="mk-actions">${actionButton(p)}<button class="btn sm" data-act="info" data-key="${esc(key)}">${icon("info")}Info</button></div>
    </article>`;
  }

  function renderRepos() {
    const panel = $("#mkRepos");
    panel.hidden = !st.manage;
    if (!st.manage) return;
    panel.innerHTML = `<div class="repo-panel-head"><h3>${icon("server")}Manage Repositories</h3><button class="icon-btn" data-act="manage">${icon("x")}</button></div>
      <form class="repo-add" id="repoAdd">
        <label class="field"><span>Add repository (repo.json URL)</span>
          <div class="row gap"><input name="url" placeholder="https://example.com/kyberforge/repo.json" required spellcheck="false"/>
          <button class="btn primary" type="submit">${icon("plus")}Add</button></div>
          <small>The URL is fetched immediately; if it fails, the repository is kept and the exact error is shown below.</small></label>
      </form>
      <div class="repo-list">${st.data.repos.map((r) => `<div class="repo-row">
        <span class="dot ${r.status === "ok" ? "on" : r.status === "error" ? "err" : ""}" title="${esc(r.status)}"></span>
        <div class="repo-meta">
          <div class="row gap wrap"><b>${esc(r.name || "(not synced yet)")}</b>${r.is_default ? `<span class="chip">official</span>` : `<span class="chip blue">custom</span>`}
            <span class="small muted">${r.plugin_count} plugin${r.plugin_count === 1 ? "" : "s"}</span></div>
          <a class="mono small" href="${esc(r.url)}" target="_blank" rel="noopener noreferrer">${esc(r.url)}</a>
          <div class="small muted">${r.last_synced_ts ? `last synced ${fmtAgo(r.last_synced_ts)}` : "never synced"}${r.last_attempt_ts && r.last_attempt_ts !== r.last_synced_ts ? ` · last attempt ${fmtAgo(r.last_attempt_ts)}` : ""}</div>
          ${r.last_error ? `<div class="small t-err mono">${esc(r.last_error)}</div>` : ""}
        </div>
        <div class="repo-actions">
          <button class="icon-btn" title="Refresh this repository" data-act="refresh-one" data-id="${r.id}">${icon("retry")}</button>
          ${r.is_default ? "" : `<button class="icon-btn danger" title="Remove repository" data-act="remove-repo" data-id="${r.id}">${icon("trash")}</button>`}
        </div>
      </div>`).join("")}</div>`;
    panel.querySelector("#repoAdd").addEventListener("submit", addRepo);
  }

  async function addRepo(e) {
    e.preventDefault();
    const url = new FormData(e.target).get("url");
    const btn = e.target.querySelector("button");
    btn.disabled = true;
    try {
      const res = await post("/repos", { url });
      if (res.ok) toast(`Added ${res.repo.name} (${res.repo.plugin_count} plugins)`);
      else toast(`Repository added but failed to load: ${res.error}`, "err");
    } catch (err) {
      toast(err.message, "err");
    }
    btn.disabled = false;
    await load();
  }

  async function refresh(id) {
    const btn = root.querySelector('[data-act="refresh"]');
    btn.disabled = true;
    btn.innerHTML = `<span class="spinner xs"></span>Refreshing…`;
    try {
      const r = await post("/repos/refresh", id ? { id } : {});
      for (const res of r.results) if (!res.ok) toast(`${res.repo?.url || "repository"}: ${res.error}`, "err");
      if (!r.failed) toast(`${r.results.length} repositor${r.results.length === 1 ? "y" : "ies"} refreshed`);
    } catch (err) {
      toast(err.message, "err");
    }
    btn.disabled = false;
    btn.innerHTML = `${icon("retry")}Refresh Repositories`;
    await load();
  }

  async function install(key) {
    const p = st.data.plugins.find((x) => `${x.repo_id}:${x.id}` === key);
    st.busy.add(key);
    delete st.errors[key];
    render();
    try {
      await post("/plugins/install", { repo_id: p.repo_id, plugin_id: p.id });
      toast(`${p.name} ${p.state === "update" ? "updated" : "installed"} — syncing to worker nodes`);
    } catch (err) {
      st.errors[key] = err.message; // stays on the card until retried
      toast(`Install failed: ${err.message}`, "err");
    }
    st.busy.delete(key);
    await load();
    onChange?.();
  }

  function renderInfo() {
    const p = st.data.plugins.find((x) => `${x.repo_id}:${x.id}` === st.info);
    const el = $("#mkInfo");
    if (!p) return closeInfo();
    const list = (arr, empty) => (arr && arr.length ? arr.map((x) => `<span class="chip">${esc(x)}</span>`).join("") : `<span class="muted small">${empty}</span>`);
    el.innerHTML = `<div class="drawer-body">
      <div class="drawer-head">
        <div class="row gap">${pluginIcon(p, "lg")}<div><div class="eyebrow">${esc(p.repo_name)}</div><h2>${esc(p.name)}</h2>
          <div class="muted small">by ${esc(p.author || "unknown")} · <code>${esc(p.id)}</code> · v${esc(p.version)}${p.size ? ` · ${fmtBytes(p.size)}` : ""}</div></div></div>
        <button class="icon-btn" data-act="info-close" aria-label="Close">${icon("x")}</button>
      </div>
      <div class="row gap wrap">${actionButton(p)}${p.state === "update" ? `<span class="small muted">installed ${esc(p.installed_version)}</span>` : ""}</div>
      ${st.errors[st.info] ? `<div class="alert err">${icon("alert")}<div class="mono small">${esc(st.errors[st.info])}</div></div>` : ""}
      <dl class="kv">
        <dt>Platforms</dt><dd>${list(p.platforms, "not specified")}</dd>
        <dt>GPUs</dt><dd>${list(p.gpus, "none required")}</dd>
        <dt>Requires</dt><dd>${list(p.requires, "nothing")}</dd>
        <dt>Tags</dt><dd>${list(p.tags, "—")}</dd>
        ${p.repo_url ? `<dt>Repository</dt><dd><a class="mono small" href="${esc(p.repo_url)}" target="_blank" rel="noopener noreferrer">${esc(p.repo_url)}</a></dd>` : ""}
        ${p.homepage ? `<dt>Homepage</dt><dd><a href="${esc(p.homepage)}" target="_blank" rel="noopener noreferrer">${esc(p.homepage)}</a></dd>` : ""}
        ${p.download_url ? `<dt>Package</dt><dd class="mono small">${esc(p.download_url)}${p.sha256 ? `<br/>sha256 ${esc(p.sha256)}` : `<br/><span class="t-warn">no checksum published</span>`}</dd>` : ""}
      </dl>
      <h3>Description</h3>
      <div class="md">${p.description ? markdown(p.description) : `<p class="muted">${esc(p.summary || "No description provided.")}</p>`}</div>
      ${p.versions?.length ? `<h3>Version history</h3><table class="md-table"><thead><tr><th>Version</th><th>Date</th><th>Notes</th></tr></thead><tbody>
        ${p.versions.map((v) => `<tr><td><b>${esc(v.version)}</b>${v.version === p.installed_version ? ` <span class="chip mini green">installed</span>` : ""}</td><td class="nowrap">${esc(v.date || "—")}</td><td>${esc(v.notes).replace(/\n/g, "<br/>")}</td></tr>`).join("")}</tbody></table>` : ""}
      ${p.changelog ? `<h3>Changelog</h3><div class="md">${markdown(p.changelog)}</div>` : ""}
    </div>`;
    root.querySelector(".pinfo").classList.add("open");
  }

  function closeInfo() {
    st.info = null;
    root.querySelector(".pinfo").classList.remove("open");
  }

  root.addEventListener("click", async (e) => {
    const t = e.target.closest("[data-act],[data-tag]");
    if (!t) return;
    if (t.dataset.tag) {
      st.tags.has(t.dataset.tag) ? st.tags.delete(t.dataset.tag) : st.tags.add(t.dataset.tag);
      return render();
    }
    switch (t.dataset.act) {
      case "close": return close();
      case "clear-tags": st.tags.clear(); return render();
      case "refresh": return refresh();
      case "refresh-one": return refresh(Number(t.dataset.id));
      case "manage": st.manage = !st.manage; return renderRepos();
      case "install": return install(t.dataset.key);
      case "info": st.info = t.dataset.key; return renderInfo();
      case "info-close": return closeInfo();
      case "remove-repo": {
        const r = st.data.repos.find((x) => x.id === Number(t.dataset.id));
        if (!confirm(`Remove repository ${r.name || r.url}? Plugins already installed from it stay installed.`)) return;
        try { await del(`/repos/${r.id}`); toast("Repository removed"); } catch (err) { toast(err.message, "err"); }
        if (st.repo === String(r.id)) st.repo = "all";
        return load();
      }
    }
  });
  $("#mkRepo").addEventListener("change", (e) => { st.repo = e.target.value; render(); });
  $("#mkQ").addEventListener("input", (e) => {
    st.q = e.target.value;
    $("#mkGrid").innerHTML = filtered().map(cardHTML).join("") || `<div class="empty">${icon("scan")}<div><b>No plugins match.</b></div></div>`;
  });
  render();
  load();
  setTimeout(() => $("#mkQ").focus(), 50);
}
