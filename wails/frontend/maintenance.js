import * as api from "./api.js";
import { activeRun, controlSource, deviceHeaderLabel, deviceRows, filteredLogs, heartbeatView, interfaceOutputState,
  runPhaseLabel, timeLabel, transportLabel, transportView } from "./interface-view.js";
import { createPowerAmplifierDisplay } from "./power-amplifiers.js";

const element = (id) => document.getElementById(id);
const renderPowerAmplifiers = createPowerAmplifierDisplay(element("power-amplifiers"));
let current;
let stopping = false;
const logNodes = new Map();

function text(id, value) {
  const node = element(id);
  const next = String(value ?? "—");
  if (node.textContent !== next) node.textContent = next;
}

function showError(error = "") {
  text("interface-error", error);
  element("interface-error").hidden = !error;
}

function badge(id, value, tone = "neutral") {
  text(id, value);
  element(id).dataset.tone = tone;
}

function renderCards(state) {
  const device = state.device || {};
  const connection = device.connection || {};
  const connectionLabels = { connected: "TCP 已连接", connecting: "连接中", reconnecting: "重连中", disconnected: "未连接" };
  const connected = connection.phase === "connected";
  badge("device-phase", connectionLabels[connection.phase] || "未知", connected ? "success" : "neutral");
  text("device-address", connection.host ? `${connection.host} : ${connection.port}` : "未配置设备");
  text("device-heartbeat", connection.deviceStatus?.replace(/^●\s*/, "") || "设备状态未知");
  text("device-feedback", "最近反馈：" + timeLabel(state.deviceFeedbackAt));
  for (const name of ["tcp", "mqtt"]) {
    const status = state[name] || {};
    const view = transportView(status);
    badge(name + "-phase", view.text, view.tone);
    const address = status.address ? (name === "tcp" ? "上级 " : "") + status.address : "—";
    text(name + "-address", address);
    element(name + "-address").title = address;
    text(name + "-message", status.message || "等待配置");
  }
  text("tcp-clients", `已认证上级会话：${(state.clients || []).filter(client=>client.transport === "tcp").length}`);
  text("mqtt-activity", "最近收发：" + timeLabel(state.mqtt?.lastReceivedAt || state.mqtt?.lastSentAt));
  const run = state.run;
  badge("run-phase", runPhaseLabel(run?.phase), run?.phase === "running" ? "success" :
    ["unconfirmed", "failed"].includes(run?.phase) ? "error" : activeRun(run) ? "warning" : "neutral");
  text("run-label", run?.plan?.label || "未启动");
  text("run-source", run ? `${transportLabel(run.source)}${run.clientId ? " / " + run.clientId : ""}` : controlSource(null, state.owner));
  text("service-id", deviceHeaderLabel(state.settings?.deviceId));
  const output = interfaceOutputState(device, run, { stop: stopping });
  element("stop-output").disabled = !output.locked || output.phase === "stopping" || stopping;
  text("monitor-summary", run?.error || (activeRun(run) ? `任务 ${run.id} · ${runPhaseLabel(run.phase)}` : "关闭此窗口后，接口服务继续运行"));
  if (state.storageError) showError(state.storageError);
}

function renderSessions() {
  if (!current) return;
  const clients = current.clients || [];
  text("session-count", `${clients.length} 个认证会话`);
  const container = element("client-sessions");
  container.replaceChildren();
  if (!clients.length) {
    const empty = document.createElement("p");
    empty.className = "empty-state";
    empty.textContent = "暂无上级客户端连接";
    container.append(empty);
  }
  for (const client of clients) {
    const row = document.createElement("div");
    row.className = "client-session";
    const name = document.createElement("strong");
    name.textContent = `${transportLabel(client.transport)} / ${client.clientId}`;
    const role = document.createElement("span");
    role.className = "service-badge";
    role.textContent = client.controls ? "当前控制者" : "查看会话";
    role.dataset.tone = client.controls ? "success" : "neutral";
    const heartbeat = document.createElement("small");
    const view = heartbeatView(client);
    heartbeat.textContent = view.text;
    heartbeat.dataset.tone = view.tone;
    row.title = `最近心跳：${timeLabel(client.lastHeartbeatAt)}\n会话：${client.sessionId}`;
    row.append(name, role, heartbeat);
    container.append(row);
  }
  const owner = current.owner;
  if (owner) {
    const view = heartbeatView(owner);
    text("owner-heartbeat", view.text);
    element("owner-heartbeat").dataset.tone = view.tone;
  } else {
    text("owner-heartbeat", "无远程控制会话");
    element("owner-heartbeat").dataset.tone = "neutral";
  }
}

