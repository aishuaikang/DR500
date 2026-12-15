// The comb editor creates its first dropdown only after a band is selected.
import "./vendor/webawesome/components/select/select.js";
import "./vendor/webawesome/components/option/option.js";
import * as api from "./api.js";
import { createOutputDisplay } from "./output-display.js";
import { narrowStartupHint, outputState, stopTargets } from "./output-state.js";
import { createCountdown } from "./output-timing.js";
import { renderConnectionFields, renderDeviceVersion } from "./connection-fields.js";
import { bindFieldChecks, frequencyError, integerError, NOISE_BANDWIDTH_HINT, setFieldError, validateFields } from "./frequency-fields.js";
import { createPointEditor, DEFAULT_BANDWIDTH } from "./point-editor.js";
import { createCombPreview } from "./comb-preview.js";
import { NARROW_SETTLE_MS, startConfiguredOutput } from "./frequency-ack.js";

import { COMB_MODE, NOISE_FM_MODE, SPECIAL_SOURCES, createBands, hasEditableOffset, selectedBands, sourceName, specialBandHint, specialRequest, toggleBand } from "./output-bands.js";

const element = (id) => document.getElementById(id);
const combPreview = createCombPreview(element("comb-preview"));
const editors = new Map(SPECIAL_SOURCES.map((source) => [
  source, createPointEditor(element(`signal0${source}-multi-fields`), source),
]));
const selected = new Map();
const drafts = new Map();
let bands;
let currentState;
const pending = { connection: false, start: false, stop: false, window: false };
const exitBlockedMessage = "请先关闭当前输出，待设备确认后再退出";
let startup;
const ackSubscribers = new Set();
let selectedWaveform = NOISE_FM_MODE;
const display = createOutputDisplay(element("output-display"));
const updateCountdown = createCountdown((clocks) => {
  if (!currentState || !bands) return;
  const { phase } = outputState(currentState, pending);
  const duration = element("duration-seconds");
  const deadlines = clocks.map((clock) => Date.parse(clock.deadline)).filter(Number.isFinite);
  const remaining = deadlines.length ? (Math.max(...deadlines) - Date.now()) / 1000 : null;
  const running = phase === "running";
  const count = running ? clocks.length : activeBands().length + selectedNarrowChannels().length;
  const waveLabel = element("waveform-group").querySelector('[aria-pressed="true"]')?.textContent.trim();
  const hasWaveform = running ? clocks.some(({ id }) => !id.startsWith("narrow-status-")) : activeBands().length;
  const mode = hasWaveform || !count ? waveLabel : "窄带";
  display({
    phase, mode: mode || "未选波形",
    summary: count ? count + (running ? " 路输出" : " 路已选") : "未选通道",
    duration: integerError(duration) ? null : Number(duration.value), remaining,
  });
});

function initializeBands(state) {
  bands = createBands(state);
  for (const band of bands.special) {
    const centerMHz = String(band.defaultMHz);
    drafts.set(band, { centerMHz, points: [{ frequencyMHz: centerMHz, bandwidth: DEFAULT_BANDWIDTH }] });
  }
  for (const band of bands.noise) {
    drafts.set(band, { startMHz: String(band.startMHz), stopMHz: String(band.stopMHz) });
  }
  renderBandOptions();
  renderFields();
}
function subscribeAck(subscriber) {
  ackSubscribers.add(subscriber);
  return () => ackSubscribers.delete(subscriber);
}

function waveform() {
  return selectedWaveform;
}

function isNoiseFM() {
  return waveform() === NOISE_FM_MODE;
}

function activeBands() {
  return selectedBands(bands, selected, waveform());
}

