import * as api from "./api.js";

const LEGACY_CARDS = [
  { address: 1, band: "0–1 GHz", lowMHz: 1, highMHz: 999, startMHz: 900, stopMHz: 950 },
  { address: 2, band: "1–2 GHz", lowMHz: 1000, highMHz: 1999, startMHz: 1500, stopMHz: 1540 },
  { address: 3, band: "2–4 GHz", lowMHz: 2000, highMHz: 3999, startMHz: 2400, stopMHz: 2440 },
  { address: 4, band: "4–6 GHz", lowMHz: 4000, highMHz: 6000, startMHz: 5600, stopMHz: 5800 },
];

const element = (id) => document.getElementById(id);
let currentState;
let previewSequence = 0;
let independentBandwidth = false;
let renderedLogRevision = "";

function setText(id, value) {
  element(id).textContent = value ?? "";
}

function setTone(id, tone = "neutral") {
  element(id).dataset.tone = tone || "neutral";
}

function operatorText(value) {
  return String(value ?? "")
    .replace("固件返回了逻辑地址，应返回物理功放地址0x01～0x04", "设备返回的功放地址异常")
    .replace(/（0x[0-9A-F]+）/gi, "")
    .replace(/ · 保留=[^·]*/g, "")
    .replace(/状态0x[0-9A-F]+/gi, "未知状态")
    .replace(/0x[0-9A-F]+/gi, "未知代码");
}

function readableResponse(value) {
  const text = operatorText(value || "暂无应答");
  if (text === "暂无应答") return { text, tone: "neutral" };
  return { text, tone: text.endsWith(" · 成功") ? "success" : "error" };
}

function showError(message) {
  setText("error-dialog-message", operatorText(message));
  const dialog = element("error-dialog");
  if (!dialog.open) dialog.showModal();
}

async function perform(action) {
  try {
    await action();
  } catch (error) {
    showError(error instanceof Error ? error.message : String(error));
  }
}

function valid(...controls) {
  return controls.every((control) => control.reportValidity());
}

function legacyCardMarkup(card) {
  const number = String(card.address).padStart(2, "0");
  return `
    <article class="legacy-card" data-address="${card.address}">
      <div class="legacy-card__header">
        <div>
          <h3 class="legacy-card__title">Signal${number}</h3>
          <span class="legacy-card__sub">功放${card.address} · <span id="legacy-band-${card.address}">${card.band}</span></span>
        </div>
        <label class="check-label"><input class="legacy-select" type="checkbox" aria-label="批量选择 Signal${number}" />批量选择</label>
      </div>
      <div class="legacy-card__fields">
        <label class="field"><span>起始频率 <small>MHz</small></span><input class="legacy-start" type="number" min="${card.lowMHz}" max="${card.highMHz}" value="${card.startMHz}" /></label>
        <label class="field"><span>截止频率 <small>MHz</small></span><input class="legacy-stop" type="number" min="${card.lowMHz}" max="${card.highMHz}" value="${card.stopMHz}" /></label>
      </div>
      <div class="legacy-card__actions">
        <button type="button" class="button button--success" data-legacy-action="open">开启链路</button>
        <button type="button" class="button button--danger-quiet" data-legacy-action="close">关闭链路</button>
        <button type="button" class="button button--primary button--wide" data-legacy-action="set">设置频段</button>
        <button type="button" class="button" data-legacy-action="frequency-query">查询频段</button>
        <button type="button" class="button" data-legacy-action="status-query">查询状态</button>
      </div>
      <p class="legacy-card__status" id="legacy-status-${card.address}" data-tone="neutral" aria-live="polite">待机</p>
    </article>`;
}

function narrowRowMarkup(address) {
  return `
    <div class="narrow-row" data-address="${address}">
      <label class="check-label"><input class="narrow-select" type="checkbox" aria-label="选择窄带功放${address}" />窄带功放${address}</label>
      <span class="narrow-row__status" id="narrow-status-${address}" data-tone="neutral" aria-live="polite">关闭/未知</span>
      <button type="button" class="button button--success" data-narrow-action="open">打开</button>
      <button type="button" class="button button--danger-quiet" data-narrow-action="close">关闭</button>
    </div>`;
}

function cardFor(address) {
  return element("legacy-grid").querySelector(`[data-address="${address}"]`);
}

