import * as api from "./api.js";
import { createLogView } from "./log-view.js";

const feedback = document.querySelector(".log-feedback");
const status = document.getElementById("connection-status");
const renderLogs = createLogView(document.querySelector(".log-content"), perform);
let revision = -1;

async function perform(action) {
  feedback.hidden = true;
  try {
    const path = await action();
    if (action === api.saveLog && path) {
      feedback.textContent = "日志已保存：" + path;
      feedback.dataset.tone = "success";
      feedback.hidden = false;
    }
  } catch (error) {
    feedback.textContent = error instanceof Error ? error.message : String(error);
    feedback.dataset.tone = "error";
    feedback.hidden = false;
  }
}

function renderState(state) {
  if (!state || state.revision < revision) return;
  revision = state.revision;
  const phase = state.connection?.phase;
  const labels = { connected: "TCP 已连接", connecting: "连接中", reconnecting: "正在重连" };
  status.textContent = labels[phase] ?? "未连接";
  status.dataset.tone = phase === "connected" ? "success" : labels[phase] ? "warning" : "neutral";
  renderLogs(state);
}

document.getElementById("window-close").addEventListener("click", () => perform(() => api.closeWindow("logs")));
await Promise.all(["wa-button", "wa-checkbox", "wa-input"].map((name) => customElements.whenDefined(name)));
api.onState(renderState);
await perform(async () => renderState(await api.getState()));
