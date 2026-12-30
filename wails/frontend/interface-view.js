import { outputState } from "./output-state.js";

const RUN_PHASES = new Set(["starting", "running", "stopping", "unconfirmed", "recovering", "partial"]);
export const activeRun = (run) => !!run && RUN_PHASES.has(run.phase);

// The generated protocol ID stays unchanged on the wire and in stored settings.
export function deviceHeaderLabel(deviceId) {
  const generated = /^dr500-([0-9a-f]{12})$/i.exec(deviceId);
  return generated ? "设备 · " + generated[1] : deviceId || "接口服务";
}

export function interfaceOutputState(device, run, pending = {}) {
  const current = outputState(device, pending);
  if (!activeRun(run)) return current;
  if (device?.connection?.phase !== "connected") {
    return { locked: true, phase: "unknown", label: "关闭待确认输出" };
  }
  if (["unconfirmed", "recovering", "partial"].includes(run.phase)) {
    return { locked: true, phase: "unknown", label: "重试关闭" };
  }
  if (run.phase === "stopping") return { locked: true, phase: "stopping", label: "正在关闭…" };
  if (run.phase === "starting") return { locked: true, phase: "starting", label: "取消启动" };
  return current.locked ? current : { locked: true, phase: "running", label: "关闭当前输出" };
}

export function transportLabel(value) {
  return ({ tcp: "TCP", mqtt: "MQTT", local: "本地", device: "设备", system: "系统", service: "系统" })[value] || value || "本地";
}

export function controlSource(run, owner) {
  const source = activeRun(run) ? run : owner;
  if (!source) return "本地操作";
  const transport = source.source || source.transport;
  return `${transportLabel(transport)}${source.clientId ? " / " + source.clientId : ""}`;
}

export function plannedOutputNames(plan) {
  if (!plan) return [];
  const targets = plan.targets || {};
  const legacy = targets.legacy || plan.noise?.map((entry) => entry.address) || [];
  const special = targets.special || (plan.special ? [plan.special.source] : []);
  const narrow = targets.narrow || plan.narrowChannels || [];
  return [...new Set([
    ...legacy.map((source) => `Signal${String(source).padStart(2, "0")}`),
    ...special.map((source) => `Signal${String(source).padStart(2, "0")}`),
    ...narrow.map((address) => "PA" + address),
  ])];
}

export function heartbeatView(client, now = Date.now()) {
  const deadline = Date.parse(client?.expiresAt);
  if (!Number.isFinite(deadline)) return { text: "未提供心跳时间", tone: "neutral" };
  const left = Math.ceil((deadline - now) / 1000);
  return left > 0
    ? { text: `有效 · ${left} 秒后超时`, tone: "success" }
    : { text: "心跳超时", tone: "error" };
}

export function timeLabel(value) {
  if (!value) return "未提供";
  const timestamp = Date.parse(value);
  if (!Number.isFinite(timestamp)) return String(value);
  return new Date(timestamp).toLocaleString("zh-CN", { hour12: false });
}

export function runPhaseLabel(phase) {
  return ({ starting: "等待开启确认", running: "输出中", stopping: "等待关闭确认", stopped: "已确认关闭",
    failed: "启动失败", unconfirmed: "状态未确认", recovering: "恢复关闭中", partial: "部分状态未确认" })[phase] || "待机";
}

export function transportView(status = {}) {
  const labels = { disabled: "未启用", connecting: "连接中", listening: "监听中", connected: "正常",
    reconnecting: "重连中", stopped: "已停止", error: "异常" };
  const tone = ["connected", "listening"].includes(status.phase) ? "success"
    : status.phase === "error" ? "error" : ["connecting", "reconnecting"].includes(status.phase) ? "warning" : "neutral";
  return { text: labels[status.phase] || "未启用", tone };
}