function logNode(entry) {
  const key = String(entry.id);
  if (logNodes.has(key)) return logNodes.get(key);
  const details = document.createElement("details");
  details.className = "command-entry";
  details.dataset.level = entry.level || "INFO";
  const summary = document.createElement("summary");
  const time = document.createElement("time");
  time.textContent = timeLabel(entry.time);
  const source = document.createElement("span");
  source.className = "command-source";
  source.textContent = `${transportLabel(entry.source)} ${entry.direction || ""}`.trim();
  const meaning = document.createElement("strong");
  meaning.textContent = entry.meaning || "通信记录";
  const level = document.createElement("span");
  level.className = "command-level";
  level.textContent = entry.level || "INFO";
  summary.append(time, source, meaning, level);
  const body = document.createElement("div");
  body.className = "command-detail";
  const meta = document.createElement("p");
  meta.textContent = [entry.clientId && "客户端：" + entry.clientId, entry.requestId && "请求：" + entry.requestId,
    entry.runId && "任务：" + entry.runId].filter(Boolean).join(" · ") ||
    (entry.source === "device" ? "未关联请求 · 设备通信记录" : "系统通信记录");
  const payload = document.createElement("pre");
  let content = entry.payload || "无附加报文";
  try { content = JSON.stringify(JSON.parse(content), null, 2); } catch { /* Device frames are plain text. */ }
  payload.textContent = content;
  const copy = document.createElement("button");
  copy.type = "button";
  copy.className = "text-action";
  copy.textContent = "复制记录";
  copy.addEventListener("click", () => perform(async () => {
    await api.copyLogText(`${time.textContent} ${source.textContent}\n${meaning.textContent}\n${meta.textContent}\n${content}`);
    copy.textContent = "已复制";
  }));
  body.append(meta, payload, copy);
  details.append(summary, body);
  logNodes.set(key, details);
  return details;
}

function renderLogs() {
  const logs = current?.logs || [];
  const filtered = filteredLogs(logs, { source: element("log-source").value,
    search: element("log-search").value, errors: element("errors-only").checked });
  const shown = filtered.slice(-300).reverse();
  text("log-count", `${filtered.length} 条记录${filtered.length > shown.length ? " · 显示最近 300 条" : ""}`);
  const ids = new Set(logs.map((entry) => String(entry.id)));
  for (const key of logNodes.keys()) if (!ids.has(key)) logNodes.delete(key);
  const container = element("command-list");
  container.replaceChildren(...shown.map(logNode));
  if (!shown.length) {
    const empty = document.createElement("p");
    empty.className = "empty-state";
    empty.textContent = logs.length ? "没有匹配的通信记录" : "暂未收到命令。启用接口后可查看请求、设备报文及执行结果。";
    container.append(empty);
  }
}

function renderDevice(state) {
  const device = state.device || {};
  renderPowerAmplifiers(device);
  const rows = deviceRows(device).map((entry) => {
    const row = document.createElement("tr");
    const name = document.createElement("th");
    name.scope = "row";
    name.textContent = entry.name;
    const status = document.createElement("td");
    status.textContent = entry.status;
    status.dataset.tone = entry.tone;
    const evidence = document.createElement("td");
    const range = document.createElement("span");
    range.textContent = entry.range;
    const source = document.createElement("small");
    source.textContent = entry.evidence;
    evidence.append(range, source);
    row.title = entry.detail;
    row.append(name, status, evidence);
    return row;
  });
  element("device-rows").replaceChildren(...rows);
  text("last-response", device.lastResponse || "暂无应答");
  text("pa-status", device.special?.paStatus || "未查询");
  text("run-config", state.run ? JSON.stringify({ request: state.run.request, plan: state.run.plan }, null, 2) : "尚无任务");
  const wire = element("device-wire-list");
  wire.replaceChildren(...(device.logs || []).slice(-100).reverse().map((entry) => {
    const item = document.createElement("pre");
    item.textContent = `${entry.time} ${entry.level}\n${entry.message}`;
    return item;
  }));
}

function render(state) {
  if (!state) return;
  if (state.instanceId === current?.instanceId && Number(state.seq) < Number(current.seq)) return;
  if (current?.instanceId && current.instanceId !== state.instanceId) logNodes.clear();
  current = state;
  renderCards(state);
  renderSessions();
  renderLogs();
  renderDevice(state);
}

async function perform(action) {
  showError();
  try { await action(); } catch (error) { showError(error?.message || String(error)); }
}

async function start() {
  await customElements.whenDefined("wa-button");
  for (const [id, action] of Object.entries({
    "open-operation": api.openOperation, "open-settings": api.openInterfaceSettings,
    "window-minimize": () => api.minimizeWindow("maintenance"),
    "window-maximize": () => api.toggleMaximizeWindow("maintenance"),
    "window-close": () => api.closeWindow("maintenance"),
    "refresh-state": async () => render(await api.getInterfaceState()),
  })) element(id).addEventListener("click", () => perform(action));
  element("stop-output").addEventListener("click", () => perform(async () => {
    if (stopping) return;
    stopping = true;
    if (current) renderCards(current);
    try {
      const reply = await api.stopOutput();
      if (reply?.code && !["OK", "IN_PROGRESS"].includes(reply.code)) throw new Error(reply.message || reply.code);
      render(await api.getInterfaceState());
    } finally {
      stopping = false;
      if (current) renderCards(current);
    }
  }));
  for (const id of ["log-source", "log-search", "errors-only"]) {
    element(id).addEventListener(id === "log-search" ? "input" : "change", renderLogs);
  }
  api.onInterfaceState(render);
  api.onInterfaceError(showError);
  api.onExitBlocked(showError);
  const timer = setInterval(renderSessions, 1000);
  addEventListener("pagehide", () => clearInterval(timer), { once: true });
  await perform(async () => render(await api.getInterfaceState()));
}

start();
