// Browser implementation of the API used by the existing desktop views.
const view = location.pathname.slice(1, -5);
const docked = view === "operation" && window.parent !== window;
const header = document.querySelector(".app-header");
const windowControls = header.querySelector(".window-controls, #window-close");
windowControls.hidden = true;
function addLink(label, href) {
  const link = document.createElement("a");
  link.textContent = label;
  link.href = href;
  link.style.cssText = "color:#1053d2;font-weight:600;text-decoration:none;padding:8px 10px";
  header.append(link);
}
if (view === "log-detail") addLink("通信日志", "/logs.html");
if (["logs", "interface-settings", "log-detail"].includes(view)) addLink("操作台", "/#operation");
if (docked) {
  const styles = document.createElement("link");
  styles.rel = "stylesheet";
  styles.href = "/dock.css";
  document.head.append(styles);
  const display = document.getElementById("output-display");
  const sendPhase = () => parent.postMessage({ type: "dr500:phase", phase: display.dataset.phase }, location.origin);
  new MutationObserver(sendPhase).observe(display, { attributes: true, attributeFilter: ["data-phase"] });
} else {
  addLink("定位地图", "/");
}

async function request(path, options) {
  const response = await fetch("/api/" + path, { signal: AbortSignal.timeout(15000), ...options });
  if (!response.ok && response.status !== 304) throw new Error((await response.text()).trim());
  return response;
}
async function action(name, body = {}) {
  const response = await request(name, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
  });
  return response.json();
}

// Only relative countdowns use the browser's clock. Preserve board timestamps in logs.
function alignDeadlines(state, serverTime) {
  const offset = Date.now() - serverTime;
  const align = (item, key) => {
    if (item?.[key]) item[key] = new Date(Date.parse(item[key]) + offset).toISOString();
  };
  const { legacy, narrow, special } = state.device;
  for (const channel of [...legacy, ...narrow, ...(special.activeOutputs || [])]) align(channel, "autoStopAt");
  for (const client of state.clients) align(client, "expiresAt");
  align(state.owner, "expiresAt");
}

let etag, instance, updateDevice, updateInterfaces, timer;
const offline = document.createElement("span");
offline.style.cssText = "color:#a82a19;background:#fff0e9;padding:4px 6px;border-radius:4px";
offline.textContent = "板卡失联，状态已过期";
offline.hidden = true;
header.querySelector("h1").after(offline);
async function readState(conditional = false) {
  const headers = conditional && etag ? { "If-None-Match": etag } : {};
  const response = await request("state?view=" + view, { headers, signal: AbortSignal.timeout(4000) });
  offline.hidden = true;
  if (response.status === 304) return;
  const state = await response.json();
  // A new service instance restarts revisions at zero. Refresh the view once.
  if (instance && instance !== state.instanceId) location.reload();
  instance = state.instanceId;
  alignDeadlines(state, Number(response.headers.get("X-Board-Time")));
  if (conditional) etag = response.headers.get("ETag");
  return state;
}
async function poll() {
  try {
    const state = await readState(true);
    if (state) {
      updateDevice?.(state.device);
      updateInterfaces?.(state);
    }
  } catch {
    offline.hidden = false;
    etag = null;
  } finally {
    timer = setTimeout(poll, document.hidden ? 3000 : 600);
  }
}
function watch() {
  timer ??= setTimeout(poll, 500);
}
export const onState = (callback) => { updateDevice = callback; watch(); };
export const onInterfaceState = (callback) => { updateInterfaces = callback; watch(); };
export const getInterfaceState = () => readState();
export const getState = async () => (await readState()).device;
export const connect = (host, port) => action("connect", { host, port });
export const disconnect = () => action("disconnect");
export const queryDeviceVersion = () => action("version");
export const configureAttenuation = (request) => action("attenuation", request);
export const saveConnectionSettings = (settings) => action("settings", settings);
export const previewOutput = (request) => action("preview", request);
export const startOutput = (request) => action("start", request);
export const stopOutput = () => action("stop");
export const clearLog = () => action("clear-logs");
export const setHideHeartbeatLogs = (value) => action("hide-heartbeats", value);
export const setShowLogFrames = (value) => action("show-frames", value);
export const toggleLogLevel = (level) => action("log-level", level);
export const getLogDetail = () => action("log-detail", Number(new URLSearchParams(location.search).get("id")));
export async function explainLogFrame(id) {
  const detail = await action("log-detail", id);
  if (detail.error) throw new Error(detail.error);
  return detail.fields;
}
export const saveLog = () => location.assign("/api/logs.txt");
export async function copyLogText(value) {
  if (navigator.clipboard) return navigator.clipboard.writeText(value);
  const field = document.createElement("textarea");
  field.value = value;
  field.style.position = "fixed";
  document.body.append(field);
  field.select();
  try {
    if (!document.execCommand("copy")) throw new Error("无法写入剪贴板");
  } finally { field.remove(); }
}
export const openLogs = () => window.open("/logs.html", "_blank", "noopener");
export const openLogDetail = (id) => window.open("/log-detail.html?id=" + id, "_blank", "noopener");
export const openOperation = () => location.assign("/#operation");
export const openMaintenance = () => location.assign("/maintenance.html");
export const openInterfaceSettings = () => docked ? window.open("/interface-settings.html", "_blank", "noopener") : location.assign("/interface-settings.html");
// Native window controls are hidden. Browser navigation and errors are handled above.
export const closeWindow = async () => history.back();
export const minimizeWindow = async () => {};
export const toggleMaximizeWindow = async () => {};
export const onExitBlocked = () => {};
export const onInterfaceError = () => {};
export const onLogDetail = () => {};