function renderBandOptions() {
  const noise = isNoiseFM();
  const options = !waveform() || noise ? [] : bands.special;
  element("no-waveform").hidden = !!waveform();
  const group = element("band-group");
  group.hidden = !options.length;

  group.replaceChildren(...options.map((band) => {
    const button = document.createElement("wa-button");
    button.className = "band-source-choice";
    button.type = "button";
    button.appearance = "outlined";
    button.setAttribute("aria-pressed", String(selected.get(band.source) === band));
    const label = document.createElement("small");
    label.textContent = sourceName(band.source);
    button.append(`${band.lowMHz}–${band.highMHz}`, label);
    button.addEventListener("click", () => {
      saveBandDraft();
      toggleBand(selected, band);
      for (const [index, option] of options.entries()) {
        group.children[index].setAttribute("aria-pressed", String(selected.get(option.source) === option));
      }
      renderFields();
      setError("output-error");
    });
    return button;
  }));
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
  for (const band of bands.noise) {
    const { source } = band;
    const row = element("noise-frequency-list").querySelector(`[data-source="${source}"]`);
    if (!row) continue;
    const draft = drafts.get(band);
    draft.startMHz = row.querySelector(".noise-start").value;
    draft.stopMHz = row.querySelector(".noise-stop").value;
  }
  for (const source of SPECIAL_SOURCES) {
    const band = selected.get(source);
    if (!band || element(`signal0${source}-settings`).hidden) continue;
    const draft = drafts.get(band);
    const center = element(`center-frequency-${source}`);
    if (center.hidden) Object.assign(draft, editors.get(source).read());
    else draft.centerMHz = center.value;
  }
}

function renderNoiseRows() {
  const container = element("noise-frequency-list");
  container.hidden = !isNoiseFM();
  container.replaceChildren();
  if (container.hidden) return;
  const header = document.createElement("div");
  header.className = "noise-head";
  header.setAttribute("aria-hidden", "true");
  header.innerHTML = "<span>信号源</span><span>频段 (MHz)</span><span>起始频率 (MHz)</span><span>截止频率 (MHz)</span><span>带宽 (MHz)</span>";
  container.append(header);
  for (const band of bands.noise) {
    const { source, lowMHz, highMHz } = band;
    const draft = drafts.get(band);
    const row = document.createElement("section");
    row.className = "noise-frequency-row";
    row.dataset.source = String(source);
    row.innerHTML = `
      <label><input type="checkbox" class="noise-select">${sourceName(source)}</label>
      <span class="noise-range">${lowMHz}–${highMHz}</span>`;
    const checkbox = row.querySelector(".noise-select");
    checkbox.checked = selected.get(source) === band;
    const inputs = [];
    for (const [className, label, value] of [
      ["noise-start", "起始频率", draft.startMHz],
      ["noise-stop", "截止频率", draft.stopMHz],
    ]) {
      const input = document.createElement("wa-number-input");
      input.className = `frequency-input ${className}`;
      input.size = "s";
      input.label = `${sourceName(source)} ${label}（MHz）`;
      input.min = lowMHz;
      input.max = highMHz;
      input.required = true;
      input.value = value;
      row.append(input);
      inputs.push(input);
    }
    const width = document.createElement("span");
    width.className = "noise-width";
    row.append(width);
    const refreshWidth = () => {
      const delta = Number(inputs[1].value) - Number(inputs[0].value);
      width.textContent = inputs.some((field) => integerError(field)) || delta < 0 ? "—" : String(delta);
    };
    const refreshSelection = () => {
      row.classList.toggle("is-selected", checkbox.checked);
      for (const input of inputs) {
        input.disabled = !checkbox.checked;
        setFieldError(input, checkbox.checked ? frequencyError(input) : "");
      }
      refreshWidth();
    };
    row.addEventListener("input", refreshWidth);
    row.addEventListener("click", (event) => {
      if (!event.target.closest("label,wa-number-input")) checkbox.click();
    });
    checkbox.addEventListener("change", () => {
      if (checkbox.checked) selected.set(source, band);
      else selected.delete(source);
      refreshSelection();
      setError("output-error");
      renderOutputActions();
    });
    refreshSelection();
    container.append(row);
  }
}

function renderFields() {
  const mode = waveform();
  const multi = mode === COMB_MODE;
  const noise = isNoiseFM();
  const active = activeBands();
  const count = active.length;
  element("band-hint").textContent = noise
    ? `可多选　·　每段${NOISE_BANDWIDTH_HINT}`
    : mode ? specialBandHint(active[0], mode) : "";
  const settings = element("frequency-settings");
  settings.hidden = noise || !count;
  settings.classList.toggle("setting-group--comb", multi);
  for (const source of SPECIAL_SOURCES) {
    const band = selected.get(source);
    const id = `signal0${source}`;
    element(`${id}-settings`).hidden = !mode || noise || !band;
    if (!mode || noise || !band) continue;
    const draft = drafts.get(band);
    const center = element(`center-frequency-${source}`);
    center.hidden = multi;
    element(`${id}-multi-fields`).hidden = !multi;
    if (multi) {
      const editor = editors.get(source);
      editor.configure({ ...band, name: sourceName(source) });
      editor.render(draft);
    } else {
      center.min = band.lowMHz;
      center.max = band.highMHz;
      center.value = draft.centerMHz;
      setFieldError(center, frequencyError(center));
    }
  }
  const duration = element("duration-seconds");
  setFieldError(duration, integerError(duration));
  const offset = element("offset-khz");
  offset.hidden = !count || !hasEditableOffset(mode);
  setFieldError(offset, offset.hidden ? "" : integerError(offset));
  renderNoiseRows();
  updateCombPreview();
  renderOutputActions();
}

