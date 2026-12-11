import * as api from "./api.js";

const BANDS = [
  { id: "band-1", minMHz: 1, maxMHz: 999, defaultMHz: 500, source: 6 },
  { id: "band-2", minMHz: 1000, maxMHz: 1999, defaultMHz: 1500, source: 6 },
  { id: "band-3", minMHz: 2000, maxMHz: 3999, defaultMHz: 3000, source: 6 },
  { id: "band-4", minMHz: 4000, maxMHz: 5999, defaultMHz: 4500, source: 6 },
  { id: "band-5", minMHz: 6000, maxMHz: 8000, defaultMHz: 7000, source: 5 },
];

const element = (id) => document.getElementById(id);
const drafts = new Map(BANDS.map((band) => [band.id, {
  centerMHz: String(band.defaultMHz),
  bandwidth: "10",
  points: [{ frequencyMHz: String(band.defaultMHz), bandwidth: "10" }],
}]));
let activeBandId = "band-4";
let currentState;
const pending = { connection: false, output: false, window: false };

function activeBand() {
  return BANDS.find((band) => band.id === activeBandId);
}

function waveform() {
  return Number(element("waveform-group").value);
}

function setError(id, message = "") {
  const node = element(id);
  node.textContent = operatorText(message);
  node.hidden = !message;
}

function operatorText(value) {
  return String(value ?? "")
    .replace("固件返回了逻辑地址，应返回物理功放地址0x01～0x04", "设备返回的功放地址异常")
    .replace(/（0x[0-9A-F]+）/gi, "")
    .replace(/ · 保留=[^·]*/g, "")
    .replace(/状态0x[0-9A-F]+/gi, "未知状态")
    .replace(/0x[0-9A-F]+/gi, "未知代码");
}

function saveBandDraft() {
  const draft = drafts.get(activeBandId);
  draft.centerMHz = element("center-frequency").value;
  draft.bandwidth = element("common-bandwidth").value;
  const rows = [...element("frequency-list").querySelectorAll(".point-row")];
  draft.points = rows.map((row) => ({
    frequencyMHz: row.querySelector(".point-frequency").value,
    bandwidth: row.querySelector(".point-bandwidth")?.value ?? "10",
  }));
}

function makePointRow(point, index, band, count) {
  const row = document.createElement("div");
  row.className = "point-row" + (band.source === 5 ? " point-row--independent" : "");
  row.dataset.index = String(index);

  const frequencyInput = document.createElement("wa-number-input");
  frequencyInput.className = "field point-frequency";
  frequencyInput.label = `频点 ${index + 1} · MHz`;
  frequencyInput.min = band.minMHz;
  frequencyInput.max = band.maxMHz;
  frequencyInput.step = 1;
  frequencyInput.required = true;
  frequencyInput.value = point.frequencyMHz;
  row.append(frequencyInput);

  if (band.source === 5) {
    const bandwidthInput = document.createElement("wa-number-input");
    bandwidthInput.className = "field point-bandwidth";
    bandwidthInput.label = "带宽";
    bandwidthInput.min = 0;
    bandwidthInput.max = 255;
    bandwidthInput.step = 1;
    bandwidthInput.required = true;
    bandwidthInput.value = point.bandwidth;
    row.append(bandwidthInput);
  }

  const removeButton = document.createElement("wa-button");
  removeButton.className = "button button--quiet";
  removeButton.type = "button";
  removeButton.variant = "brand";
  removeButton.appearance = "plain";
  removeButton.dataset.removePoint = String(index);
  const visibleLabel = document.createElement("span");
  visibleLabel.textContent = "移除";
  visibleLabel.setAttribute("aria-hidden", "true");
  const accessibleLabel = document.createElement("span");
  accessibleLabel.className = "sr-only";
  accessibleLabel.textContent = `移除频点 ${index + 1}`;
  removeButton.append(visibleLabel, accessibleLabel);
  removeButton.disabled = count === 1;
  row.append(removeButton);
  return row;
}

function renderPointRows() {
  const band = activeBand();
  const points = drafts.get(activeBandId).points;
  element("frequency-list").replaceChildren(...points.map((point, index) => makePointRow(point, index, band, points.length)));
  element("add-frequency").disabled = points.length >= 81;
}

