export const LOG_LEVELS = { TX: "发送", RX: "接收", INFO: "信息", WARN: "警告", ERROR: "错误" };

export function splitLogMessage(text) {
  const raw = /\r?\n[ \t]+((?:[\da-f]{2} )+[\da-f]{2})$/i.exec(text);
  const body = raw ? text.slice(0, raw.index) : text;
  const header = /^ADDR=(0x[\da-f]{2}) (.+)$/i.exec(body);
  const ack = header && /^(.+?) ACK=(0x[\da-f]{2}) (.+)$/i.exec(header[2]);
  return {
    message: ack ? `${ack[1]} · ${ack[3]}` : header?.[2] ?? body,
    address: header?.[1] ?? "",
    ack: ack?.[2] ?? "",
    frame: raw?.[1] ?? "",
  };
}

export function logLine(entry) {
  return `[${entry.time}] ${entry.level} ${entry.message}`;
}

export function frameSearchTerm(query) {
  const hex = query.replace(/\s/g, "");
  return /^(?:[\da-f]{2})+$/i.test(hex) ? hex.match(/../g).join(" ") : query;
}

export function matchesLog(entry, query, showFrames, levels = []) {
  // 接收方向和错误等级可以同时命中同一条设备应答。
  if (levels.length && !levels.includes(entry.level) && !(entry.received && levels.includes("RX"))) return false;
  const term = query.trim().toLowerCase();
  if (!term) return true;
  const parts = splitLogMessage(entry.message);
  const text = parts.frame ? entry.message.slice(0, entry.message.lastIndexOf("\n")) : entry.message;
  const searchable = [entry.time, entry.level, LOG_LEVELS[entry.level], text, parts.message];
  if (entry.received) searchable.push("RX", LOG_LEVELS.RX);
  return searchable.some((value) => value?.toLowerCase().includes(term)) ||
    (showFrames && parts.frame.toLowerCase().includes(frameSearchTerm(term)));
}
