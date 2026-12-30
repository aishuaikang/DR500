// The comb editor creates its first dropdown only after a band is selected.
import "./vendor/webawesome/components/select/select.js";
import "./vendor/webawesome/components/option/option.js";
import * as api from "./api.js";
import { createOutputDisplay } from "./output-display.js";
import { narrowStartupHint } from "./output-state.js";
import { createCountdown } from "./output-timing.js";
import { renderConnectionFields, renderDeviceVersion } from "./connection-fields.js";
import { bindFieldChecks, frequencyError, integerError, NOISE_BANDWIDTH_HINT, setFieldError, validateFields } from "./frequency-fields.js";
import { createPointEditor, DEFAULT_BANDWIDTH } from "./point-editor.js";
import { createCombPreview } from "./comb-preview.js";
import { DEFENSE_MODES, DEFENSE_NOISE_PRESETS, aimedNoiseRange } from "./defense-modes.js";
import { buildOutputRequest } from "./output-request.js";
import { activeRun, controlSource, interfaceOutputState, plannedOutputNames } from "./interface-view.js";
import { createPowerAmplifierDisplay } from "./power-amplifiers.js";
import { createAttenuationPanel } from "./attenuation.js";

import { COMB_MODE, NOISE_FM_MODE, SPECIAL_SOURCES, createBands, hasEditableOffset, plannedSignal06Preset, selectedBands, signal06Preset, sourceName, specialBandHint, toggleBand } from "./output-bands.js";

const element = (id) => document.getElementById(id);
const renderPowerAmplifiers = createPowerAmplifierDisplay(element("power-amplifiers"));
const renderAttenuation = createAttenuationPanel(api.configureAttenuation);
const combPreview = createCombPreview(element("comb-preview"));
const editors = new Map(SPECIAL_SOURCES.map((source) => [
  source, createPointEditor(element(`signal0${source}-multi-fields`), source),
]));
const selected = new Map();
const drafts = new Map();
let bands;
let currentState;
let currentInterfaceState;
const pending = { connection: false, start: false, stop: false, window: false };
const exitBlockedMessage = "请先关闭当前输出，待设备确认后再退出";
let selectedWaveform = NOISE_FM_MODE;
let selectedDefenseMode = "";
let manualNoiseDrafts;
let aimedRange;
let aimedError = "";
const display = createOutputDisplay(element("output-display"));
const updateCountdown = createCountdown((clocks) => {
  if (!currentState || !bands) return;
  const { phase } = outputState(currentState, pending);
  const duration = element("duration-seconds");
  const deadlines = clocks.map((clock) => Date.parse(clock.deadline)).filter(Number.isFinite);
  const remaining = deadlines.length ? (Math.max(...deadlines) - Date.now()) / 1000 : null;
  const running = phase === "running";
  const run = activeRun(currentInterfaceState?.run) ? currentInterfaceState.run : undefined;
  const count = running ? clocks.length : run ? plannedOutputNames(run.plan).length : activeBands().length + selectedNarrowChannels().length;
  const waveLabel = run?.plan?.label || defenseMode()?.label || element("waveform-group").querySelector('[aria-pressed="true"]')?.textContent.trim();
  const hasWaveform = running ? clocks.some(({ id }) => !id.startsWith("narrow-status-")) : activeBands().length;
  const mode = run || hasWaveform || !count ? waveLabel : "窄带";
  display({
    phase, mode: mode || "未选波形",
    summary: count ? count + (running ? " 路输出" : " 路已选") : "未选通道",
    duration: run ? run.plan?.durationSeconds : integerError(duration) ? null : Number(duration.value), remaining,
  });
});