function updateCombPreview() {
  const groups = waveform() === COMB_MODE ? activeBands().map(({ source }) => editors.get(source).spectrum(source)) : [];
  combPreview.render(groups);
}

function activeInputs() {
  return [...element("output-form").querySelectorAll(".frequency-input")]
    .filter((input) => !input.disabled && !input.closest("[hidden]"));
}

function selectionError() {
  if (!bands || (!selectedNarrowChannels().length && !activeBands().length)) {
    return "请勾选窄带通道，或选择波形和频段";
  }
  return combPreview.message();
}

function renderOutputActions() {
  if (!currentState || !bands) return;
  const { locked, phase, label } = outputState(currentState, pending);
  const connected = currentState.connection.phase === "connected";
  const error = selectionError();
  const button = element("start-output");
  const action = locked ? "stop" : "start";
  if (button.dataset.action !== action) {
    button.dataset.action = action;
    button.querySelector("wa-icon").src = `./assets/icons/${locked ? "square" : "play"}.svg`;
  }
  button.querySelector("span").textContent = label;
  button.disabled = !connected || phase === "stopping" || (!locked && (!!error || selectionBusy() || pending.connection));
  if ((!locked || !connected) && element("output-error").textContent === exitBlockedMessage) setError("output-error");
  element("configuration").inert = locked;
  element("lock-notice").hidden = !locked;
  element("tidy-comb").inert = locked;
  element("window-close").classList.toggle("is-locked", locked);
  element("window-close").title = locked ? "请先关闭当前输出再退出" : "关闭窗口";
  const hint = element("action-hint");
  hint.textContent = locked ? "" : combPreview.message() || (!connected ? "连接设备后可启动输出" : error);
  const narrow = selectedNarrowChannels();
  if (phase === "starting" && activeBands().length) {
    hint.textContent = narrowStartupHint(currentState, narrow);
  }
  hint.dataset.tone = combPreview.message() ? "error" : "neutral";
  hint.hidden = !hint.textContent;
  const names = [...activeBands().map(({ source }) => sourceName(source)),
    ...narrow.map((address) => "PA" + address)];
  const selection = element("selection");
  selection.textContent = `已选 ${names.length} 路`;
  for (const name of names) {
    const chip = document.createElement("span");
    chip.textContent = name;
    selection.append(chip);
  }
  updateCountdown(currentState);
}

function selectionBusy() {
  return currentState.legacy.some((card) => card.frequencyResult === "pending" &&
    isNoiseFM() && selected.has(card.address));
}

function renderOutputStatus(state) {
  const { phase } = outputState(state, pending);
  const errors = state.legacy.filter((card) => card.enableResult === "error")
    .map((card) => sourceName(card.address) + " " + (card.enableError || card.status));
  if (state.special.tone === "error") errors.push(state.special.status);
  for (const ch of state.narrow) if (ch.tone === "error") errors.push(`PA${ch.address} ${ch.status}`);
  const status = element("output-status");
  const recovery = state.connection.phase === "connected" ? "输出状态未确认，请关闭当前输出" : "连接中断，重连后请关闭当前输出";
  const interrupted = phase === "unknown" && state.connection.phase !== "connected";
  status.textContent = interrupted ? recovery : operatorText(errors.join(" · ") || (phase === "unknown" ? recovery : ""));
  status.hidden = !status.textContent;
  status.title = status.textContent;
}

function renderAddress() {
  const host = element("host").value.trim() || "未填 IP";
  const port = element("port").value || "未填端口";
  const address = element("device-address");
  address.textContent = `${host} : ${port}`;
  address.title = address.textContent;
}

