import * as api from "./api.js";
import { connectionFormValues, connectionSettings, connectionSettingsError, deviceHeaderLabel, interfaceOutputState, mqttPasswordHint, transportView } from "./interface-view.js";

const element = (id) => document.getElementById(id);
const fields = [
  { path: "tcp.enabled", panel: "tcp", type: "checkbox", label: "启用 TCP 接口" },
  { path: "tcp.host", panel: "tcp", label: "上级 IP", placeholder: "192.168.100.10", note: "支持 IPv4、IPv6 或域名。" },
  { path: "tcp.port", panel: "tcp", type: "number", min: 1, max: 65535, label: "上级端口" },
  { path: "tcp.token", panel: "tcp", type: "password", label: "连接口令", note: "至少 16 个字符；已保存时留空保持。", secret: true, wide: true },
  { path: "mqtt.enabled", panel: "mqtt", type: "checkbox", label: "启用 MQTT 接口" },
  { path: "mqtt.host", panel: "mqtt", label: "Broker IP", placeholder: "192.168.100.10", note: "支持 IPv4、IPv6 或域名。" },
  { path: "mqtt.port", panel: "mqtt", type: "number", min: 1, max: 65535, label: "Broker 端口" },
  { path: "mqtt.username", panel: "mqtt", label: "账号", autocomplete: "off" },
  { path: "mqtt.password", panel: "mqtt", type: "password", label: "密码", note: "按 Broker 要求填写，支持无密码连接。", secret: true },
];
let current;
let baseSettings;
let dirty = false;
let saving = false;
let stopping = false;

function setError(error = "") {
  element("settings-error").textContent = error;
  element("settings-error").hidden = !error;
}

function fieldID(path) { return "setting-" + path.replaceAll(".", "-"); }

function valueAt(settings, path) {
  return path.split(".").reduce((value, key) => value?.[key], settings);
}

function createFields() {
  for (const field of fields) {
    const label = document.createElement("label");
    label.className = "settings-field" + (field.type === "checkbox" ? " settings-field--check" : "") + (field.wide ? " settings-field--wide" : "");
    label.htmlFor = fieldID(field.path);
    const title = document.createElement("span");
    title.textContent = field.label;
    const input = document.createElement("input");
    input.id = fieldID(field.path);
    input.name = field.path;
    input.type = field.type || "text";
    input.autocomplete = field.type === "password" ? "new-password" : field.autocomplete || "off";
    input.spellcheck = false;
    if (field.type === "number") {
      input.min = field.min;
      input.max = field.max;
      input.step = "1";
    }
    if (field.placeholder) input.placeholder = field.placeholder;
    if (field.note) {
      const note = document.createElement("small");
      note.textContent = field.note;
      note.id = input.id + "-note";
      input.setAttribute("aria-describedby", note.id);
      label.append(note);
    }
    if (field.type === "checkbox") label.prepend(input, title);
    else label.prepend(title, input);
    document.querySelector(`[data-fields="${field.panel}"]`).append(label);
  }
}

function fillForm(settings) {
  baseSettings = structuredClone(settings);
  const values = connectionFormValues(settings);
  for (const field of fields) {
    const input = element(fieldID(field.path));
    if (field.type === "checkbox") input.checked = !!valueAt(values, field.path);
    else input.value = field.secret ? "" : valueAt(values, field.path) ?? "";
  }
  element(fieldID("tcp.token")).placeholder = settings.tcp.hasToken ? "已保存，留空保持" : "请设置至少 16 个字符";
  updatePasswordHint();
}

function readForm() {
  const values = { tcp: {}, mqtt: {} };
  for (const field of fields) {
    const input = element(fieldID(field.path));
    const value = field.type === "checkbox" ? input.checked : field.secret ? input.value : input.value.trim();
    const parts = field.path.split(".");
    if (parts.length === 1) values[field.path] = value;
    else values[parts[0]][parts[1]] = value;
  }
  return connectionSettings(values);
}

function selectPanel(name, focus = false) {
  if (!["tcp", "mqtt"].includes(name)) name = "tcp";
  for (const tab of document.querySelectorAll("[data-panel]")) {
    const selected = tab.dataset.panel === name;
    tab.setAttribute("aria-selected", String(selected));
    tab.tabIndex = selected ? 0 : -1;
    element("panel-" + tab.dataset.panel).hidden = !selected;
    if (selected && focus) tab.focus();
  }
  try { localStorage.setItem("dr500:connection-settings-panel", name); } catch { /* Preferences are optional. */ }
}

