import { icon } from "../ui.js";
import * as library from "./library.js";
import * as workers from "./workers.js";
import * as plugins from "./plugins.js";
import * as nodes from "./nodes.js";
import * as about from "./about.js";

const tabs = [
  { id: "library", label: "Library", icon: "folder", mod: library },
  { id: "workers", label: "Workers", icon: "cpu", mod: workers },
  { id: "plugins", label: "Plugins", icon: "plug", mod: plugins },
  { id: "nodes", label: "Nodes", icon: "server", mod: nodes },
  { id: "about", label: "About", icon: "info", mod: about },
];

export function mount(el, [tabId = "library"]) {
  const tab = tabs.find((t) => t.id === tabId) || tabs[0];
  el.innerHTML = `<div class="page settings">
    <h1 class="page-title">Settings</h1>
    <nav class="tabs" role="tablist">
      ${tabs.map((t) => `<a role="tab" href="#/settings/${t.id}" class="${t === tab ? "active" : ""}">${icon(t.icon)}<span>${t.label}</span></a>`).join("")}
    </nav>
    <div id="tab"></div>
  </div>`;
  return tab.mod.mount(el.querySelector("#tab"));
}
