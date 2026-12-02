// Thin fetch wrapper: every non-2xx response becomes an Error carrying the
// server's explicit reason, so the UI never fails silently.
export async function api(method, path, body) {
  const opts = { method, headers: {} };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  let res;
  try {
    res = await fetch(`/api/v1${path}`, opts);
  } catch (e) {
    throw new Error(`Cannot reach KyberForge server: ${e.message}`);
  }
  const text = await res.text();
  let data = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = text;
  }
  if (!res.ok) {
    const msg = (data && data.error) || (typeof data === "string" && data) || res.statusText;
    throw new Error(msg);
  }
  return data;
}

export const get = (p) => api("GET", p);
export const post = (p, b) => api("POST", p, b ?? {});
export const put = (p, b) => api("PUT", p, b);
export const patch = (p, b) => api("PATCH", p, b);
export const del = (p) => api("DELETE", p);

// Live dashboard state over Server-Sent Events.
const listeners = new Set();
const connListeners = new Set();
export const live = { snap: null, connected: false };

export function subscribe(fn) {
  listeners.add(fn);
  if (live.snap) fn(live.snap);
  return () => listeners.delete(fn);
}

export function onConnection(fn) {
  connListeners.add(fn);
  fn(live.connected);
  return () => connListeners.delete(fn);
}

function setConnected(v) {
  if (live.connected === v) return;
  live.connected = v;
  connListeners.forEach((f) => f(v));
}

export function startLive() {
  const es = new EventSource("/api/v1/events");
  es.addEventListener("snapshot", (ev) => {
    live.snap = JSON.parse(ev.data);
    setConnected(true);
    listeners.forEach((f) => f(live.snap));
  });
  es.onerror = () => setConnected(false);
}
