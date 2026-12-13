export function renderConnectionFields(host, port, connection, previous) {
  const locked = (connection.phase ?? "disconnected") !== "disconnected";
  host.disabled = locked;
  port.disabled = locked;

  // 未连接时保留输入草稿，锁定后显示实际地址。
  if (locked || !previous || previous.host !== connection.host) host.value = connection.host ?? "192.168.100.109";
  if (locked || !previous || previous.port !== connection.port) port.value = String(connection.port ?? 8082);
}

export function renderDeviceVersion(button, label, connection) {
  const connected = connection.phase === "connected";
  const pending = connected && connection.versionPending;
  const error = connected && connection.versionError;
  const version = connected && connection.deviceVersion;
  button.disabled = !connected || Boolean(pending);
  const text = pending ? "查询中…" : error || (version ? `软件版本 V${version}` : "版本未查询");
  if (label.textContent !== text) label.textContent = text;
  label.dataset.tone = pending ? "warning" : error ? "error" : version ? "success" : "neutral";
}