function selectedLegacy() {
  return [...document.querySelectorAll(".legacy-card")]
    .filter((card) => card.querySelector(".legacy-select").checked)
    .map((card) => Number(card.dataset.address));
}

function selectedNarrow() {
  return [...document.querySelectorAll(".narrow-row")]
    .filter((row) => row.querySelector(".narrow-select").checked)
    .map((row) => Number(row.dataset.address));
}

function legacyFrequencyEntry(address) {
  const card = cardFor(address);
  const start = card.querySelector(".legacy-start");
  const stop = card.querySelector(".legacy-stop");
  if (!valid(start, stop)) return null;
  return { address, startMHz: Number(start.value), stopMHz: Number(stop.value) };
}

function specialRequest() {
  return {
    source: Number(element("special-source").value),
    mode: Number(element("special-mode").value),
    centerMHz: Number(element("center-mhz").value),
    offsetKHz: Number(element("offset-khz").value),
    frequenciesText: element("frequencies-text").value,
    bandwidth: Number(element("bandwidth").value),
    bandwidthsText: element("bandwidths-text").value,
  };
}

function specialInputsValid(forAttenuation = false) {
  updateSpecialFields();
  const mode = Number(element("special-mode").value);
  const controls = [];
  if (mode === 40) {
    controls.push(element("frequencies-text"));
    if (!forAttenuation) controls.push(element(independentBandwidth ? "bandwidths-text" : "bandwidth"));
  } else {
    controls.push(element("center-mhz"));
    if (!forAttenuation && (mode === 49 || mode === 50)) controls.push(element("offset-khz"));
  }
  if (forAttenuation) controls.push(element("attenuation-db"));
  return valid(...controls);
}

function updateSpecialFields() {
  const mode = Number(element("special-mode").value);
  const multi = mode === 40;
  const source = Number(element("special-source").value);
  const frequencies = element("frequencies-text").value
    .replace(/[，；;]/g, ",")
    .split(",")
    .map((value) => value.trim())
    .filter(Boolean);
  const autoSignal05 = source === 0 && frequencies.length > 0 && frequencies.every((value) =>
    /^[+-]?\d+$/.test(value) && Number(value) >= 6000 && Number(value) <= 8000);
  independentBandwidth = multi && (source === 5 || autoSignal05);
  element("center-field").classList.toggle("is-hidden", multi);
  element("offset-field").classList.toggle("is-hidden", mode !== 49 && mode !== 50);
  element("frequencies-field").classList.toggle("is-hidden", !multi);
  element("bandwidth-field").classList.toggle("is-hidden", !multi || independentBandwidth);
  element("bandwidths-field").classList.toggle("is-hidden", !multi || !independentBandwidth);
}

async function updatePreview() {
  const sequence = ++previewSequence;
  const request = specialRequest();
  try {
    const preview = await api.previewSpecial(request);
    if (sequence !== previewSequence) return;
    setText("route-hint", preview.routeHint);
    setTone("route-hint", preview.error ? "error" : "neutral");
  } catch (error) {
    if (sequence !== previewSequence) return;
    setText("route-hint", `参数提示：${error instanceof Error ? error.message : String(error)}`);
    setTone("route-hint", "error");
  }
}

function renderLogs(logs) {
  const list = element("log-list");
  const scroll = element("log-scroll");
  const items = Array.isArray(logs) ? logs : [];
  const last = items.at(-1);
  const signature = `${items.length}:${last?.time ?? ""}:${last?.level ?? ""}:${last?.message ?? ""}`;
  if (signature === renderedLogRevision) return;
  renderedLogRevision = signature;

  const stickToBottom = scroll.scrollTop + scroll.clientHeight >= scroll.scrollHeight - 20;
  const fragment = document.createDocumentFragment();
  for (const entry of items) {
    const row = document.createElement("li");
    row.className = "log-entry";
    row.dataset.level = entry.level;
    const time = document.createElement("span");
    time.className = "log-entry__time";
    time.textContent = entry.time ?? "";
    const level = document.createElement("span");
    level.className = "log-entry__level";
    level.textContent = entry.level ?? "";
    const message = document.createElement("span");
    message.className = "log-entry__message";
    message.textContent = entry.message ?? "";
    row.append(time, level, message);
    fragment.append(row);
  }
  list.replaceChildren(fragment);
  if (stickToBottom) scroll.scrollTop = scroll.scrollHeight;
}