export function deviceRows(device = {}) {
  const rows = [];
  for (const card of device.legacy || []) {
    const status = card.closing ? "等待关闭确认" : card.enableResult === "pending" ? "等待开启确认"
      : card.enableResult === "error" ? "状态未确认" : card.enableConfirmed ? card.enabled ? "开启已确认" : "关闭已确认" : "未知";
    rows.push({ name: `Signal${String(card.address).padStart(2, "0")}`, status,
      range: `${card.startMHz}–${card.stopMHz} MHz`, evidence: card.enableConfirmed ? "设备控制应答" : "未确认",
      tone: card.enableResult === "error" ? "error" : card.enableConfirmed ? "success" : "neutral", detail: card.status || "" });
  }
  for (const source of [6, 5]) {
    const special = device.special || {};
    const output = special.activeOutputs?.find((item) => item.source === source);
    const pending = special.pendingStarts?.includes(source);
    const stopping = special.pendingStops?.includes(source);
    const unknown = special.unconfirmed?.includes(source);
    const status = stopping ? "等待关闭确认" : pending ? "等待开启确认" : unknown ? "状态未确认" : output ? "开启已确认" : "未记录当前输出";
    rows.push({ name: `Signal${String(source).padStart(2, "0")}`, status, range: output ? `功放 ${output.powerAmplifier}` : "—",
      evidence: output && !unknown ? "设备控制应答" : "未确认", tone: unknown ? "error" : output ? "success" : "neutral", detail: "" });
  }
  for (const channel of device.narrow || []) {
    const status = channel.closing ? "等待关闭确认" : channel.pending ? "等待开启确认"
      : channel.confirmed ? channel.enabled ? "开启已确认" : "关闭已确认" : "未知";
    rows.push({ name: "窄带 PA" + channel.address, status,
      range: channel.address === 1 ? "100–300 MHz" : "2400–2500 · 5150–5250 · 5720–5860 MHz",
      evidence: channel.confirmed ? "设备控制应答" : "未确认", tone: channel.tone || "neutral", detail: channel.status || "" });
  }
  if (device.connection?.phase !== "connected") {
    return rows.map((row) => ({ ...row, status: "未知（设备未连接）", tone: "neutral", evidence: "历史记录，当前未确认" }));
  }
  return rows;
}

function measuredNumber(value) {
  return typeof value === "number" && Number.isFinite(value) && value >= 0;
}

function powerReading(reading = {}, connected = false) {
  const updated = Number.isFinite(Date.parse(reading.updatedAt));
  const hasValues = [reading.voltageMV, reading.currentMA, reading.electricalPowerW].some(measuredNumber);
  const confirmed = connected && reading.queryState === "confirmed" && updated;
  const history = hasValues && !confirmed;
  let status = confirmed ? "已确认" : hasValues ? "历史 · 未确认" : "未知";
  let tone = confirmed ? "success" : "neutral";
  if (!connected) status = history ? "离线 · 历史" : "离线 · 未知";
  else if (reading.queryState === "pending") {
    status = history ? "待确认 · 历史" : "查询待确认";
    tone = "warning";
  } else if (reading.queryState === "error") {
    status = history ? "错误 · 历史" : "查询错误";
    tone = "error";
  } else if (confirmed && measuredNumber(reading.faultFlags) && reading.faultFlags !== 0) {
    status = "已确认 · 故障";
    tone = "error";
  }
  const enabled = typeof reading.outputEnabled === "boolean"
    ? `${confirmed ? "" : "历史"}${reading.outputEnabled ? "开启" : "关闭"}` : "开关未知";
  const format = (value, divisor = 1) => measuredNumber(value) ? (value / divisor).toFixed(2) : "—";
  return {
    status, tone, history,
    watts: format(reading.electricalPowerW), volts: format(reading.voltageMV, 1000), amps: format(reading.currentMA, 1000),
    updatedAt: updated ? timeLabel(reading.updatedAt) : "未提供", enabled,
    detail: [reading.queryError, reading.faultText].filter(Boolean).join(" · "),
  };
}

export function powerAmplifierRows(device = {}) {
  const connected = device.connection?.phase === "connected";
  return [1, 2, 3, 4].map((address) => ({
    address, name: "物理功放 " + address,
    ...powerReading(device.powerAmplifiers?.find((item) => item.address === address), connected),
  }));
}

export function signalPowerRows(device = {}) {
  const connected = device.connection?.phase === "connected";
  return [1, 2, 3, 4, 5, 6].map((source) => {
    const signal = device.signalPowers?.find((item) => item.source === source);
    const routed = Number.isInteger(signal?.powerAmplifier) && signal.powerAmplifier >= 1 && signal.powerAmplifier <= 4
      && ["fixed", "active", "last-known"].includes(signal.routeState);
    const reading = powerReading(routed ? signal.reading || undefined : undefined, connected);
    const routeState = routed ? signal.routeState : "unknown";
    if (routeState === "last-known") {
      reading.status = "历史路由 · " + reading.status;
      reading.history = true;
      if (reading.tone === "success") reading.tone = "neutral";
    } else if (!routed) {
      reading.status = "路由未知";
      reading.detail = "尚无已确认的功放路由";
    }
    return { ...reading, source, name: `Signal${String(source).padStart(2, "0")}`,
      powerAmplifier: routed ? signal.powerAmplifier : null, routeState };
  });
}

