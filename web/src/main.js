import "./style.css";
import { startLive, onConnection, live, subscribe } from "./api.js";
import { icon } from "./ui.js";
import * as dashboard from "./pages/dashboard.js";
import * as settings from "./pages/settings.js";

const app = document.getElementById("app");
app.innerHTML = `
  <header class="topbar">
    <a class="brand" href="#/">
      <img src="/favicon.svg" alt="" width="28" height="28" />
      <span>Kyber<b>Forge</b></span>
    </a>
    <nav class="mainnav">
      <a href="#/" data-route="dashboard">${icon("dashboard")}<span>Dashboard</span></a>
      <a href="#/settings/library" data-route="settings">${icon("settings")}<span>Settings</span></a>
    </nav>
    <div class="topbar-right">
      <span class="workers-pill" id="workersPill" title="Busy workers / worker slots on online nodes"></span>
      <span class="conn" id="conn"><i></i><span>connecting</span></span>
    </div>
  </header>
  <main id="view"></main>
`;

onConnection((ok) => {
  const el = document.getElementById("conn");
  el.classList.toggle("ok", ok);
  el.querySelector("span").textContent = ok ? "live" : "reconnecting…";
});
subscribe((s) => {
  document.getElementById("workersPill").innerHTML =
    `${icon("cpu")}<span><b>${s.stats.active_workers}</b>/${s.stats.worker_slots} workers</span>`;
});

let current = null;
function route() {
  const hash = location.hash.replace(/^#\/?/, "");
  const [page, ...rest] = hash.split("/");
  const view = document.getElementById("view");
  if (current?.unmount) current.unmount();
  view.innerHTML = "";
  document.querySelectorAll(".mainnav a").forEach((a) =>
    a.classList.toggle("active", a.dataset.route === (page === "settings" ? "settings" : "dashboard")),
  );
  const mod = page === "settings" ? settings : dashboard;
  current = mod.mount(view, rest) || null;
  window.scrollTo(0, 0);
}
window.addEventListener("hashchange", route);
startLive();
route();
window.__kf = live;
