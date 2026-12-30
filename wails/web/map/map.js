import { sources, mapPoint } from "./layers.js";

const $ = (id) => document.getElementById(id);
const map = L.map("map", { zoomControl: false, minZoom: 3, maxBounds: [[-85, -180], [85, 180]] });
map.attributionControl.setPrefix(false);
L.control.scale({ imperial: false }).addTo(map);
// This is an overview, never a fallback position for the device.
map.setView([35, 104], innerWidth < 760 ? 4 : 5);
let layerName = "gaodeSatellite", network = "client";
let tiles, marker, fix, tileTimeout;
let firstFix = true;
let userMoved = false;
const compact = matchMedia("(max-width: 760px)");
const panel = $("panel");
const dock = $("dock");
const sheet = matchMedia("(max-width: 980px)");
function centerDevice(zoom) {
  if (!marker) return;
  let offset = compact.matches ? [0, panel.offsetHeight / 2] : [0, 0];
  if (!dock.hidden) {
    const bounds = dock.getBoundingClientRect();
    if (sheet.matches) offset = [0, (innerHeight - bounds.top) / 2];
    else {
      const card = panel.getBoundingClientRect();
      const top = $("map").getBoundingClientRect().top;
      // On a small laptop the center of the remaining map can be behind
      // the receiver card. Use the open area beneath it in that case.
      const belowCard = bounds.left / 2 < card.right + 35 && card.bottom + 52 > (innerHeight + top) / 2;
      offset = [(innerWidth - bounds.left) / 2, belowCard ? (top - card.bottom) / 2 : 0];
    }
  }
  const point = map.project(marker.getLatLng(), zoom).add(offset);
  map.setView(map.unproject(point, zoom), zoom, { animate: false });
  userMoved = false;
}
function updateMarker() {
  $("locate").disabled = !fix;
  $("locate").title = fix ? "回到设备位置" : "等待定位";
  if (!fix) {
    marker?.remove();
    marker = null;
    firstFix = true;
    return;
  }
  const point = mapPoint(fix, sources[layerName]);
  if (!marker) {
    marker = L.marker(point, {
      icon: L.divIcon({ className: "position-dot", iconSize: [20, 20] }),
      title: "板卡位置", keyboard: false,
    }).addTo(map).bindTooltip("设备位置", { permanent: true, direction: "top", offset: [0, -14], opacity: 1 });
  } else {
    marker.setLatLng(point);
  }
  if (firstFix && !userMoved) centerDevice(16);
  firstFix = false;
}
function syncZoom() {
  $("zoom-in").disabled = map.getZoom() >= map.getMaxZoom();
  $("zoom-out").disabled = map.getZoom() <= map.getMinZoom();
}
map.on("dragstart zoomstart", () => { userMoved = true; });
map.on("zoomend", syncZoom);
$("zoom-in").onclick = () => map.zoomIn();
$("zoom-out").onclick = () => map.zoomOut();
$("locate").onclick = () => centerDevice(Math.max(map.getZoom(), 16));

function toggleDetails(expanded) {
  $("details").hidden = !expanded;
  $("collapse").setAttribute("aria-expanded", String(expanded));
  $("collapse").setAttribute("aria-label", expanded ? "收起定位详情" : "展开定位详情");
  if (!userMoved) centerDevice(map.getZoom());
}
$("collapse").onclick = () => toggleDetails($("details").hidden);
if (innerHeight < 520) toggleDetails(false);

function togglePicker(open) {
  $("layer-picker").hidden = !open;
  $("layer-toggle").setAttribute("aria-expanded", String(open));
}
$("layer-toggle").onclick = () => togglePicker($("layer-picker").hidden);
document.addEventListener("pointerdown", (event) => {
  if (!event.target.closest(".layers")) togglePicker(false);
});
document.addEventListener("keydown", (event) => {
  if (event.key === "Escape" && !$("layer-picker").hidden) {
    togglePicker(false);
    $("layer-toggle").focus();
  }
});
function selectLayer() {
  const source = sources[layerName];
  const url = network === "client" ? source.client : location.protocol + "//" + location.hostname + ":8081" + source.device;
  const centered = marker && !userMoved;
  tiles?.remove();
  clearTimeout(tileTimeout);
  $("notice").hidden = true;
  map.setMaxZoom(source.maxZoom);
  const active = L.tileLayer(url, {
    subdomains: "1234", maxZoom: source.maxZoom, maxNativeZoom: source.maxNativeZoom,
    noWrap: true, attribution: source.gaode ? "© 高德地图" : "© Google",
  });
  tiles = active;
  // Tile failures must not hide the receiver status or silently switch providers.
  let loaded = false;
  active.on("loading", () => {
    loaded = false;
    clearTimeout(tileTimeout);
    tileTimeout = setTimeout(() => { if (tiles === active && !loaded) $("notice").hidden = false; }, 8000);
  });
  active.on("tileload", () => {
    if (tiles !== active) return;
    loaded = true;
    $("notice").hidden = true;
  });
  active.on("load", () => {
    if (tiles !== active) return;
    clearTimeout(tileTimeout);
    $("notice").hidden = loaded;
  });
  active.addTo(map);
  $("layer-name").textContent = source.name;
  $("layer-toggle").setAttribute("aria-label", "切换底图，当前为" + source.name);
  $("layer-toggle").title = source.name;
  for (const button of document.querySelectorAll("[data-layer]")) {
    button.setAttribute("aria-pressed", String(button.dataset.layer === layerName));
  }
  for (const button of document.querySelectorAll("[data-network]")) {
    button.setAttribute("aria-pressed", String(button.dataset.network === network));
  }
  updateMarker();
  if (centered) centerDevice(map.getZoom());
  syncZoom();
}
for (const [id, source] of Object.entries(sources)) {
  const button = document.createElement("button");
  button.type = "button";
  button.dataset.layer = id;
  button.textContent = source.name;
  button.onclick = () => {
    layerName = id;
    selectLayer();
    togglePicker(false);
  };
  $("layers").append(button);
}
for (const button of document.querySelectorAll("[data-network]")) {
  button.onclick = () => {
    network = button.dataset.network;
    selectLayer();
  };
}
$("retry").onclick = selectLayer;
selectLayer();