function renderWaveform() {
  const mode = waveform();
  const multi = mode === 40;
  element("single-fields").hidden = multi;
  element("multi-fields").hidden = !multi;
  element("offset-field").hidden = mode !== 49 && mode !== 50;
  element("range-note").hidden = !multi;
  element("common-bandwidth-field").hidden = activeBand().source === 5;
}

function renderBand() {
  const band = activeBand();
  const draft = drafts.get(activeBandId);
  const center = element("center-frequency");
  center.min = band.minMHz;
  center.max = band.maxMHz;
  center.value = draft.centerMHz;
  element("common-bandwidth").value = draft.bandwidth;
  renderPointRows();
  renderWaveform();
}

function addPoint() {
  saveBandDraft();
  const band = activeBand();
  const draft = drafts.get(activeBandId);
  if (draft.points.length >= 81) return;
  const previous = Number(draft.points.at(-1)?.frequencyMHz);
  const next = Math.min(band.maxMHz, Math.max(band.minMHz, (Number.isFinite(previous) ? previous : band.defaultMHz) + 10));
  draft.points.push({ frequencyMHz: String(next), bandwidth: "10" });
  renderPointRows();
}

function removePoint(index) {
  saveBandDraft();
  const points = drafts.get(activeBandId).points;
  if (points.length <= 1) return;
  points.splice(index, 1);
  renderPointRows();
}

function activeInputs() {
  const inputs = [element("duration-seconds")];
  if (waveform() === 40) {
    inputs.push(...element("frequency-list").querySelectorAll(".point-frequency"));
    if (activeBand().source === 5) {
      inputs.push(...element("frequency-list").querySelectorAll(".point-bandwidth"));
    } else {
      inputs.push(element("common-bandwidth"));
    }
  } else {
    inputs.push(element("center-frequency"));
    if (waveform() === 49 || waveform() === 50) inputs.push(element("offset-khz"));
  }
  return inputs;
}

function validNumber(input) {
  const raw = String(input.value ?? "").trim();
  const value = Number(raw);
  const valid = /^\d+$/.test(raw) && Number.isSafeInteger(value) &&
    (input.min === undefined || value >= Number(input.min)) &&
    (input.max === undefined || value <= Number(input.max));
  if (!valid) input.focus();
  return valid;
}

function buildRequest() {
  const mode = waveform();
  const rows = [...element("frequency-list").querySelectorAll(".point-row")];
  return {
    source: activeBand().source,
    mode,
    centerMHz: Number(element("center-frequency").value),
    offsetKHz: Number(element("offset-khz").value),
    frequenciesText: rows.map((row) => String(Number(row.querySelector(".point-frequency").value))).join(", "),
    bandwidth: Number(element("common-bandwidth").value),
    bandwidthsText: rows.map((row) => String(Number(row.querySelector(".point-bandwidth")?.value ?? "10"))).join(", "),
    durationSeconds: Number(element("duration-seconds").value),
  };
}

function renderState(state) {
  if (!state || typeof state !== "object") return;
  if (currentState && Number(state.revision) < Number(currentState.revision)) return;
  const previous = currentState;
  currentState = state;

  const connection = state.connection ?? {};
  const phase = connection.phase ?? "disconnected";
  const labels = { disconnected: "未连接", connecting: "连接中", reconnecting: "正在重连", connected: "已连接" };
  const status = element("connection-status");
  status.textContent = labels[phase] ?? "未连接";
  status.dataset.tone = phase === "connected" ? "success" : phase === "disconnected" ? "neutral" : "warning";
  element("device-status").textContent = phase === "reconnecting" ? "连接中断，正在重试" :
    phase === "connecting" ? "正在连接设备" :
    phase === "connected" ? operatorText(String(connection.deviceStatus ?? "等待设备应答").replace(/^●\s*/, "")) : "设备状态未知";
  element("connect-button").disabled = phase !== "disconnected" || pending.connection;
  element("disconnect-button").disabled = phase === "disconnected" || pending.connection;
  element("disconnect-button").textContent = phase === "reconnecting" ? "停止重连" : phase === "connecting" ? "取消连接" : "断开设备";
  element("open-advanced").disabled = pending.window;
  element("host").disabled = phase !== "disconnected";
  element("port").disabled = phase !== "disconnected";
  if (!previous || previous.connection?.host !== connection.host) element("host").value = connection.host ?? "192.168.2.7";
  if (!previous || previous.connection?.port !== connection.port) element("port").value = String(connection.port ?? 8082);

  element("start-output").disabled = phase !== "connected" || pending.output;
  const knownSource = state.special?.lastSource === 5 || state.special?.lastSource === 6;
  element("stop-output").disabled = phase !== "connected" || !knownSource || pending.output;
  const hint = element("action-hint");
  hint.textContent = phase === "connected" ? "" : phase === "reconnecting" ? "重连成功后可继续操作" : "连接设备后可启动输出";
  hint.hidden = phase === "connected";

  const output = element("output-status");
  output.textContent = operatorText(state.special?.status ?? "当前输出：未启动");
  output.title = output.textContent;
  output.dataset.tone = state.special?.tone ?? "neutral";
}

