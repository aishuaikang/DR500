import { sourceName } from "./output-bands.js";

export function attenuationError(source, raw) {
  const att = source <= 4;
  const value = Number(raw);
  if (raw === "") return "请填写衰减值";
  if (att) return /^\d+$/.test(raw) && value <= 10 ? "" : "请输入 0～10 的整数";
  return /^\d+(?:\.\d{1,3})?$/.test(raw) && value >= 10 && value <= 40 ? "" : "10～40 dB，最多三位小数";
}

function referenceDB(source, state, presetDB) {
  if (state.phase === "sent") return state.value;
  return source === 5 ? state.lastSentDB : presetDB;
}

export function attenuationStatus(source, state = {}, presetDB) {
  if (source === 5 || source === 6) {
    const db = referenceDB(source, state, presetDB);
    if (!Number.isFinite(db)) return source === 5 ? "暂无下发记录" : "自动 · 待选频段";
    const label = source === 5 ? "上次下发" : state.phase === "sent" ? "手动下发" : "自动预设";
    return label + " " + db + " dB";
  }
  switch (state.phase) {
    case "reading": return "等待读取应答";
    case "writing": return "等待保存应答";
    case "read": return "已读取 " + state.value + " 档";
    case "saved": return "已保存 " + state.value + " 档";
    case "error": return state.error;
    default: return "未读取";
  }
}

export function createAttenuationPanel(submit) {
  const find = (id) => document.getElementById(id);
  const restore = find("att-restore");
  const notice = find("att-notice");
  let blocked = true;
  let locked = false;
  let endpoint;
  let presetDB;

  function makeRow(source) {
    const att = source <= 4;
    const name = sourceName(source);
    const limits = att ? 'min="0" max="10" step="1"' : 'min="10" max="40" step="0.001"';
    const row = document.createElement("div");
    row.className = "att-row";
    row.dataset.source = source;
    row.innerHTML = `
      <div class="att-label"><label for="att-value-${source}">${name}</label><small id="att-status-${source}" role="status"></small></div>
      <input type="range" ${limits} aria-label="${name} 衰减滑块" aria-describedby="att-status-${source}" />
      <div class="att-field"><input id="att-value-${source}" type="number" ${limits} inputmode="${att ? "numeric" : "decimal"}" placeholder="—" aria-describedby="att-status-${source}" autocomplete="off" /><span>${att ? "档" : "dB"}</span></div>
      <div class="att-actions">
        ${att ? '<button type="button" data-action="read">读取</button>' : ""}
        <button type="button" data-action="write">${att ? "保存" : "下发"}</button>
      </div>`;
    find(att ? "att-pa-rows" : "att-digital-rows").append(row);
    const input = row.querySelector('input[type="number"]');
    const slider = row.querySelector('input[type="range"]');
    const status = row.querySelector("small");
    const write = row.querySelector('[data-action="write"]');
    const read = row.querySelector('[data-action="read"]');
    let state = {};
    let editing = false;
    let sending = false;
    let failure = "";

    function render() {
      const waiting = sending || state.phase === "reading" || state.phase === "writing";
      const invalid = input.validity.badInput ? "请填写有效数值" : input.value && attenuationError(source, input.value);
      const error = failure || invalid;
      const text = error || (sending ? "正在提交" : attenuationStatus(source, state, presetDB));
      if (status.textContent !== text) status.textContent = text;
      status.dataset.phase = error ? "error" : state.phase || "";
      if (!att) {
        // A preview can be below the manual minimum. Never turn it into a write.
        const db = referenceDB(source, state, presetDB);
        const preview = !editing && Number.isFinite(db);
        input.placeholder = preview ? String(db) : source === 6 && !editing ? "自动" : "手动值";
        status.classList.toggle("att-reference", !error && !sending && Number.isFinite(db));
      }
      input.setAttribute("aria-invalid", String(Boolean(invalid)));
      input.disabled = slider.disabled = waiting || locked;
      write.disabled = blocked || waiting || !!invalid || input.value === "";
      if (read) read.disabled = blocked || waiting;
      if (source === 6) restore.disabled = blocked || waiting || state.phase !== "sent";
      const empty = input.value === "" || invalid;
      if (!empty) slider.value = input.value;
      slider.setAttribute("aria-valuetext", empty ? (att ? "未设置" : "未输入手动值") : input.value + (att ? " 档" : " dB"));
      slider.classList.toggle("empty", Boolean(empty));
      slider.style.setProperty("--progress", empty ? "0%" : (Number(slider.value) - Number(slider.min)) / (slider.max - slider.min) * 100 + "%");
    }
    function edit() {
      editing = true;
      failure = "";
      render();
    }
    input.addEventListener("input", edit);
    function useSlider() { input.value = slider.value; edit(); }
    slider.addEventListener("input", useSlider);
    // Clicking the range's initial midpoint does not fire an input event.
    slider.addEventListener("click", () => { if (slider.classList.contains("empty")) useSlider(); });
    async function apply(action) {
      if (blocked || sending) return;
      const command = { source, action };
      if (action === "write") {
        if (attenuationError(source, input.value)) return;
        command.value = Number(input.value);
      }
      sending = true;
      failure = "";
      render();
      try {
        await submit(command);
        editing = false;
        if (action === "auto") input.value = "";
        if (action === "read" && state.phase === "read") input.value = state.value;
      } catch (error) {
        failure = error?.message || String(error);
      } finally {
        sending = false;
        render();
      }
    }
    write.onclick = () => apply("write");
    if (read) read.onclick = () => apply("read");
    if (source === 6) restore.onclick = () => apply("auto");
    return (next, reset) => {
      if (reset) {
        editing = false;
        input.value = failure = "";
      }
      state = next || {};
      if (!editing && !sending && state.phase !== "error") input.value = state.value ?? "";
      render();
    };
  }
  const rows = [1, 2, 3, 4, 5, 6].map(makeRow);
  return (device, outputLocked, remoteOwner, startupDB) => {
    presetDB = startupDB;
    const connection = device.connection;
    const nextEndpoint = connection.host + ":" + connection.port;
    const reset = endpoint !== undefined && endpoint !== nextEndpoint;
    endpoint = nextEndpoint;
    locked = Boolean(outputLocked || remoteOwner);
    const connected = connection.phase === "connected";
    blocked = locked || !connected;
    notice.textContent = !connected ? "设备未连接，可编辑数值，连接后再提交。"
      : remoteOwner ? "远程控制中，请先释放控制权。" : locked ? "输出配置已锁定，待关闭确认后可修改。" : "";
    notice.hidden = !notice.textContent;
    const channels = device.attenuation ?? [];
    rows.forEach((update, index) => update(channels[index], reset));
    const manual = channels[5]?.phase === "sent";
    restore.hidden = !manual;
    const hasPreset = Number.isFinite(presetDB);
    const hint = manual
      ? "Signal06 本次连接沿用手动值。" + (hasPreset ? "恢复自动后，下次启动预设为 " + presetDB + " dB。" : "断开后恢复自动。")
      : hasPreset ? "Signal06 启动时下发预设。手动值仅限本次连接。"
      : "选择波形和 Signal06 频段后，这里会显示启动预设。";
    const mode = find("att-mode");
    if (mode.textContent !== hint) mode.textContent = hint;
  };
}
