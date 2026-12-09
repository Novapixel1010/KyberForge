import { get, post, del, subscribe } from "../api.js";
import { esc, icon, attempt, fmtAgo, fmtBytes, copyText, fmtDuration } from "../ui.js";
import { transferChooserHTML, mountStatusHTML, composeNoteHTML, setTransferMode, pausedHTML, pausedAction } from "./transfer.js";

// Node onboarding: generate a one-time token, show ready-to-run snippets,
// then verify the handshake and first heartbeat live.
export function mount(el) {
  let wizard = null; // { step, name, serverURL, pairing, token, image, repair, snippetTab, status, node }
  let pollTimer = null;
  let snap = null;
  let lib = null;
  get("/settings/library").then((r) => { lib = r.settings; if (snap) renderNodes(); if (wizard) renderWizard(); }).catch(() => {});

  el.innerHTML = `<div class="stack">
    <div class="row between wrap gap">
      <p class="muted">Link more machines to share the queue. Each node either transfers files over the network (download, process locally, upload)
        or reads and writes the library directly through shared mounts — choose per node below.</p>
      <button class="btn primary" data-act="add">${icon("plus")}Add node</button>
    </div>
    <div id="wizard"></div>
    <div id="nodeList" class="node-grid"></div>
  </div>`;

  const W = () => el.querySelector("#wizard");

  function snippets() {
    const w = wizard;
    const name = w.name || "kyberforge-node";
    const slug = name.toLowerCase().replace(/[^a-z0-9-]+/g, "-");
    const shared = w.transferMode === "shared";
    const src = lib?.source_dir || "/media/files";
    const dst = lib?.dest_dir || "/media/movies";
    const composeMedia = shared ? `
      # Shared mode: host paths may differ, but the CONTAINER paths (right side)
      # must be exactly the same as on the main server.
      - /path/on/this/host/to/queue:${src}
      - /path/on/this/host/to/output:${dst}` : "";
    const runMedia = shared ? `
  -v /path/on/this/host/to/queue:${src} \\
  -v /path/on/this/host/to/output:${dst} \\` : "";
    return {
      compose: `services:
  ${slug}:
    image: ${w.image}
    container_name: ${slug}
    restart: unless-stopped
    environment:
      - KF_MODE=node
      - KF_SERVER_URL=${w.serverURL}
      - KF_PAIR_TOKEN=${w.token}
      - KF_NODE_NAME=${name}
      - PUID=1001
      - PGID=1001
      - TZ=America/Denver
    volumes:
      - ./${slug}/config:/config
      - /tmp/${slug}:/tmp/unmanic${composeMedia}
    devices:
      - /dev/dri:/dev/dri        # Intel/AMD VAAPI & QSV (remove if absent)
    # NVIDIA: uncomment to use NVENC
    # runtime: nvidia
    # deploy:
    #   resources:
    #     reservations:
    #       devices:
    #         - driver: nvidia
    #           count: all
    #           capabilities: [gpu]`,
      docker: `docker run -d --name ${slug} --restart unless-stopped \\
  -e KF_MODE=node \\
  -e KF_SERVER_URL=${w.serverURL} \\
  -e KF_PAIR_TOKEN=${w.token} \\
  -e KF_NODE_NAME=${name} \\
  -e PUID=1001 -e PGID=1001 -e TZ=America/Denver \\
  -v $PWD/${slug}/config:/config \\
  -v /tmp/${slug}:/tmp/unmanic \\${runMedia}
  --device /dev/dri:/dev/dri \\
  ${w.image}`,
      apple: `# Apple silicon: build the arm64 image on this Mac first (no prebuilt image).
git clone https://github.com/novapixel1010/kyberforge.git
cd kyberforge/docker-arm

cat > .env <<'ENV'
KF_SERVER_URL=${w.serverURL}
KF_PAIR_TOKEN=${w.token}
KF_NODE_NAME=${name}
KF_CONTAINER_NAME=${slug}
TZ=America/Denver
ENV

docker compose build
docker compose up -d${shared ? `
# Shared mode: in docker-compose.yml, uncomment the media volumes and map
# this Mac's paths to the SAME container paths as the main server:
#   - /Volumes/…/queue:${src}
#   - /Volumes/…/output:${dst}` : ""}`,
      binary: `KF_SERVER_URL=${w.serverURL} \\
KF_PAIR_TOKEN=${w.token} \\
KF_NODE_NAME=${name} \\
kyberforge node --data ./kf-node --cache /tmp/kf-node${shared ? `
# shared mode: this machine must see the library at ${src} and ${dst}` : ""}`,
    };
  }

  // Deployment snippet tabs, in display order ("Apple silicon" right of "Binary").
  const SNIP_TABS = [["compose", "Docker Compose"], ["docker", "docker run"], ["binary", "Binary"], ["apple", "Apple silicon"]];

  function appleWarningHTML() {
    return `<div class="alert warn apple-warn" role="alert">${icon("alert")}<div>
      <b>Build an Apple silicon image first</b>
      <p>The published image <code>${esc(wizard.image)}</code> is built for x86_64 (amd64) Linux hosts. On an M-series Mac it
        would only run under slow emulation, and its <code>/dev/dri</code> GPU passthrough fails on macOS. Build a native
        <code>linux/arm64</code> image on the Mac instead.</p>
      <ul>
        <li>Encoding runs on the CPU: Docker on macOS has no GPU access, so keep the FFmpeg plugin on CPU (hardware
          settings fall back to software). Give Docker Desktop enough CPUs and memory.</li>
        <li>The image is local only (<code>kyberforge:arm64</code>). If Compose reports <em>No such image</em>, run the build step again.</li>
        <li><b>Use Network transfer for this node:</b> sharing the library over SMB with macOS is currently unstable (files the main server
          can't see yet, file locks, <code>.smbdelete…</code> files).</li>
      </ul>
      <p class="apple-build"><b>Build from the <code>docker-arm</code> folder</b> of the KyberForge repository:
        <code>cd docker-arm</code>, then <code>docker compose build</code> and <code>docker compose up -d</code>.</p>
    </div></div>`;
  }

  function step(n, label, state, detail = "") {
    const ic = state === "done" ? icon("check") : state === "active" ? `<span class="spinner"></span>` : state === "err" ? icon("alert") : `<span class="step-num">${n}</span>`;
    return `<li class="vstep ${state}"><span class="vstep-icon">${ic}</span><div><b>${label}</b>${detail ? `<div class="muted small">${detail}</div>` : ""}</div></li>`;
  }

  function renderWizard() {
    if (!wizard) { W().innerHTML = ""; return; }
    const w = wizard;
    if (w.step === 1) {
      W().innerHTML = `<section class="card wizard">
        <div class="wizard-head"><h3>${icon("link")}${w.repair ? `Re-pair ${esc(w.name)}` : "Connect a new node"}</h3><button class="icon-btn" data-act="close">${icon("x")}</button></div>
        <ol class="hsteps"><li class="active">1 · Identify</li><li>2 · Deploy</li><li>3 · Verify</li></ol>
        <div class="grid2">
          <label class="field"><span>Node name</span><input id="wzName" value="${esc(w.name)}" placeholder="gpu-box" ${w.repair ? "disabled" : ""}/><small>Shown on job cards and in the high-resolution node selector.</small></label>
          <label class="field"><span>Server URL reachable from the node</span><input id="wzURL" value="${esc(w.serverURL)}" spellcheck="false"/><small>Use this machine's LAN address, not <code>localhost</code>, for remote hosts.</small></label>
        </div>
        <div class="field"><span>File transfer mode</span>${transferChooserHTML(w.transferMode, "wz_transfer", !!w.repair)}
          ${w.repair ? `<small>Re-pairing keeps the node's current mode; change it on the node card.</small>` : ""}</div>
        ${w.transferMode === "shared" ? composeNoteHTML(lib) : ""}
        <div class="form-actions"><button class="btn primary" data-act="gen">${icon("plus")}Generate pairing token</button></div>
      </section>`;
      return;
    }
    const sn = snippets();
    const p = w.pairing;
    const st = p.status;
    const expired = st === "expired";
    const left = p.expires_ts - Date.now() / 1000;
    const hw = w.node?.hardware;
    const hwText = hw ? `${hw.cpus} CPU threads · ${fmtBytes(hw.memory_bytes)} RAM · ${esc(hw.ffmpeg_version || "no ffmpeg")}${hw.nvidia_gpus?.length ? " · " + esc(hw.nvidia_gpus.join(", ")) : ""}${hw.render_devices?.length ? " · " + esc(hw.render_devices.join(", ")) : ""}${hw.hw_encoders?.length ? `<br>HW encoders: ${esc(hw.hw_encoders.join(", "))}` : ""}<br>Plugins: ${esc((hw.plugins || []).join(", ") || "none")}` : "";
    const online = w.node?.online;
    W().innerHTML = `<section class="card wizard">
      <div class="wizard-head"><h3>${icon("link")}${w.repair ? "Re-pair" : "Connect"} <b>${esc(w.name || "new node")}</b></h3><button class="icon-btn" data-act="close">${icon("x")}</button></div>
      <ol class="hsteps"><li class="done">1 · Identify</li><li class="${st === "pending" ? "active" : "done"}">2 · Deploy</li><li class="${st === "verified" ? "done" : st === "handshake" ? "active" : ""}">3 · Verify</li></ol>
      <div class="wizard-body">
        <div class="wz-left">
          <div class="token-box"><span class="muted small">Pairing token · single use · ${expired ? `<span class="t-err">expired</span>` : st !== "pending" ? `<span class="t-ok">used</span>` : `expires in ${fmtDuration(left)}`}</span>
            <div class="row gap"><code class="token">${esc(w.token)}</code><button class="icon-btn" data-copy="token" title="Copy token">${icon("copy")}</button></div></div>
          <div class="seg" role="group" aria-label="Deployment method">${SNIP_TABS.map(([t, label]) => `<button type="button" data-snip="${t}" class="${w.snippetTab === t ? "active" : ""}${t === "apple" ? " nocap" : ""}" aria-pressed="${w.snippetTab === t}">${label}</button>`).join("")}</div>
          ${w.snippetTab === "apple" ? appleWarningHTML() : ""}
          <div class="code-wrap"><pre class="code">${esc(sn[w.snippetTab])}</pre><button class="btn sm copy-btn" data-copy="snippet">${icon("copy")}Copy</button></div>
          <p class="muted small">The token is exchanged for a permanent node key stored in the node's <code>/config/node.json</code>. ${w.repair ? "The old key stops working as soon as the node re-pairs." : ""}</p>
          ${w.transferMode === "shared" ? `<div class="alert warn small">${icon("alert")}<div>Shared mode: replace the <code>/path/on/this/host/…</code> placeholders with this machine's paths to the same storage. Keep the right-hand container paths exactly as shown — they must match the main server.</div></div>` : ""}
        </div>
        <div class="wz-right">
          <h4>Live handshake</h4>
          <ol class="vsteps">
            ${step(1, "Pairing token generated", "done", `id ${esc(p.id)}`)}
            ${step(2, st === "pending" || expired ? "Waiting for the node to connect" : "Node connected", expired ? "err" : st === "pending" ? "active" : "done", st === "pending" ? "Start the node with the snippet on the left…" : expired ? "Token expired — generate a new one." : esc(p.message))}
            ${step(3, "Handshake & key exchange", st === "handshake" || st === "verified" ? "done" : "", p.handshake_ts ? `at ${new Date(p.handshake_ts * 1000).toLocaleTimeString()}` : "")}
            ${step(4, "First heartbeat verified", st === "verified" ? "done" : st === "handshake" ? "active" : "", p.verified_ts ? `at ${new Date(p.verified_ts * 1000).toLocaleTimeString()}` : "")}
            ${step(5, "Connection health", w.node ? (online ? "done" : "err") : "", w.node ? `${online ? "online" : "offline"} · last seen ${fmtAgo(w.node.last_seen_ts)}${w.node.address ? " from " + esc(w.node.address) : ""}` : "")}
          </ol>
          ${hw ? `<div class="hw-box"><b>${icon("cpu")}Detected hardware</b><div class="small muted">${hwText}</div></div>` : ""}
          ${st === "verified" ? `<div class="alert ok">${icon("check")}<div><b>${esc(w.node?.name)}</b> is linked and will start claiming jobs. Adjust its workers in <a href="#/settings/workers">Settings → Workers</a>.</div></div>
            <div class="form-actions"><button class="btn primary" data-act="close">Done</button></div>` : ""}
          ${expired ? `<div class="form-actions"><button class="btn primary" data-act="gen">${icon("retry")}New token</button></div>` : ""}
        </div>
      </div>
    </section>`;
  }

  async function poll() {
    clearTimeout(pollTimer);
    if (!wizard?.pairing) return;
    try {
      const r = await get(`/pairing/${wizard.pairing.id}`);
      wizard.pairing = r.pairing;
      wizard.node = r.node || null;
      renderWizard();
    } catch (e) { /* transient; keep polling */ }
    if (wizard && wizard.pairing.status !== "expired") pollTimer = setTimeout(poll, wizard.pairing.status === "verified" ? 4000 : 1500);
  }

  async function generate() {
    if (wizard.step === 1) {
      wizard.name = el.querySelector("#wzName").value.trim();
      wizard.serverURL = el.querySelector("#wzURL").value.trim().replace(/\/$/, "");
    }
    const r = await attempt(() => wizard.repair ? post(`/nodes/${wizard.repair}/repair`) : post("/pairing", { name: wizard.name, transfer_mode: wizard.transferMode }));
    wizard.token = r.token;
    wizard.image = r.image;
    wizard.pairing = r;
    wizard.node = null;
    wizard.step = 2;
    renderWizard();
    poll();
  }

  function startWizard(repairNode) {
    wizard = { step: 1, name: repairNode?.name || "", serverURL: location.origin, snippetTab: "compose", repair: repairNode?.id || "",
      transferMode: repairNode?.transfer_mode || "network" };
    renderWizard();
    W().scrollIntoView({ behavior: "smooth", block: "start" });
  }

  el.addEventListener("change", async (e) => {
    const r = e.target;
    if (r.name === "wz_transfer" && wizard) {
      wizard.name = el.querySelector("#wzName")?.value.trim() ?? wizard.name;
      wizard.serverURL = el.querySelector("#wzURL")?.value.trim() ?? wizard.serverURL;
      wizard.transferMode = r.value;
      return renderWizard();
    }
    if (r.name?.startsWith("tm_")) {
      const node = snap?.nodes.find((n) => n.id === r.closest("[data-node]")?.dataset.node);
      if (node) await setTransferMode(node, r.value);
    }
  });

  el.addEventListener("click", async (e) => {
    const t = e.target.closest("[data-act],[data-copy],[data-snip]");
    if (!t) return;
    if (t.dataset.snip) { wizard.snippetTab = t.dataset.snip; return renderWizard(); }
    if (t.dataset.copy) return copyText(t.dataset.copy === "token" ? wizard.token : snippets()[wizard.snippetTab]);
    const act = t.dataset.act;
    if (act === "add") return startWizard(null);
    if (act === "close") { wizard = null; clearTimeout(pollTimer); return renderWizard(); }
    if (act === "gen") return generate().catch(() => {});
    const card = t.closest("[data-node]");
    const node = snap?.nodes.find((n) => n.id === card?.dataset.node);
    if (act === "repair" && node) return startWizard(node);
    if (t.dataset.pauseAct && node) return pausedAction(node, t.dataset.pauseAct).catch(() => {});
    if (act === "unlink" && node) {
      if (!confirm(`Unlink ${node.name}? Its running jobs are re-queued and its key is revoked.`)) return;
      await attempt(() => del(`/nodes/${node.id}`), `${node.name} unlinked`).catch(() => {});
    }
  });

  function nodeCard(n) {
    const hw = n.hardware || {};
    const gpus = [...(hw.nvidia_gpus || []), ...(hw.render_devices || []).map((d) => d.split("/").pop())];
    return `<article class="card node-card ${n.online ? "" : "offline"}" data-node="${esc(n.id)}">
      <div class="row between">
        <div class="row gap"><span class="dot ${n.online ? "on" : ""}"></span><h3>${esc(n.name)}</h3>${n.is_local ? `<span class="chip">built-in</span>` : ""}</div>
        <span class="status-pill ${n.online ? "s-completed" : "s-failed"}">${n.online ? "online" : "offline"}</span>
      </div>
      <div class="muted small">${n.is_local ? "Runs inside the coordinator" : esc(n.address || "—")} · v${esc(n.version || "?")} · seen ${fmtAgo(n.last_seen_ts)}</div>
      ${pausedHTML(n)}
      <div class="node-stats">
        <div><span class="muted small">Workers</span><b>${n.online ? n.active_workers : 0}/${n.workers_enabled ? n.worker_count : 0}</b><span class="small ${n.workers_enabled ? "t-ok" : "t-warn"}">${n.workers_enabled ? "on" : "off"}</span></div>
        <div><span class="muted small">CPU</span><b>${hw.cpus || "?"}</b><span class="small muted">threads</span></div>
        <div><span class="muted small">RAM</span><b>${hw.memory_bytes ? fmtBytes(hw.memory_bytes) : "?"}</b></div>
      </div>
      <div class="small row gap">${icon("gpu")}${gpus.length ? esc(gpus.join(", ")) : `<span class="muted">no GPU detected</span>`}</div>
      ${hw.hw_encoders?.length ? `<div class="enc-chips"><span class="muted small">FFmpeg HW encoders:</span>${hw.hw_encoders.map((e) => `<span class="chip mini">${esc(e)}</span>`).join("")}</div>` : ""}
      <div class="small muted">Plugins: ${(hw.plugins || []).map((p) => `<code>${esc(p)}</code>`).join(" ") || "none"} · ${esc(hw.ffmpeg_version || "ffmpeg not found")}</div>
      <div class="node-transfer">
        <h4>File transfer</h4>
        ${n.is_local ? `<div class="small muted">${icon("folder")} The built-in node reads and writes the library in place.</div>`
          : transferChooserHTML(n.transfer_mode || "network", "tm_" + n.id)}
        ${mountStatusHTML(n)}
        ${!n.is_local && n.transfer_mode === "shared" ? composeNoteHTML(lib) : ""}
      </div>
      ${n.is_local ? "" : `<div class="node-actions">
        <button class="btn sm" data-act="repair">${icon("link")}Re-pair</button>
        <button class="btn danger sm" data-act="unlink">${icon("unlink")}Unlink</button></div>`}
    </article>`;
  }

  // Re-render cards only when something visible changed (keeps radio clicks stable).
  let lastSig = "";
  function renderNodes(force = true) {
    const sig = JSON.stringify(snap.nodes.map((n) => [n.id, n.online, n.transfer_mode, n.hardware?.mounts, n.active_workers, n.worker_count, n.workers_enabled, Math.floor(n.last_seen_ts / 30), n.paused_reason, n.delivery_failures]));
    if (!force && sig === lastSig) return;
    lastSig = sig;
    el.querySelector("#nodeList").innerHTML = snap.nodes.map(nodeCard).join("");
  }
  const unsub = subscribe((s) => {
    snap = s;
    renderNodes(false);
  });
  const tick = setInterval(() => wizard?.step === 2 && renderWizard(), 1000);
  return { unmount() { unsub(); clearTimeout(pollTimer); clearInterval(tick); } };
}