function renderState(state) {
  if (!state || typeof state !== "object") return;
  if (currentState && Number(state.revision) < Number(currentState.revision)) return;
  const previous = currentState;
  currentState = state;

  const connection = state.connection ?? {};
  const phase = connection.phase ?? "disconnected";
  const phaseLabel = { disconnected: "未连接", connecting: "连接中…", connected: "已连接" };
  setText("connection-status", phaseLabel[phase] ?? connection.status ?? phase);
  setTone("connection-status", phase === "connected" ? "success" : phase === "connecting" ? "warning" : "neutral");
  setText("device-status", String(connection.deviceStatus ?? "设备状态未知").replace(/^●\s*/, ""));
  setTone("device-status", /正常/.test(connection.deviceStatus) ? "success" : /等待/.test(connection.deviceStatus) ? "warning" : /超时|离线|错误/.test(connection.deviceStatus) ? "error" : "neutral");
  element("connect-button").disabled = phase !== "disconnected";
  element("disconnect-button").disabled = phase !== "connected";
  element("host").disabled = phase !== "disconnected";
  element("port").disabled = phase !== "disconnected";
  if (!previous || previous.connection?.host !== connection.host) element("host").value = connection.host ?? "192.168.2.7";
  if (!previous || previous.connection?.port !== connection.port) element("port").value = connection.port ?? 8082;

  for (const card of state.legacy ?? []) {
    const container = cardFor(card.address);
    if (!container) continue;
    const previousCard = previous?.legacy?.find((item) => item.address === card.address);
    const start = container.querySelector(".legacy-start");
    const stop = container.querySelector(".legacy-stop");
    start.min = card.lowMHz;
    start.max = card.highMHz;
    stop.min = card.lowMHz;
    stop.max = card.highMHz;
    const queryUpdated = previousCard?.frequencyQueryRevision !== card.frequencyQueryRevision;
    if (queryUpdated || !previousCard || previousCard.startMHz !== card.startMHz) start.value = card.startMHz;
    if (queryUpdated || !previousCard || previousCard.stopMHz !== card.stopMHz) stop.value = card.stopMHz;
    setText(`legacy-band-${card.address}`, card.band);
    setText(`legacy-status-${card.address}`, operatorText(card.status ?? "待机"));
    setTone(`legacy-status-${card.address}`, card.tone);
  }

  for (const channel of state.narrow ?? []) {
    setText(`narrow-status-${channel.address}`, operatorText(channel.status ?? "关闭/未知"));
    setTone(`narrow-status-${channel.address}`, channel.tone);
  }

  setText("special-status", operatorText(state.special?.status ?? "当前输出：未启动"));
  setTone("special-status", state.special?.tone);
  setText("special-pa-status", operatorText(state.special?.paStatus ?? "功放状态：未查询"));
  setTone("special-pa-status", state.special?.paTone);

  const heartbeat = state.heartbeat ?? {};
  setText("heartbeat-status", heartbeat.status ?? "未连接");
  if (!previous || previous.heartbeat?.auto !== heartbeat.auto) element("heartbeat-auto").checked = Boolean(heartbeat.auto);
  if (!previous || previous.heartbeat?.intervalSeconds !== heartbeat.intervalSeconds) element("heartbeat-interval").value = heartbeat.intervalSeconds ?? 30;
  if (!previous || previous.heartbeat?.logFrames !== heartbeat.logFrames) element("heartbeat-log").checked = Boolean(heartbeat.logFrames);

  const response = readableResponse(state.lastResponse);
  setText("last-response", response.text);
  setTone("last-response", response.tone);
  setText("status-message", operatorText(state.statusMessage || "就绪"));
  renderLogs(state.logs);
}

