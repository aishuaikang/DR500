import * as api from "./api.js";
import { LOG_LEVELS, logLine, splitLogMessage } from "./log-format.js";
import { renderLogBytes, renderLogFields } from "./log-frame.js";

const element = (id) => document.getElementById(id);
const bytes = element("bytes");
const fields = element("fields");
const feedback = element("feedback");
const windowName = "log-detail";
let current;
let table;
let timer;

function showFeedback(text, tone = "error") {
  clearTimeout(timer);
  feedback.hidden = !text;
  feedback.textContent = text;
  feedback.dataset.tone = tone;
  if (tone === "success") timer = setTimeout(() => { feedback.hidden = true; }, 1600);
}

function render(detail) {
  if (!detail?.entry || (current && detail.revision <= current.revision)) return;
  current = detail;
  const { entry } = detail;
  const { message, address, ack, frame } = splitLogMessage(entry.message);
  showFeedback("");
  element("record").hidden = false;
  element("record").dataset.level = entry.level;
  element("level").textContent = LOG_LEVELS[entry.level] ?? entry.level;
  element("time").textContent = entry.time;
  element("meta").textContent = [address && `地址 ${address}`, ack && `应答 ${ack}`].filter(Boolean).join("　");
  element("message").textContent = message;
  element("message").scrollTop = 0;
  bytes.replaceChildren();
  const spans = frame ? renderLogBytes(bytes, frame) : [];
  bytes.scrollTop = 0;
  element("length").textContent = `${spans.length} 字节`;
  element("copy-frame").disabled = !frame;
  const problem = element("parse-error");
  const parsed = detail.fields?.length && !detail.error;
  fields.hidden = element("fields-title").hidden = !parsed;
  problem.hidden = Boolean(parsed);
  problem.textContent = parsed ? "" : `无法解析，已保留原文。${detail.error || "这条记录没有可解析的字段"}`;
  fields.replaceChildren();
  table = parsed ? renderLogFields(fields, detail.fields, spans, true) : undefined;
  fields.scrollTop = 0;
  element("count").textContent = `${detail.fields?.length ?? 0} 项`;
}

bytes.addEventListener("click", ({ target }) => {
  const field = table?.rows.find((row) => row.spans.includes(target));
  if (!field) return;
  table.highlight(field);
  field.item.scrollIntoView({ block: "nearest" });
});
fields.addEventListener("focusin", ({ target }) => {
  const field = table?.rows.find((row) => row.item === target);
  field?.spans[0]?.scrollIntoView({ block: "nearest" });
});

async function copy(frameOnly) {
  if (!current) return;
  const selected = current;
  const text = frameOnly ? splitLogMessage(selected.entry.message).frame : logLine(selected.entry);
  if (!text) return;
  try {
    await api.copyLogText(text);
    if (selected === current) showFeedback(frameOnly ? "已复制报文" : "已复制整条日志", "success");
  } catch (error) {
    if (selected === current) showFeedback(error.message ?? String(error));
  }
}

element("copy-log").addEventListener("click", () => copy(false));
element("copy-frame").addEventListener("click", () => copy(true));
for (const [action, invoke] of Object.entries({
  minimize: api.minimizeWindow, maximize: api.toggleMaximizeWindow, close: api.closeWindow,
})) {
  element(`window-${action}`).addEventListener("click", () => {
    invoke(windowName).catch((error) => showFeedback(error.message ?? String(error)));
  });
}

// A second selection can arrive while the first snapshot is still loading.
api.onLogDetail(render);
try {
  render(await api.getLogDetail());
} catch (error) {
  if (!current) showFeedback(error.message ?? String(error));
}