function renderState(state) {
  if (!state || typeof state !== "object") return;
  if (currentState && Number(state.revision) < Number(currentState.revision)) return;
  const previous = currentState;
  currentState = state;

  const connection = state.connection ?? {};
  const phase = connection.phase ?? "disconnected";
  if (phase !== "connected") startup?.controller.abort();
  const labels = { disconnected: "未连接", connecting: "连接中", reconnecting: "正在重连", connected: "TCP 已连接" };
  const status = element("connection-status");
  status.textContent = labels[phase] ?? "未连接";
  status.dataset.tone = phase === "connected" ? "success" : phase === "disconnected" ? "neutral" : "warning";
  element("device-status").textContent = phase === "reconnecting" ? "连接中断，正在重试" :
    phase === "connecting" ? "正在连接设备" :
    phase === "connected" ? operatorText(String(connection.deviceStatus ?? "等待设备应答").replace(/^●\s*/, "")) : "设备状态未知";
  const { locked } = outputState(state, pending);
  const disconnected = phase === "disconnected";
  element("connect-button").hidden = !disconnected;
  element("connect-button").disabled = locked || pending.connection;
  element("panel-connect").hidden = !disconnected;
  element("panel-connect").disabled = locked || pending.connection;
  element("disconnect-button").hidden = disconnected;
  element("disconnect-button").disabled = disconnected || locked || pending.connection;
  element("disconnect-button").textContent = phase === "reconnecting" ? "停止重连" : phase === "connecting" ? "取消连接" : "断开设备";
  element("open-logs").disabled = pending.window;
  renderConnectionFields(element("host"), element("port"), connection, previous?.connection);
  renderAddress();
  if (locked) element("host").disabled = element("port").disabled = true;
  renderDeviceVersion(element("version-query"), element("version-status"), connection);
  if (locked) element("version-query").disabled = true;

  if (!bands) initializeBands(state);
  renderOutputActions();
  renderOutputStatus(state);

  for (const subscriber of ackSubscribers) subscriber(state);
}

function selectedNarrowChannels() {
  return [...document.querySelectorAll(".narrow-channel")]
    .filter((channel) => channel.checked)
    .map((channel) => Number(channel.value));
}

function noiseFrequencyEntries() {
  return [...element("noise-frequency-list").querySelectorAll(".noise-frequency-row.is-selected")].map((row) => ({
    address: Number(row.dataset.source),
    startMHz: Number(row.querySelector(".noise-start").value),
    stopMHz: Number(row.querySelector(".noise-stop").value),
  }));
}

async function startSelectedOutput(signal) {
  // Snapshot the whole selection before waiting for any device responses.
  const narrow = selectedNarrowChannels();
  const durationSeconds = Number(element("duration-seconds").value);
  const [band] = activeBands();
  const request = { narrow, durationSeconds, clearNarrow: currentState.narrow.some((channel) => channel.enabled) };
  if (band && isNoiseFM()) {
    request.noise = noiseFrequencyEntries();
  } else if (band) {
    saveBandDraft();
    request.special = specialRequest(waveform(), band, drafts.get(band), durationSeconds, element("offset-khz").value);
  }
  await startConfiguredOutput(request, api, subscribeAck, signal);
}

async function guardedStartup(signal) {
  await api.beginOutputStartup();
  try {
    signal.throwIfAborted();
    await startSelectedOutput(signal);
  } finally {
    await api.endOutputStartup();
    renderState(await api.getState());
  }
}

async function beginStartup() {
  const controller = new AbortController();
  const task = guardedStartup(controller.signal);
  startup = { controller, task };
  try {
    await task;
  } catch (error) {
    if (!controller.signal.aborted) throw error;
  } finally {
    startup = undefined;
  }
}

async function stopSelectedOutput() {
  if (startup) {
    const { controller, task } = startup;
    controller.abort();
    // Wait for any in-flight write before taking the snapshot of stop targets.
    await Promise.allSettled([task]);
  }
  const targets = stopTargets(await api.getState());
  const stops = [];
  if (targets.narrow) stops.push(api.stopOutputNarrowband());
  if (targets.noise.length) stops.push(api.batchLegacyEnable(targets.noise, false));
  for (const source of targets.special) stops.push(api.stopSpecial(source));
  const errors = (await Promise.allSettled(stops)).filter((r) => r.status === "rejected");
  if (errors.length) throw new Error(errors.map(({ reason }) => reason?.message ?? String(reason)).join("；"));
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
    if (errorId === "connection-error") element("connection-panel").showPopover();
  } finally {
    if (activity) {
      pending[activity] = false;
      if (currentState) renderState(currentState);
    }
  }
}