function bindLegacyActions() {
  element("legacy-grid").addEventListener("click", (event) => {
    const button = event.target.closest("[data-legacy-action]");
    if (!button) return;
    const address = Number(button.closest(".legacy-card").dataset.address);
    const action = button.dataset.legacyAction;
    if (action === "open" || action === "close") {
      perform(() => api.legacyEnable(address, action === "open"));
    } else if (action === "set") {
      const entry = legacyFrequencyEntry(address);
      if (entry) perform(() => api.legacyFrequency(address, entry.startMHz, entry.stopMHz));
    } else if (action === "frequency-query") {
      perform(() => api.legacyFrequencyQuery(address));
    } else if (action === "status-query") {
      perform(() => api.legacyStatusQuery(address));
    }
  });

  element("legacy-select-all").addEventListener("click", () => document.querySelectorAll(".legacy-select").forEach((box) => { box.checked = true; }));
  element("legacy-select-none").addEventListener("click", () => document.querySelectorAll(".legacy-select").forEach((box) => { box.checked = false; }));

  for (const [id, enabled] of [["legacy-batch-open", true], ["legacy-batch-close", false]]) {
    element(id).addEventListener("click", () => {
      const addresses = selectedLegacy();
      perform(() => api.batchLegacyEnable(addresses, enabled));
    });
  }

  element("legacy-batch-frequency").addEventListener("click", () => {
    const addresses = selectedLegacy();
    const entries = addresses.map(legacyFrequencyEntry);
    if (entries.some((entry) => !entry)) return;
    perform(() => api.batchLegacyFrequency(entries));
  });
}

function bindNarrowActions() {
  element("narrow-list").addEventListener("click", (event) => {
    const button = event.target.closest("[data-narrow-action]");
    if (!button) return;
    const address = Number(button.closest(".narrow-row").dataset.address);
    perform(() => api.narrowband([{ address, enabled: button.dataset.narrowAction === "open" }]));
  });

  for (const [id, enabled] of [["narrow-open-selected", true], ["narrow-close-selected", false]]) {
    element(id).addEventListener("click", () => {
      const addresses = selectedNarrow();
      perform(() => api.narrowband(addresses.map((address) => ({ address, enabled }))));
    });
  }
  element("narrow-all-off").addEventListener("click", () => perform(() => api.narrowband([
    { address: 1, enabled: false },
    { address: 2, enabled: false },
  ])));
}

function bindSpecialActions() {
  for (const id of ["special-source", "special-mode", "center-mhz", "frequencies-text"]) {
    element(id).addEventListener("input", () => {
      updateSpecialFields();
      updatePreview();
    });
  }
  element("special-start").addEventListener("click", () => {
    if (specialInputsValid()) perform(() => api.startSpecial(specialRequest()));
  });
  element("special-stop").addEventListener("click", () => perform(() => api.stopSpecial(Number(element("special-source").value))));
  element("special-stop-5").addEventListener("click", () => perform(() => api.stopSpecial(5)));
  element("special-stop-6").addEventListener("click", () => perform(() => api.stopSpecial(6)));
  element("special-attenuation").addEventListener("click", () => {
    if (!specialInputsValid(true)) return;
    const { source, mode, centerMHz, frequenciesText } = specialRequest();
    const db = Number(element("attenuation-db").value);
    perform(() => api.setAttenuation({ source, db, mode, centerMHz, frequenciesText }));
  });
  element("special-pa-status-query").addEventListener("click", () => perform(() => api.querySpecialPAStatus(Number(element("special-source").value))));
}

function bindHeartbeatActions() {
  for (const id of ["heartbeat-auto", "heartbeat-interval", "heartbeat-log"]) {
    element(id).addEventListener("change", () => {
      const interval = element("heartbeat-interval");
      if (!valid(interval)) return;
      perform(() => api.setHeartbeat({
        auto: element("heartbeat-auto").checked,
        intervalSeconds: Number(interval.value),
        logFrames: element("heartbeat-log").checked,
      }));
    });
  }
  element("heartbeat-send").addEventListener("click", () => perform(() => api.sendHeartbeat()));
}

function bindActions() {
  element("connect-button").addEventListener("click", () => {
    const host = element("host").value.trim();
    const port = element("port");
    if (!valid(port)) return;
    perform(() => api.connect(host, Number(port.value)));
  });
  element("disconnect-button").addEventListener("click", () => perform(() => api.disconnect()));
  element("log-clear").addEventListener("click", () => perform(() => api.clearLog()));
  element("log-save").addEventListener("click", () => perform(() => api.saveLog()));
  bindLegacyActions();
  bindNarrowActions();
  bindSpecialActions();
  bindHeartbeatActions();
}

async function start() {
  element("legacy-grid").innerHTML = LEGACY_CARDS.map(legacyCardMarkup).join("");
  element("narrow-list").innerHTML = [1, 2].map(narrowRowMarkup).join("");
  bindActions();
  updateSpecialFields();
  api.onState(renderState);
  try {
    renderState(await api.getState());
    await updatePreview();
  } catch (error) {
    setText("status-message", `后端连接失败：${error instanceof Error ? error.message : String(error)}`);
  }
}

start();
