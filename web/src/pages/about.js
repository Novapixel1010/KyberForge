import { get, put, post } from "../api.js";
import { esc, icon, fmtAgo, toast } from "../ui.js";

// Custom root CAs: what is trusted, by whom, and any problems.
function caHTML(t) {
  if (!t) return "";
  const trust = (c) => c.trusted_by === "system"
    ? `<span class="chip green">${icon("check")}system store</span>`
    : `<span class="chip amber" title="Trusted by KyberForge's own HTTPS client; the system store could not be updated">KyberForge only</span>`;
  const rows = t.certs.map((c) => `<tr>
      <td><b>${esc(c.subject)}</b><div class="muted small mono">${esc(c.source)}</div>${c.problem ? `<div class="small t-err">${esc(c.problem)}</div>` : ""}</td>
      <td class="small ${c.expired ? "t-err" : ""}">${esc(new Date(c.not_after).toLocaleDateString())}</td>
      <td>${trust(c)}</td></tr>`).join("");
  return `<section class="card">
    <div class="row between wrap gap"><h3 class="row gap">${icon("link")}Custom CA certificates</h3>
      <span class="muted small">${t.system_roots >= 0 ? `${t.system_roots} system roots` : `<span class="t-err">system roots unavailable</span>`}</span></div>
    <p class="muted small">Internal HTTPS services (e.g. a dashboard or plugin repository behind a homelab CA) need their root CA trusted.
      Put the CA's PEM file in <code>./certs</code>, mount it with <code>./certs:/certs:ro</code>, set
      <code>CUSTOM_CA_CERT=/certs/homelab-root.pem</code> and restart. It is added <i>on top of</i> the public roots, so GitHub and other public endpoints keep working.</p>
    ${t.errors.map((e) => `<div class="alert err small">${icon("alert")}<div>${esc(e)}</div></div>`).join("")}
    ${t.warnings.map((w) => `<div class="alert warn small">${icon("alert")}<div>${esc(w)}</div></div>`).join("")}
    ${t.certs.length ? `<table class="table"><thead><tr><th>Certificate</th><th>Expires</th><th>Trusted by</th></tr></thead><tbody>${rows}</tbody></table>`
      : `<div class="muted small">No custom CA certificates configured — only the public system roots are trusted.</div>`}
    <div class="muted small" style="margin-top:8px">${t.custom_ca_cert ? `CUSTOM_CA_CERT=<code>${esc(t.custom_ca_cert)}</code> · ` : ""}${t.ssl_cert_file ? `SSL_CERT_FILE=<code>${esc(t.ssl_cert_file)}</code>` : "SSL_CERT_FILE not set (system bundle)"}</div>
  </section>`;
}

// Project details compiled into the binary from internal/about/about.json.
function projectHTML(p) {
  if (!p || (!p.paragraph && !(p.links || []).length)) return "";
  return `<aside class="about-project">
    ${p.title ? `<h3>${esc(p.title)}</h3>` : ""}
    ${p.paragraph ? `<p class="muted">${esc(p.paragraph)}</p>` : ""}
    ${(p.links || []).length ? `<ul class="about-links">${p.links.map((l) => `<li><a href="${esc(l.url)}" target="_blank" rel="noopener noreferrer">${icon("link")}${esc(l.label)}</a></li>`).join("")}</ul>` : ""}
  </aside>`;
}