function bindEvents() {
  element("narrow-hint").title = `同时选择波形时，窄带开启确认后等待 ${NARROW_SETTLE_MS} 毫秒再启动波形流程`;
  element("window-minimize").addEventListener("click", () => perform(() => api.minimizeWindow("operation"), "connection-error"));
  element("window-maximize").addEventListener("click", () => perform(() => api.toggleMaximizeWindow("operation"), "connection-error"));
  element("window-close").addEventListener("click", () => {
    if (outputState(currentState ?? {}, pending).locked) {
      setError("output-error", exitBlockedMessage);
    } else {
      perform(() => api.closeWindow("operation"), "output-error");
    }
  });
  api.onExitBlocked((message) => setError("output-error", message));
  element("connect-button").addEventListener("click", () => element("connection-form").requestSubmit());
  element("connection-form").addEventListener("submit", (event) => {
    event.preventDefault();
    if (!currentState || currentState.connection.phase !== "disconnected" || outputState(currentState, pending).locked) return;
    const hostInput = element("host");
    const host = String(hostInput.value ?? "").trim();
    const port = element("port");
    if (!host || integerError(port)) {
      element("connection-panel").showPopover();
      setError("connection-error", !host ? "请输入设备 IP" : "端口需为 1–65535 的整数");
      (host ? port : hostInput).focus();
      return;
    }
    perform(async () => {
      await api.connect(host, Number(port.value));
      element("connection-panel").hidePopover();
    }, "connection-error", "connection");
  });
  element("disconnect-button").addEventListener("click", () => perform(() => api.disconnect(), "connection-error", "connection"));
  element("version-query").addEventListener("click", () => perform(api.queryDeviceVersion, "connection-error"));
  element("open-logs").addEventListener("click", () => perform(api.openLogs, "connection-error", "window"));
  element("connection-form").addEventListener("input", () => {
    setError("connection-error");
    renderAddress();
  });

  const group = element("waveform-group");
  group.addEventListener("click", (event) => {
    const button = event.target.closest("wa-button");
    if (!bands || !button) return;
    saveBandDraft();
    const mode = Number(button.value);
    selectedWaveform = mode === selectedWaveform ? 0 : mode;
    for (const option of group.children) option.setAttribute("aria-pressed", String(Number(option.value) === selectedWaveform));
    renderBandOptions();
    renderFields();
    setError("output-error");
  });
  bindFieldChecks(element("output-form"));
  element("output-form").addEventListener("input", ({ target }) => {
    setError("output-error");
    if (target.id === "duration-seconds") updateCountdown(currentState);
    if (target.closest(".point-editor")) {
      updateCombPreview();
      renderOutputActions();
    }
  });
  for (const channel of document.querySelectorAll(".narrow-channel")) {
    channel.addEventListener("change", () => {
      setError("output-error");
      renderOutputActions();
    });
  }
  element("output-form").addEventListener("submit", (event) => {
    event.preventDefault();
    if (!currentState || outputState(currentState, pending).locked || selectionBusy() || pending.connection) return;
    if (currentState?.connection?.phase !== "connected") {
      setError("output-error", "请先连接设备");
      return;
    }
    const error = selectionError();
    if (error) {
      setError("output-error", error);
      return;
    }
    if (!validateFields(activeInputs())) return;
    updateCombPreview();
    if (!combPreview.validate()) {
      renderOutputActions();
      return;
    }
    perform(beginStartup, "output-error", "start");
  });
  element("start-output").addEventListener("click", () => {
    if (!currentState || element("start-output").disabled) return;
    if (outputState(currentState, pending).locked) perform(stopSelectedOutput, "output-error", "stop");
    else element("output-form").requestSubmit();
  });
}

async function start() {
  await Promise.all(["wa-button", "wa-input", "wa-number-input", "wa-select", "wa-option", "wa-dialog"]
    .map((name) => customElements.whenDefined(name)));
  bindEvents();
  api.onState(renderState);
  try {
    renderState(await api.getState());
  } catch (error) {
    setError("output-error", `无法读取设备状态：${error instanceof Error ? error.message : String(error)}`);
  }
}

start();
