import assert from "node:assert/strict";
import test from "node:test";
import { renderConnectionFields, renderDeviceVersion } from "../frontend/connection-fields.js";

test("查询版本期间锁定，断线或重连清空旧结果", () => {
  const button = {};
  const label = { dataset: {} };
  const connected = { phase: "connected" };
  for (const [state, disabled, text, tone] of [
    [connected, false, "版本未查询", "neutral"],
    [{ ...connected, versionPending: true }, true, "查询中…", "warning"],
    [{ ...connected, deviceVersion: "3.1" }, false, "软件版本 V3.1", "success"],
    [{ ...connected, versionError: "查询超时" }, false, "查询超时", "error"],
    ...["disconnected", "connecting", "reconnecting"].map((phase) =>
      [{ phase, deviceVersion: "3.1", versionPending: true }, true, "版本未查询", "neutral"]),
  ]) {
    renderDeviceVersion(button, label, state);
    assert.equal(button.disabled, disabled);
    assert.equal(label.textContent, text);
    assert.equal(label.dataset.tone, tone);
  }
});

test("未连接时保留输入草稿，锁定后显示实际地址", () => {
  const idle = { phase: "disconnected", host: "host-a", port: 8082 };
  const host = {};
  const port = {};
  renderConnectionFields(host, port, idle);
  assert.equal(host.value, "host-a");
  assert.equal(port.value, "8082");

  for (const phase of ["connecting", "connected", "reconnecting"]) {
    host.value = "host-b";
    port.value = "8888";
    renderConnectionFields(host, port, idle, idle);
    assert.equal(host.value, "host-b");
    assert.equal(port.value, "8888");

    // 后端快照只有阶段变化时也要更新实际地址。
    const locked = { ...idle, phase };
    renderConnectionFields(host, port, locked, idle);
    assert.deepEqual(host, { value: "host-a", disabled: true });
    assert.deepEqual(port, { value: "8082", disabled: true });

    renderConnectionFields(host, port, idle, locked);
    assert.equal(host.disabled, false);
    assert.equal(port.disabled, false);
  }
});