export function mount(el) {
  el.innerHTML = `<div class="stack"><div id="aboutCard"><div class="muted pad">Loading…</div></div><div id="caCard"></div><div id="dashPush"></div></div>`;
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
    el.querySelector("#aboutCard").innerHTML = `<section class="card about">
      <div class="about-head"><img src="/favicon.svg" width="56" height="56" alt=""/><div><h2>Kyber<b>Forge</b></h2>
      <p class="muted">Self-hosted, distributed media &amp; task worker.</p></div></div>
      <div class="about-body"><dl class="kv wide">${rows.map(([k, v]) => `<dt>${k}</dt><dd>${v}</dd>`).join("")}</dl>${projectHTML(a.project)}</div>
      <p class="muted small">${icon("info")} API: <code>/api/v1</code> (documented in <code>api/README.md</code>) · Health: <code>/healthz</code> · Live events: <code>/api/v1/events</code> (SSE)</p>
    </section>`;
    el.querySelector("#caCard").innerHTML = caHTML(a.tls);
  }).catch((e) => (el.querySelector("#aboutCard").innerHTML = `<div class="alert err">${icon("alert")}<div>${esc(e.message)}</div></div>`));

  // ---------- External Dashboard Push ----------
  const box = el.querySelector("#dashPush");
  let cfg = null;
  let testResult = null;

  function resultHTML(r, label) {
    if (!r) return "";
    const ok = r.ok;
    return `<div class="push-result ${ok ? "ok" : "err"}">
      <div class="row gap wrap">${icon(ok ? "check" : "alert")}<b>${label}: ${ok ? "delivered" : "failed"}</b>
        ${r.status_code ? `<code>HTTP ${esc(r.status)}</code>` : ""}<span class="muted small">${r.duration_ms} ms · ${r.items} items · ${esc(r.reason)} · ${fmtAgo(Date.parse(r.at) / 1000)}</span></div>
      ${r.url ? `<div class="small mono muted">POST ${esc(r.url)}</div>` : ""}
      ${r.error ? `<div class="small mono t-err">${esc(r.error)}</div>` : ""}
      ${r.body ? `<details class="small"><summary>Response body</summary><pre class="code">${esc(r.body)}</pre></details>` : ""}
    </div>`;
  }

  function render() {
    const c = cfg;
    box.innerHTML = `<section class="card">
      <div class="row between wrap gap"><h3>${icon("link")}External Dashboard Push</h3>
        <span class="chip ${c.enabled ? "green" : ""}">${c.enabled ? "enabled" : "disabled"}</span></div>
      <p class="muted small">Optional. Pushes KyberForge's queue to an external dashboard such as <b>rip-dashboard</b> — items
        <i>waiting to encode</i>, active <i>encoding</i> jobs with progress, ETC and node, plus completions and failures — whenever something
        changes and on a heartbeat, so the dashboard never polls. The dashboard must accept <code>POST ${esc("/api/kyberforge/ingest")}</code>
        (schema <code>${esc(c.schema)}</code>).</p>
      <form id="dpForm" class="stack" autocomplete="off">
        <label class="switch-row"><input type="checkbox" class="switch" name="enabled" ${c.enabled ? "checked" : ""}/>
          <span><b>Push to an external dashboard</b><small>Disabled by default. Nothing is sent until this is on.</small></span></label>
        <div class="grid2">
          <label class="field"><span>Dashboard base URL</span><input name="base_url" value="${esc(c.base_url)}" placeholder="http://rip:8085 or https://movierip.example.com/" spellcheck="false"/>
            <small>${c.endpoint ? `Pushes to <code>${esc(c.endpoint)}</code>` : "KyberForge appends /api/kyberforge/ingest."}</small></label>
          <label class="field"><span>Bearer token / API key (optional)</span>
            <input name="api_key" type="password" placeholder="${c.has_api_key ? `saved (${esc(c.api_key_hint || "set")}) — leave blank to keep` : "none"}" autocomplete="new-password" spellcheck="false"/>
            <small>Sent as <code>Authorization: Bearer …</code>. Set the same value as <code>KYBERFORGE_TOKEN</code> on the dashboard.
              ${c.has_api_key ? `<a href="#" data-act="clear-key">Remove saved key</a>` : ""}</small></label>
        </div>
        <label class="field" style="max-width:260px"><span>Heartbeat (seconds)</span><input type="number" name="interval_seconds" min="5" value="${c.interval_seconds}"/>
          <small>Changes are pushed within ~3 s; this is the keep-alive.</small></label>
        <div class="form-actions">
          <button type="button" class="btn" data-act="test">${icon("retry")}Test Push</button>
          <button type="submit" class="btn primary">${icon("check")}Save</button>
        </div>
      </form>
      <div id="dpTest">${resultHTML(testResult, "Test push")}</div>
      ${c.enabled ? resultHTML(c.last, "Last automatic push") || `<div class="muted small">No automatic push yet.</div>` : ""}
    </section>`;
  }

  function formBody(includeKey = true) {
    const f = new FormData(box.querySelector("#dpForm"));
    const body = { enabled: f.get("enabled") === "on", base_url: f.get("base_url"), interval_seconds: parseInt(f.get("interval_seconds"), 10) || 30 };
    const k = f.get("api_key");
    if (includeKey && k) body.api_key = k; // omitted = keep the saved key
    return body;
  }

  async function load() {
    try {
      cfg = await get("/integrations/dashboard");
      if (!box.querySelector("#dpForm input:focus")) render();
    } catch (e) {
      box.innerHTML = `<div class="alert err">${icon("alert")}<div>${esc(e.message)}</div></div>`;
    }
  }

  box.addEventListener("submit", async (e) => {
    e.preventDefault();
    try {
      cfg = await put("/integrations/dashboard", formBody());
      toast(cfg.enabled ? "Dashboard push enabled" : "Dashboard push settings saved (disabled)");
      render();
    } catch (err) { toast(err.message, "err"); }
  });
  box.addEventListener("click", async (e) => {
    const t = e.target.closest("[data-act]");
    if (!t) return;
    e.preventDefault();
    if (t.dataset.act === "test") {
      t.disabled = true;
      t.innerHTML = `<span class="spinner xs"></span>Testing…`;
      try {
        testResult = await post("/integrations/dashboard/test", formBody());
        toast(testResult.ok ? `Test push delivered (HTTP ${testResult.status_code})` : `Test push failed: ${testResult.error}`, testResult.ok ? "ok" : "err");
      } catch (err) {
        testResult = { ok: false, error: err.message, reason: "test", duration_ms: 0, items: 0, at: new Date().toISOString() };
      }
      const keep = formBody(false);
      cfg = { ...cfg, ...keep };
      render();
    }
    if (t.dataset.act === "clear-key") {
      try {
        cfg = await put("/integrations/dashboard", { ...formBody(false), api_key: "" });
        toast("Saved API key removed");
        render();
      } catch (err) { toast(err.message, "err"); }
    }
  });
  load();
  const timer = setInterval(load, 10000);
  return { unmount() { clearInterval(timer); } };
}