function initializeBands(state) {
  bands = createBands(state);
  const center = element("center-frequency-defense");
  center.min = Math.min(...bands.noise.map((band) => band.lowMHz));
  center.max = Math.max(...bands.noise.map((band) => band.highMHz));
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
function outputState(state, activity = {}) {
  return interfaceOutputState(state, currentInterfaceState?.run, activity);
}

function renderInterfaceState(state) {
  if (!state) return;
  const sameInstance = state.instanceId === currentInterfaceState?.instanceId;
  if (sameInstance && Number(state.seq) < Number(currentInterfaceState.seq)) return;
  currentInterfaceState = state;
  if (state.device) renderState(state.device);
  else if (currentState) renderOutputActions();
  const source = element("control-source");
  const run = activeRun(state.run);
  source.hidden = !run && !state.owner && !state.storageError;
  source.textContent = state.storageError || `控制来源：${controlSource(state.run, state.owner)}${run ? " · 实际输出以后台任务为准" : ""}`;
  source.dataset.tone = state.storageError ? "error" : "neutral";
}

function waveform() {
  return defenseMode()?.waveform ?? selectedWaveform;
}

function isNoiseFM() {
  return waveform() === NOISE_FM_MODE;
}

function defenseMode() {
  return DEFENSE_MODES.find(({ id }) => id === selectedDefenseMode);
}

function isFixedNoiseMode() {
  return !!selectedDefenseMode && selectedDefenseMode !== "comb";
}

function renderModeChoices() {
  for (const button of element("waveform-group").children) {
    button.setAttribute("aria-pressed", String(Number(button.value) === selectedWaveform));
  }
  for (const button of element("defense-mode-group").children) {
    button.setAttribute("aria-pressed", String(button.dataset.defenseMode === selectedDefenseMode));
  }
  element("aimed-frequency-settings").hidden = selectedDefenseMode !== "aimed";
}

function restoreManualNoiseDrafts() {
  if (!manualNoiseDrafts) return;
  for (const band of bands.noise) {
    const { draft, enabled } = manualNoiseDrafts.get(band.source);
    Object.assign(drafts.get(band), draft);
    if (enabled) selected.set(band.source, band);
    else selected.delete(band.source);
  }
  manualNoiseDrafts = undefined;
}

function updateDefenseFrequencies() {
  for (const band of bands.noise) {
    const preset = DEFENSE_NOISE_PRESETS.find(({ source }) => source === band.source);
    if (!preset) continue;
    Object.assign(drafts.get(band), { startMHz: String(preset.startMHz), stopMHz: String(preset.stopMHz) });
    selected.set(band.source, band);
  }
  aimedRange = undefined;
  aimedError = "";
  if (selectedDefenseMode !== "aimed") return;
  const center = element("center-frequency-defense");
  try {
    aimedRange = aimedNoiseRange(bands.noise, center.value);
    const band = bands.noise.find(({ source }) => source === aimedRange.source);
    Object.assign(drafts.get(band), { startMHz: String(aimedRange.startMHz), stopMHz: String(aimedRange.stopMHz) });
  } catch (error) {
    aimedError = error.message;
  }
  setFieldError(center, String(center.value ?? "").trim() ? aimedError : "");
  const route = element("aimed-route");
  const shifted = aimedRange && (aimedRange.startMHz !== Number(center.value) - 40);
  route.textContent = aimedRange
    ? `${sourceName(aimedRange.source)}：${aimedRange.startMHz}–${aimedRange.stopMHz} MHz${shifted ? "（已贴合频段边界）" : ""}，其他三路保持固定频段`
    : `输入 ${center.min}–${center.max} MHz 内的整数频点，靠近边界时自动平移频段`;
}

function selectDefenseMode(id) {
  if (!bands || outputState(currentState, pending).locked) return;
  saveBandDraft();
  const next = selectedDefenseMode === id ? "" : id;
  if (isFixedNoiseMode() && (!next || next === "comb")) restoreManualNoiseDrafts();
  if (next && next !== "comb" && !manualNoiseDrafts) {
    manualNoiseDrafts = new Map(bands.noise.map((band) => [band.source, {
      draft: { ...drafts.get(band) }, enabled: selected.get(band.source) === band,
    }]));
  }
  selectedDefenseMode = next;
  selectedWaveform = 0;
  aimedError = "";
  aimedRange = undefined;
  if (isFixedNoiseMode()) updateDefenseFrequencies();
  renderModeChoices();
  renderBandOptions();
  renderFields();
  setError("output-error");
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
    button.append(`${band.lowMHz}–${band.displayHighMHz}`, label);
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
  const fixed = isFixedNoiseMode();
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
    row.classList.toggle("is-fixed", fixed);
    row.dataset.source = String(source);
    row.innerHTML = `
      <label><input type="checkbox" class="noise-select">${sourceName(source)}</label>
      <span class="noise-range">${lowMHz}–${highMHz}</span>`;
    const checkbox = row.querySelector(".noise-select");
    checkbox.checked = selected.get(source) === band;
    checkbox.disabled = fixed;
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
      input.toggleAttribute("readonly", fixed);
      input.toggleAttribute("without-steppers", fixed);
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

function renderBandHint() {
  const mode = waveform();
  const row = currentState?.attenuation?.[5];
  element("band-hint").textContent = isNoiseFM()
    ? isFixedNoiseMode() ? "四路固定频段　·　不可手动修改" : `可多选　·　每段${NOISE_BANDWIDTH_HINT}`
    : mode ? specialBandHint(activeBands()[0], mode, row?.phase === "sent" ? row.value : undefined) : "";
}

function renderFields() {
  const mode = waveform();
  const multi = mode === COMB_MODE;
  const noise = isNoiseFM();
  const active = activeBands();
  const count = active.length;
  renderBandHint();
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
      center.dataset.displayHighMHz = String(band.displayHighMHz);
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
  if (currentState?.attenuation?.some((row) => row.phase === "writing")) return "请等待功放衰减值保存应答";
  if (aimedError) return aimedError;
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
  const remoteOwner = currentInterfaceState?.owner && currentInterfaceState.owner.transport !== "local";
  const run = activeRun(currentInterfaceState?.run) ? currentInterfaceState.run : undefined;
  const preset = run ? plannedSignal06Preset(bands.special, run.plan) : signal06Preset(activeBands()[0], waveform());
  renderAttenuation(currentState, locked || pending.connection, remoteOwner, preset?.startupAttenuationDB);
  button.disabled = phase === "stopping" || (locked ? pending.stop :
    !connected || !!error || selectionBusy() || pending.connection || remoteOwner || !!currentInterfaceState?.storageError);
  if ((!locked || !connected) && element("output-error").textContent === exitBlockedMessage) setError("output-error");
  element("configuration").inert = locked;
  element("lock-notice").hidden = !locked;
  element("tidy-comb").inert = locked;
  element("window-close").title = "收起到托盘，服务继续运行";
  const hint = element("action-hint");
  hint.textContent = locked ? "" : combPreview.message() || (!connected ? "连接设备后可启动输出" : error);
  const narrow = selectedNarrowChannels();
  if (phase === "starting" && activeBands().length) {
    hint.textContent = narrowStartupHint(currentState, narrow);
  }
  if (!locked && remoteOwner) hint.textContent = `控制权由 ${controlSource(null, currentInterfaceState.owner)} 持有`;
  if (currentInterfaceState?.storageError) hint.textContent = currentInterfaceState.storageError;
  hint.dataset.tone = combPreview.message() || aimedError ? "error" : "neutral";
  hint.hidden = !hint.textContent;
  const names = locked && run ? plannedOutputNames(run.plan) : [...activeBands().map(({ source }) => sourceName(source)),
    ...narrow.map((address) => "PA" + address)];
  const selection = element("selection");
  selection.textContent = `${locked ? "任务" : "已选"} ${names.length} 路`;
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
  renderPowerAmplifiers(state);

  const connection = state.connection ?? {};
  const phase = connection.phase ?? "disconnected";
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
  if (previous?.attenuation?.[5]?.value !== state.attenuation?.[5]?.value) renderBandHint();
  renderOutputActions();
  renderOutputStatus(state);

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

function selectedOutputRequest() {
  const [band] = activeBands();
  saveBandDraft();
  return buildOutputRequest({
    defense: selectedDefenseMode, waveform: waveform(), band, draft: band ? drafts.get(band) : undefined,
    durationSeconds: element("duration-seconds").value, narrowChannels: selectedNarrowChannels(),
    noise: isNoiseFM() ? noiseFrequencyEntries() : [], centerMHz: element("center-frequency-defense").value,
    offsetKHz: element("offset-khz").value,
  });
}

async function beginStartup() {
  const request = selectedOutputRequest();
  await api.previewOutput(request);
  const result = await api.startOutput(request);
  if (result?.code && !["OK", "IN_PROGRESS"].includes(result.code)) throw new Error(result.message || result.code);
  renderInterfaceState(await api.getInterfaceState());
}

async function stopSelectedOutput() {
  const result = await api.stopOutput();
  if (result?.code && !["OK", "IN_PROGRESS"].includes(result.code)) throw new Error(result.message || result.code);
  renderInterfaceState(await api.getInterfaceState());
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
  element("narrow-hint").title = "同时选择波形时，由后台等待窄带开启确认后启动所选波形";
  element("window-minimize").addEventListener("click", () => perform(() => api.minimizeWindow("operation"), "connection-error"));
  element("window-maximize").addEventListener("click", () => perform(() => api.toggleMaximizeWindow("operation"), "connection-error"));
  element("window-close").addEventListener("click", () => perform(() => api.closeWindow("operation"), "output-error"));
  api.onExitBlocked((message) => setError("output-error", message));
  api.onInterfaceError((message) => setError("output-error", message));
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
  element("open-maintenance").addEventListener("click", () => perform(api.openMaintenance, "output-error", "window"));
  element("open-interface-settings").addEventListener("click", () => perform(api.openInterfaceSettings, "output-error", "window"));
  element("connection-form").addEventListener("input", () => {
    setError("connection-error");
    renderAddress();
  });

  const group = element("waveform-group");
  group.addEventListener("click", (event) => {
    const button = event.target.closest("wa-button");
    if (!bands || !button || outputState(currentState, pending).locked) return;
    saveBandDraft();
    restoreManualNoiseDrafts();
    const mode = Number(button.value);
    selectedWaveform = mode === selectedWaveform ? 0 : mode;
    selectedDefenseMode = "";
    aimedError = "";
    aimedRange = undefined;
    renderModeChoices();
    renderBandOptions();
    renderFields();
    setError("output-error");
  });
  const defenseGroup = element("defense-mode-group");
  defenseGroup.replaceChildren(...DEFENSE_MODES.map(({ id, label }) => {
    const button = document.createElement("wa-button");
    button.type = "button";
    button.appearance = "outlined";
    button.dataset.defenseMode = id;
    button.setAttribute("aria-pressed", "false");
    button.textContent = label;
    return button;
  }));
  defenseGroup.addEventListener("click", (event) => {
    const button = event.target.closest("[data-defense-mode]");
    if (button) selectDefenseMode(button.dataset.defenseMode);
  });
  bindFieldChecks(element("output-form"));
  element("output-form").addEventListener("input", ({ target }) => {
    setError("output-error");
    if (target.id === "center-frequency-defense" && selectedDefenseMode === "aimed") {
      updateDefenseFrequencies();
      renderNoiseRows();
      renderOutputActions();
    }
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
  api.onInterfaceState(renderInterfaceState);
  try {
    renderState(await api.getState());
    renderInterfaceState(await api.getInterfaceState());
  } catch (error) {
    setError("output-error", `无法读取设备状态：${error instanceof Error ? error.message : String(error)}`);
  }
}

start();