async function perform(action, errorId, activity) {
  if (activity && pending[activity]) return;
  setError(errorId);
  if (activity) {
    pending[activity] = true;
    if (currentState) renderState(currentState);
  }
  try {
    await action();
  } catch (error) {
    setError(errorId, error instanceof Error ? error.message : String(error));
  } finally {
    if (activity) {
      pending[activity] = false;
      if (currentState) renderState(currentState);
    }
  }
}

function bindEvents() {
  element("window-minimize").addEventListener("click", () => perform(() => api.minimizeWindow("operation"), "connection-error"));
  element("window-maximize").addEventListener("click", () => perform(() => api.toggleMaximizeWindow("operation"), "connection-error"));
  element("window-close").addEventListener("click", () => perform(() => api.closeWindow("operation"), "connection-error"));
  element("connection-form").addEventListener("submit", (event) => {
    event.preventDefault();
    const hostInput = element("host");
    const host = String(hostInput.value ?? "").trim();
    const port = element("port");
    if (!host) {
      hostInput.focus();
      setError("connection-error", "请输入设备 IP");
      return;
    }
    if (!validNumber(port)) {
      setError("connection-error", "端口需为 1–65535 的整数");
      return;
    }
    perform(() => api.connect(host, Number(port.value)), "connection-error", "connection");
  });
  element("disconnect-button").addEventListener("click", () => perform(() => api.disconnect(), "connection-error", "connection"));
  element("open-advanced").addEventListener("click", () => perform(() => api.openAdvanced(), "connection-error", "window"));
  element("connection-form").addEventListener("input", () => setError("connection-error"));

  element("waveform-group").addEventListener("change", () => {
    saveBandDraft();
    renderWaveform();
    setError("output-error");
  });
  element("band-group").addEventListener("change", () => {
    saveBandDraft();
    activeBandId = element("band-group").value;
    renderBand();
    setError("output-error");
  });
  element("add-frequency").addEventListener("click", () => {
    addPoint();
    setError("output-error");
  });
  element("frequency-list").addEventListener("click", (event) => {
    const button = event.target.closest("[data-remove-point]");
    if (!button) return;
    removePoint(Number(button.dataset.removePoint));
    setError("output-error");
  });
  element("output-form").addEventListener("input", () => setError("output-error"));
  element("output-form").addEventListener("submit", (event) => {
    event.preventDefault();
    if (currentState?.connection?.phase !== "connected") {
      setError("output-error", "请先连接设备");
      return;
    }
    for (const input of activeInputs()) {
      if (!validNumber(input)) {
        setError("output-error", "请检查当前波形和频点范围内的输入值");
        return;
      }
    }
    perform(() => api.startSpecial(buildRequest()), "output-error", "output");
  });
  element("stop-output").addEventListener("click", () => perform(() => api.stopSpecial(0), "output-error", "output"));
}

async function start() {
  await Promise.all(["wa-button", "wa-input", "wa-number-input", "wa-radio-group", "wa-radio"]
    .map((name) => customElements.whenDefined(name)));
  renderBand();
  bindEvents();
  api.onState(renderState);
  try {
    renderState(await api.getState());
  } catch (error) {
    setError("connection-error", `无法读取设备状态：${error instanceof Error ? error.message : String(error)}`);
  }
}

start();