function updatePasswordHint() {
  const values = Object.fromEntries(["host", "port", "username"].map(key=>[key, element(fieldID("mqtt." + key)).value]));
  const hint = mqttPasswordHint(baseSettings, values);
  const password = element(fieldID("mqtt.password"));
  password.placeholder = hint.placeholder;
  element(password.id + "-note").textContent = hint.note;
}

function renderActions() {
  const output = interfaceOutputState(current?.device || {}, current?.run);
  element("settings-form").inert = saving;
  element("save-settings").disabled = !baseSettings || saving || output.locked;
  element("discard-settings").disabled = !baseSettings || saving || !dirty;
  element("stop-output").disabled = !output.locked || output.phase === "stopping" || stopping;
  element("save-settings").textContent = saving ? "正在应用…" : "保存并应用";
  element("settings-note").textContent = output.locked ? "当前有输出或待确认目标，请先关闭后再应用接口配置"
    : dirty ? "有未保存的修改，当前运行配置保持生效" : "配置在保存并应用后生效";
}

function render(state) {
  if (!state) return;
  if (state.instanceId === current?.instanceId && Number(state.seq) < Number(current.seq)) return;
  current = state;
  if (!dirty && state.settings) fillForm(state.settings);
  element("settings-device-id").textContent = deviceHeaderLabel(state.settings?.deviceId);
  for (const name of ["tcp", "mqtt"]) {
    const status = state[name] || {};
    const view = transportView(status);
    const badge = element(`settings-${name}-phase`);
    badge.textContent = view.text;
    badge.dataset.tone = view.tone;
    element(`settings-${name}-address`).textContent = status.address || "—";
    element(`settings-${name}-address`).title = status.address || "";
    element(`settings-${name}-message`).textContent = status.message || "等待配置";
    element(`settings-${name}-message`).title = status.message || "";
  }
  renderActions();
  if (state.storageError) setError(state.storageError);
}

async function perform(action) {
  setError();
  try { await action(); } catch (error) { setError(error?.message || String(error)); }
}

async function saveSettings() {
  if (!baseSettings || saving) return;
  const settings = readForm();
  const error = connectionSettingsError(settings, baseSettings);
  if (error) {
    selectPanel(error.startsWith("MQTT") ? "mqtt" : "tcp");
    setError(error);
    return;
  }
  saving = true;
  renderActions();
  try {
    await api.saveConnectionSettings(settings);
    dirty = false;
    render(await api.getInterfaceState());
  } finally {
    saving = false;
    renderActions();
  }
}

async function start() {
  await customElements.whenDefined("wa-button");
  createFields();
  let panel = "tcp";
  try { panel = localStorage.getItem("dr500:connection-settings-panel") || panel; } catch { /* Default to TCP. */ }
  selectPanel(panel);
  for (const [id, action] of Object.entries({
    "open-maintenance": api.openMaintenance,
    "window-minimize": () => api.minimizeWindow("interface-settings"),
    "window-maximize": () => api.toggleMaximizeWindow("interface-settings"),
    "window-close": () => api.closeWindow("interface-settings"),
    "save-settings": saveSettings,
    "discard-settings": async () => { dirty = false; render(await api.getInterfaceState()); setError(); },
  })) element(id).addEventListener("click", () => perform(action));
  for (const tab of document.querySelectorAll("[data-panel]")) {
    tab.addEventListener("click", () => selectPanel(tab.dataset.panel));
    tab.addEventListener("keydown", (event) => {
      if (!["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown", "Home", "End"].includes(event.key)) return;
      event.preventDefault();
      const tabs = [...document.querySelectorAll("[data-panel]")];
      const currentIndex = tabs.indexOf(tab);
      const index = event.key === "Home" ? 0 : event.key === "End" ? tabs.length - 1 :
        (currentIndex + (["ArrowRight", "ArrowDown"].includes(event.key) ? 1 : -1) + tabs.length) % tabs.length;
      selectPanel(tabs[index].dataset.panel, true);
    });
  }
  // A text field can dispatch change on blur after the save click is handled.
  // Native text, number and checkbox inputs all report edits through input.
  element("settings-form").addEventListener("input", () => {
    dirty = true;
    setError();
    updatePasswordHint();
    renderActions();
  });
  element("settings-form").addEventListener("submit", (event) => { event.preventDefault(); perform(saveSettings); });
  element("stop-output").addEventListener("click", () => perform(async () => {
    if (stopping) return;
    stopping = true;
    renderActions();
    try { await api.stopOutput(); render(await api.getInterfaceState()); }
    finally { stopping = false; renderActions(); }
  }));
  api.onInterfaceState(render);
  api.onInterfaceError(setError);
  api.onExitBlocked(setError);
  await perform(async () => render(await api.getInterfaceState()));
}

start();
