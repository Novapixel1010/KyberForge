import { get, post } from "../api.js";
import { esc, icon, copyText, toast, fmtAgo } from "../ui.js";

// Generate Build modal: copy-ready kfbuild / Dockerfile / Compose / docker build
// snippets for the current module selection, plus live logs when the in-app
// builder is enabled. Nothing here changes the running binary.
export function openBuildModal(state, { onDone } = {}) {
  document.getElementById("buildModal")?.remove();
  const root = document.createElement("div");
  root.id = "buildModal";
  root.className = "kf-modal";
  const st = { tab: "kfbuild", core: state.plan.core_version || state.running.core_version, gen: null, run: state.builder.current || null, lines: [], next: 0, poll: null };
  root.innerHTML = `<div class="modal-backdrop" data-act="close"></div>
    <div class="modal narrow" role="dialog" aria-label="Generate build">
      <header class="modal-head">
        <div><h2>${icon("cpu")}Generate Build</h2>
          <p class="muted small">Compile a new KyberForge binary or image with your selected modules, then restart. The running server is not changed by anything on this page.</p></div>
        <button class="icon-btn" data-act="close" aria-label="Close">${icon("x")}</button>
      </header>
      <div class="modal-scroll" id="bmBody"></div>
    </div>`;
  document.body.appendChild(root);
  document.body.classList.add("modal-open");
  requestAnimationFrame(() => root.classList.add("open"));
  const body = root.querySelector("#bmBody");

  function close() {
    clearTimeout(st.poll);
    root.classList.remove("open");
    document.body.classList.remove("modal-open");
    document.removeEventListener("keydown", onKey);
    setTimeout(() => root.remove(), 200);
    onDone?.();
  }
  const onKey = (e) => e.key === "Escape" && close();
  document.addEventListener("keydown", onKey);

  async function generate() {
    try {
      st.gen = await get(`/build/generate?core_version=${encodeURIComponent(st.core)}`);
      st.genError = null;
    } catch (e) {
      st.genError = e.message;
    }
    render();
  }

  const tabs = [
    ["kfbuild", "kfbuild CLI"],
    ["dockerfile", "Dockerfile"],
    ["compose", "Compose"],
    ["docker_build", "docker build (source)"],
  ];
  const tabHelp = {
    kfbuild: "Build a standalone binary on any machine with Go installed — the xcaddy workflow. Replace the binary on the coordinator and every worker node, then restart them.",
    dockerfile: "Builder pattern: compile in a golang stage and copy the binary over the official image. Save as Dockerfile.kyberforge next to your compose file.",
    compose: "Point your Compose service at Dockerfile.kyberforge and run `docker compose up -d --build`. Rebuild worker-node images the same way.",
    docker_build: "Build the full image from the KyberForge source with the KF_MODULES build argument.",
  };

  function changesHTML() {
    if (!state.changes.length) return `<div class="alert ok">${icon("check")}<div>Your selection matches the running build — generating will reproduce the current binary.</div></div>`;
    return `<div class="change-list">${state.changes.map((c) => `<div class="change ${c.kind}"><b>${c.kind === "add" ? "+" : c.kind === "remove" ? "−" : "~"}</b>
      <code>${esc(c.path)}</code><span class="muted small">${c.kind === "change" ? `${esc(c.from)} → ${esc(c.to)}` : esc(c.to || c.from || "")}</span></div>`).join("")}</div>`;
  }

  function runHTML() {
    const b = state.builder;
    const r = st.run;
    const head = `<div class="row between wrap gap"><h3>${icon("cpu")}Build on this server</h3>
      ${b.available ? `<button class="btn primary" data-act="build" ${r?.status === "running" ? "disabled" : ""}>${icon("cpu")}${r?.status === "running" ? "Building…" : "Build now"}</button>` : `<button class="btn" disabled title="${esc(b.reason)}">${icon("cpu")}Build now</button>`}</div>`;
    if (!b.available) return `${head}<div class="alert warn small">${icon("info")}<div>${esc(b.reason)}</div></div>`;
    if (!r) return `${head}<p class="muted small">Runs kfbuild on the coordinator and streams the log here. The new binary is written to the data directory; you still install it and restart.</p>`;
    const cls = r.status === "succeeded" ? "ok" : r.status === "running" ? "run" : "err";
    return `${head}
      <div class="build-status ${cls}">
        ${r.status === "running" ? `<span class="spinner"></span>` : icon(r.status === "succeeded" ? "check" : "alert")}
        <b>${esc(r.status)}</b>${r.status !== "running" ? ` · exit status ${r.exit_code}` : ""} · started ${fmtAgo(r.started_ts)}
        ${r.status === "running" ? `<button class="btn ghost sm" data-act="cancel-build">Cancel</button>` : ""}
      </div>
      ${r.error ? `<div class="alert err small">${icon("alert")}<div class="mono">${esc(r.error)}</div></div>` : ""}
      ${r.output ? `<div class="alert ok small">${icon("check")}<div>New binary: <code>${esc(r.output)}</code><br/>Install it in place of the current binary (or bake it into your image) and restart KyberForge and each worker node.</div></div>` : ""}
      <pre class="code build-log" id="buildLog">${esc(st.lines.join("\n")) || "waiting for output…"}</pre>`;
  }

  function render() {
    const sn = st.gen?.snippets;
    body.innerHTML = `
      <div class="alert warn">${icon("alert")}<div><b>A build and restart are required.</b> Go plugin modules are compiled into the binary;
        selecting them only edits the build plan. Worker nodes run their own binaries — rebuild their images too or they keep skipping the new plugins.</div></div>
      <section><h3>Pending changes</h3>${changesHTML()}</section>
      <section class="row gap wrap">
        <label class="field tight"><span>KyberForge core version</span>
          <input id="bmCore" value="${esc(st.core)}" spellcheck="false" placeholder="latest or v0.3.0"/></label>
        <button class="btn" data-act="regen">${icon("retry")}Regenerate</button>
        <span class="muted small">Running core: <code>${esc(state.running.core_version)}</code></span>
      </section>
      ${st.genError ? `<div class="alert err">${icon("alert")}<div>${esc(st.genError)}</div></div>` : ""}
      ${sn ? `
        ${sn.warnings.map((w) => `<div class="alert warn small">${icon("alert")}<div>${esc(w)}</div></div>`).join("")}
        <div class="seg">${tabs.map(([k, l]) => `<button data-tab="${k}" class="${st.tab === k ? "active" : ""}">${l}</button>`).join("")}</div>
        <p class="muted small">${tabHelp[st.tab]}</p>
        <div class="code-wrap"><pre class="code tall">${esc(sn[st.tab])}</pre><button class="btn sm copy-btn" data-act="copy">${icon("copy")}Copy</button></div>
        <details class="small muted"><summary>Modules in this build (${sn.modules.length})</summary><ul class="mono">${sn.modules.map((m) => `<li>${esc(m)}</li>`).join("")}</ul></details>` : `<div class="empty"><span class="spinner"></span> Generating…</div>`}
      <section class="build-run">${runHTML()}</section>`;
    const log = body.querySelector("#buildLog");
    if (log) log.scrollTop = log.scrollHeight;
  }

  async function pollRun() {
    clearTimeout(st.poll);
    if (!st.run) return;
    try {
      const r = await get(`/build/runs/${st.run.id}?since=${st.next}`);
      st.run = r.run;
      st.lines.push(...r.lines);
      st.next = r.next;
      render();
      if (r.run.status === "running") st.poll = setTimeout(pollRun, 700);
      else toast(r.run.status === "succeeded" ? "Build succeeded — install the new binary and restart" : `Build ${r.run.status}: ${r.run.error}`, r.run.status === "succeeded" ? "ok" : "err");
    } catch (e) {
      toast(`Lost build log: ${e.message}`, "err");
    }
  }

  root.addEventListener("click", async (e) => {
    const t = e.target.closest("[data-act],[data-tab]");
    if (!t) return;
    if (t.dataset.tab) { st.tab = t.dataset.tab; return render(); }
    switch (t.dataset.act) {
      case "close": return close();
      case "copy": return copyText(st.gen.snippets[st.tab]);
      case "regen": st.core = root.querySelector("#bmCore").value.trim() || "latest"; return generate();
      case "build":
        try {
          st.run = await post("/build/runs", { core_version: root.querySelector("#bmCore").value.trim() });
          st.lines = []; st.next = 0;
          render();
          body.querySelector(".build-run")?.scrollIntoView({ behavior: "smooth", block: "start" });
          pollRun();
        } catch (err) { toast(err.message, "err"); }
        return;
      case "cancel-build":
        try { await post(`/build/runs/${st.run.id}/cancel`); } catch (err) { toast(err.message, "err"); }
        return;
    }
  });
  render();
  generate();
  if (st.run) pollRun();
}