export function filteredLogs(logs, { source = "", search = "", errors = false } = {}) {
  const needle = search.trim().toLocaleLowerCase();
  return logs.filter((entry) => (!source || entry.source === source || (source === "system" && entry.source === "service")) &&
    (!errors || ["WARN", "ERROR"].includes(entry.level)) &&
    (!needle || [entry.time, entry.source, entry.clientId, entry.requestId, entry.runId,
      entry.meaning, entry.payload].join(" ").toLocaleLowerCase().includes(needle)));
}

function connectionHost(value) {
  const host = String(value || "").trim();
  return host.startsWith("[") && host.endsWith("]") ? host.slice(1, -1) : host;
}

export function connectionFormValues(settings = {}) {
  let host = "", port = 1883;
  try {
    const url = new URL(settings.mqtt?.brokerUrl);
    if (["mqtt:", "mqtts:"].includes(url.protocol)) {
      host = connectionHost(url.hostname);
      port = Number(url.port || (url.protocol === "mqtts:" ? 8883 : 1883));
    }
  } catch { /* The service validates persisted endpoints; leave an invalid one empty. */ }
  return {
    tcp: { enabled: !!settings.tcp?.enabled, host: connectionHost(settings.tcp?.host), port: settings.tcp?.port || 9000, token: "" },
    mqtt: { enabled: !!settings.mqtt?.enabled, host, port, username: settings.mqtt?.username || "", password: "" },
  };
}

// Submit only visible connection fields. Saved secrets and internal options never enter the form.
export function connectionSettings(values) {
  return {
    tcp: { enabled: !!values.tcp.enabled, host: connectionHost(values.tcp.host), port: Number(values.tcp.port), token: String(values.tcp.token || "") },
    mqtt: { enabled: !!values.mqtt.enabled, host: connectionHost(values.mqtt.host), port: Number(values.mqtt.port),
      username: String(values.mqtt.username || "").trim(), password: String(values.mqtt.password || "") },
  };
}

export function mqttCredentialsChanged(base, values) {
  const saved = connectionFormValues(base).mqtt;
  return connectionHost(values.host).toLowerCase() !== saved.host.toLowerCase() || Number(values.port) !== saved.port
    || String(values.username || "").trim() !== saved.username.trim();
}

export function mqttPasswordHint(base, values) {
  if (!base?.mqtt?.hasPassword) return { placeholder: "无密码时可留空", note: "按 Broker 要求填写，支持无密码连接。" };
  if (mqttCredentialsChanged(base, values)) return { placeholder: "填写新连接的密码（可留空）", note: "地址、端口或账号已变更，留空将不使用原密码。" };
  return { placeholder: "已保存，留空保持", note: "留空保持当前连接已保存的密码。" };
}

function validConnectionHost(host) {
  if (!host || /[\s/\\?#@]/.test(host)) return false;
  try {
    const url = new URL("http://" + (host.includes(":") ? "[" + host + "]" : host));
    return !!url.hostname && !url.port && !url.username && !url.password && url.pathname === "/";
  } catch { return false; }
}

export function connectionSettingsError(settings, base = {}) {
  for (const [name, entry] of [["TCP", settings.tcp], ["MQTT", settings.mqtt]]) {
    if (entry.enabled && !entry.host) return `${name} 请填写${name === "TCP" ? "上级" : " Broker"} IP`;
    if (entry.host && !validConnectionHost(entry.host)) return `${name} IP 只填写 IPv4、IPv6 或域名，不带协议、端口或路径`;
    if (!Number.isInteger(entry.port) || entry.port < 1 || entry.port > 65535) return `${name} 端口需为 1–65535 的整数`;
  }
  if (settings.tcp.enabled && !settings.tcp.token && !base.tcp?.hasToken) return "TCP 请设置连接口令，至少 16 个字符";
  if (settings.tcp.token && settings.tcp.token.length < 16) return "TCP 连接口令至少需要 16 个字符";
  return "";
}
