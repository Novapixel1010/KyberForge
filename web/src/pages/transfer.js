import { patch } from "../api.js";
import { esc, icon, attempt, fmtAgo } from "../ui.js";

// Per-node file transfer mode: "network" (download/upload over HTTP) or
// "shared" (the node reads/writes the library through its own mounts).
export const MODES = {
  network: {
    label: "Transfer files over network",
    short: "Network",
    desc: "The node downloads the source, processes it in its local work/cache directory and uploads the finished file back. Network transfer adds extra copy time — best for remote/off-site nodes without direct access to the media mounts.",
  },
  shared: {
    label: "Use shared / mapped directories directly",
    short: "Shared",
    desc: "No download or upload: the node opens queued files and writes finished files directly through its own filesystem mounts. Fastest when the node can reach the same storage (NAS, SMB/NFS share, WSL mount).",
  },
};

const libDirs = (lib) => ({ src: lib?.source_dir || "/media/files", dst: lib?.dest_dir || "/media/movies" });

// The mapping rule, with a concrete example using this server's paths.
export function composeNoteHTML(lib) {
  const { src, dst } = libDirs(lib);
  return `<div class="alert warn mapping-note">${icon("alert")}<div>
    <b>Container mount paths must match.</b> In Docker Compose, the <i>container</i> side of each volume mapping (the right side of
    <code>host:container</code>) must be identical on the main server and the node — even when the host paths differ.
    This node must see the library at <code>${esc(src)}</code> and <code>${esc(dst)}</code>.
    <div class="map-example">
      <div><span class="muted small">Main server</span>
        <code>/media/files/.unmanic-queue:<b>/media/files</b></code>
        <code>/media/files/Emby/encode:<b>/media/movies</b></code></div>
      <div><span class="muted small">WSL node</span>
        <code>/library/.unmanic-queue:<b>/media/files</b></code>
        <code>/library/Emby/encode:<b>/media/movies</b></code></div>
    </div>
    <span class="small">Both map to <code>/media/files</code> and <code>/media/movies</code> inside the container, so paths in the queue mean the same file on both machines.</span>
    ${MAC_SMB_NOTE_HTML}
  </div></div>`;
}

// Shown wherever shared mode over SMB is relevant (kept in sync with runner.MacSMBNote).
export const MAC_SMB_NOTE_HTML = `<div class="mac-smb-note small">${icon("alert")}<span><b>macOS + SMB is currently unstable.</b>
  Sharing the library over SMB with macOS can make finished files invisible to the main server for a while, lock files and leave
  hidden <code>.smbdelete…</code> files. Use <b>Network</b> transfer for macOS nodes, or for any node while a Mac is connected to the share.</span></div>`;

// Banner for a node KyberForge paused by itself (or one close to it).
export function pausedHTML(n) {
  if (n.paused_reason) {
    return `<div class="alert err paused-note" role="status">${icon("alert")}<div>
      <b>Workers paused by KyberForge</b> <span class="muted small">${n.paused_ts ? fmtAgo(n.paused_ts) : ""}</span>
      <div class="small">${esc(n.paused_reason)}</div>
      <div class="row gap wrap paused-actions">
        <button type="button" class="btn sm primary" data-pause-act="resume">${icon("check")}Resume workers</button>
        ${!n.is_local && n.transfer_mode === "shared" ? `<button type="button" class="btn sm" data-pause-act="network">${icon("link")}Switch to network transfer &amp; resume</button>` : ""}
      </div></div></div>`;
  }
  if (n.delivery_failures > 0 && n.workers_enabled) {
    return `<div class="small t-warn paused-note">${icon("alert")} Last ${n.delivery_failures === 1 ? "delivery" : `${n.delivery_failures} deliveries`} from this node
      couldn't be seen by the main server; KyberForge pauses the node if this keeps happening.</div>`;
  }
  return "";
}

export async function pausedAction(node, act) {
  if (act === "network") {
    return attempt(() => patch(`/nodes/${node.id}`, { transfer_mode: "network", workers_enabled: true }), `${node.name}: network transfer, workers resumed`);
  }
  return attempt(() => patch(`/nodes/${node.id}`, { workers_enabled: true }), `${node.name}: workers resumed`);
}

// Result of the node's own check of the shared paths.
export function mountStatusHTML(n) {
  if (n.is_local || n.transfer_mode !== "shared") return "";
  const m = n.hardware?.mounts;
  if (!m) {
    return `<div class="mount-status pending">${n.online ? `<span class="spinner xs"></span> Waiting for ${esc(n.name)} to check its mounts…` : `${icon("info")} Mount check runs when the node is online.`}
      <span class="muted small">(Nodes older than this version keep using network transfer.)</span></div>`;
  }
  const row = (ok, label, path) => `<span class="${ok ? "t-ok" : "t-err"}">${icon(ok ? "check" : "x")}${label} <code>${esc(path || "—")}</code></span>`;
  return `<div class="mount-status ${m.source_ok && m.dest_ok && m.dest_writable ? "ok" : "err"}">
    <div class="row gap wrap">${row(m.source_ok, "source", m.source_dir)}${row(m.dest_ok && m.dest_writable, m.dest_ok && !m.dest_writable ? "destination (read-only)" : "destination", m.dest_dir || m.source_dir)}
      <span class="muted small">checked ${fmtAgo(m.checked_ts)}</span></div>
    ${m.error ? `<div class="small t-err">${esc(m.error)}</div><div class="small">This node won't claim jobs until it sees both paths — fix its volume mappings (container side must match the main server) or switch it to network transfer.</div>` : ""}
  </div>`;
}

// Full radio-card chooser (Nodes tab, wizard).
export function transferChooserHTML(mode, name = "transfer_mode", disabled = false) {
  return `<div class="transfer-choice" role="radiogroup">${Object.entries(MODES).map(([k, m]) => `
    <label class="tc-option ${mode === k ? "on" : ""}">
      <input type="radio" name="${esc(name)}" value="${k}" ${mode === k ? "checked" : ""} ${disabled ? "disabled" : ""}/>
      <span><span class="tc-title"><b>${icon(k === "network" ? "link" : "folder")}${m.label}</b>${k === "network" ? `<span class="chip mini">default</span>` : ""}</span>
      <small>${m.desc}</small></span>
    </label>`).join("")}</div>`;
}

// Compact segmented control (Workers tab).
export function transferSegHTML(n) {
  if (n.is_local) return `<span class="muted small row gap">${icon("folder")}Direct library access (built-in node)</span>`;
  return `<div class="seg" title="File transfer mode">${Object.entries(MODES).map(([k, m]) =>
    `<button type="button" data-transfer="${k}" class="${n.transfer_mode === k ? "active" : ""}">${icon(k === "network" ? "link" : "folder")}${m.short}</button>`).join("")}</div>`;
}

export async function setTransferMode(node, mode) {
  if (node.transfer_mode === mode) return;
  await attempt(() => patch(`/nodes/${node.id}`, { transfer_mode: mode }),
    mode === "shared" ? `${node.name}: using shared directories — checking its mounts…` : `${node.name}: transferring files over the network`);
}