const labels = { fixed: "已定位", searching: "未定位", no_data: "无数据", disconnected: "未连接", offline: "连接中断" };
const advice = {
  "ANTENNA OPEN": ["天线开路 · ANTENNA OPEN", "请接牢天线，并将其移至开阔处。"],
  "ANTENNA SHORT": ["天线短路 · ANTENNA SHORT", "请检查定位天线和馈线。"],
  searching: ["正在搜星", "请将天线放在开阔处，定位后将自动标记设备。"],
  no_data: ["未收到有效定位报文", "请检查串口连接和定位模块供电。"],
  disconnected: ["未连接定位模块", "请检查板卡 USB 接口，服务将自动重连。"],
  offline: ["暂时无法连接板卡", "请检查网络，页面将自动重试。"],
};
function value(id, text) {
  $(id).textContent = text ?? "—";
  $(id).toggleAttribute("data-empty", text == null);
}
function showPosition(position) {
  const { status, antenna, ageMs, satellitesUsed } = position;
  const online = status === "fixed" || status === "searching";
  fix = status === "fixed" ? position.fix : null;
  $("connection").textContent = online ? "定位模块在线" : status === "offline" ? "板卡失联" : "等待定位模块";
  $("connection").dataset.online = String(online);
  $("status").textContent = labels[status];
  $("status").dataset.status = status;
  const warning = advice[antenna] ?? advice[status];
  $("warning").hidden = !warning;
  if (warning) {
    $("reason").textContent = warning[0];
    $("advice").textContent = warning[1];
  }
  value("latitude", fix && fix.latitude.toFixed(6) + "°");
  value("longitude", fix && fix.longitude.toFixed(6) + "°");
  value("satellites", satellitesUsed == null ? null : satellitesUsed + " 颗");
  value("altitude", fix?.altitudeM?.toFixed(1));
  value("hdop", fix?.hdop?.toFixed(1));
  $("received").textContent = online ? "接收于 " + new Date(Date.now() - ageMs).toLocaleTimeString("zh-CN", { hour12: false }) : "等待数据";
  updateMarker();
}
let timer, pending;
async function refresh() {
  clearTimeout(timer);
  pending?.abort();
  const controller = new AbortController();
  pending = controller;
  const timeout = setTimeout(() => controller.abort(), 3000);
  try {
    const response = await fetch("/api/position", { cache: "no-store", signal: controller.signal });
    if (!response.ok) throw new Error("定位服务不可用");
    const position = await response.json();
    if (pending === controller) showPosition(position);
  } catch {
    if (pending === controller) showPosition({ status: "offline" });
  } finally {
    clearTimeout(timeout);
    if (pending === controller) timer = setTimeout(refresh, document.hidden ? 5000 : 1000);
  }
}
document.addEventListener("visibilitychange", () => { if (!document.hidden) refresh(); });
refresh();
// Keep the console mounted when folded so configuration drafts and the
// connection survive map navigation. Opening it never issues a device command.
const frame = $("console");
function loadConsole() {
  frame.hidden = true;
  $("dock-retry").hidden = true;
  $("dock-message").hidden = false;
  $("dock-hint").textContent = "正在连接板卡…";
  frame.src = "/operation.html";
}
frame.addEventListener("load", () => {
  if (!frame.hasAttribute("src")) return;
  const ready = Boolean(frame.contentDocument?.querySelector("#output-form"));
  frame.hidden = !ready;
  $("dock-message").hidden = ready;
  $("dock-retry").hidden = ready;
  if (!ready) $("dock-hint").textContent = "操作台加载失败，请检查板卡连接。";
});
$("dock-retry").onclick = loadConsole;
function expandDock(expand) {
  dock.classList.toggle("expanded", expand);
  const button = $("expand");
  button.setAttribute("aria-pressed", String(expand));
  button.title = expand ? "还原操作台" : "放大操作台";
  button.setAttribute("aria-label", button.title);
  if (!expand && !userMoved) centerDevice(map.getZoom());
}
function showDock() {
  const open = location.hash === "#operation";
  document.body.classList.toggle("operating", open);
  dock.hidden = !open;
  $("operation-link").setAttribute("aria-expanded", String(open));
  for (const link of [$("map-link"), $("operation-link")]) link.removeAttribute("aria-current");
  $(open ? "operation-link" : "map-link").setAttribute("aria-current", "page");
  togglePicker(false);
  expandDock(false);
  if (open && !frame.hasAttribute("src")) loadConsole();
}
$("fold").onclick = () => { location.hash = "map"; $("operation-link").focus(); };
$("expand").onclick = () => expandDock(!dock.classList.contains("expanded"));
addEventListener("hashchange", showDock);
addEventListener("message", (event) => {
  if (event.origin !== location.origin || event.source !== frame.contentWindow || event.data?.type !== "dr500:phase") return;
  const labels = { starting: "等待确认", running: "输出中", stopping: "正在关闭", unknown: "未确认" };
  const label = labels[event.data.phase];
  $("activity").hidden = !label;
  $("activity").textContent = label ?? "";
});
map.on("resize", () => { if (!userMoved && !dock.classList.contains("expanded")) centerDevice(map.getZoom()); });
showDock();
