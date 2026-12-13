import assert from "node:assert/strict";
import test from "node:test";
import { logLine, matchesLog, splitLogMessage } from "../frontend/log-format.js";

const reply = {
  time: "12:34:56.789", level: "RX",
  message: "ADDR=0x0A 版本查询 ACK=0x0B 状态未知\n    7E 15 AB FF",
};

const channelError = {
  time: "14:12:50.933", level: "ERROR", received: true,
  message: "ADDR=0xFF 普通信号链路控制 ACK=0x00 Signal01 状态未确认（通道码 03 未定义）\n    7E 15 FF 21 00 03 00 01 03 C4 7F",
};

test("接收筛选同时保留设备警告和错误，选中多个类型不重复计数", () => {
  const warning = { ...channelError, level: "WARN" };
  const localError = { level: "ERROR", message: "连接失败" };
  const entries = [reply, channelError, warning, localError];
  const visible = (...levels) => entries.filter((entry) => matchesLog(entry, "", false, levels));
  assert.deepEqual(visible(), entries);
  assert.deepEqual(visible("RX"), [reply, channelError, warning]);
  assert.deepEqual(visible("ERROR"), [channelError, localError]);
  assert.deepEqual(visible("WARN"), [warning]);
  assert.deepEqual(visible("RX", "ERROR"), entries);
  assert.deepEqual(visible("TX"), []);
  assert.equal(matchesLog(localError, "接收", true), false);
});

test("通道错误可按接收方向和错误等级搜索，复制保留通道结果和原始报文", () => {
  for (const query of ["RX", "rx", "接收", "ERROR", "错误", "Signal01", "通道码 03"]) {
    assert.equal(matchesLog(channelError, query, false, ["RX"]), true, query);
  }
  assert.equal(matchesLog(channelError, "接收", true, ["TX"]), false);
  assert.deepEqual(splitLogMessage(channelError.message), {
    message: "普通信号链路控制 · Signal01 状态未确认（通道码 03 未定义）",
    address: "0xFF", ack: "0x00", frame: "7E 15 FF 21 00 03 00 01 03 C4 7F",
  });
  assert.equal(logLine(channelError), "[14:12:50.933] ERROR " + channelError.message);
});

test("接收日志提取地址和应答码，发送日志保留说明", () => {
  assert.deepEqual(splitLogMessage(reply.message), {
    message: "版本查询 · 状态未知", address: "0x0A", ack: "0x0B", frame: "7E 15 AB FF",
  });
  assert.deepEqual(splitLogMessage("ADDR=0x00 版本查询 · 手动查询\r\n    7E 15 00 FF"), {
    message: "版本查询 · 手动查询", address: "0x00", ack: "", frame: "7E 15 00 FF",
  });
});

test("只拆末尾缩进的多字节报文，正文中的地址、应答码和换行原样保留", () => {
  for (const message of [
    "", "响应 ACK=0x01 未确认", "收到 ADDR=0x00 查询 ACK=0x00 成功",
    "网络错误\n    连接超时", "说明\n7E 15", "说明\n    7E", "说明\n    7E GG",
    "说明\n    7E 15\n后续内容",
  ]) {
    assert.deepEqual(splitLogMessage(message), { message, address: "", ack: "", frame: "" });
  }
  assert.deepEqual(splitLogMessage("连接异常\n请重试\n    7E 15 AB FF"), {
    message: "连接异常\n请重试", address: "", ack: "", frame: "7E 15 AB FF",
  });
});

test("搜索可匹配时间、正文、地址、应答码及中英文类型，不自行过滤心跳", () => {
  for (const query of ["", "56.789", "版本查询", "状态未知", "0x0a", "0x0b"]) {
    assert.equal(matchesLog(reply, query, false), true, query);
  }
  for (const [level, label] of [
    ["TX", "发送"], ["RX", "接收"], ["INFO", "信息"], ["WARN", "警告"], ["ERROR", "错误"],
  ]) {
    const entry = { time: reply.time, level, message: "心跳", heartbeat: true };
    assert.equal(matchesLog(entry, level.toLowerCase(), false), true);
    assert.equal(matchesLog(entry, label, false), true);
    assert.equal(matchesLog(entry, "心跳", false), true);
  }
});

test("报文搜索兼容连续或空格分隔的十六进制，隐藏报文后不再匹配", () => {
  for (const query of ["7e 15 ab ff", "7E15abFF", "15AB"]) {
    assert.equal(matchesLog(reply, query, true), true, query);
    assert.equal(matchesLog(reply, query, false), false, query);
  }
});

test("搜索使用字面量，不把输入当作正则表达式", () => {
  const entry = { time: reply.time, level: "INFO", message: "版本 [V3.1]" };
  assert.equal(matchesLog(entry, "[v3.1]", true), true);
  assert.equal(matchesLog(entry, "[", true), true);
  assert.equal(matchesLog(entry, ".*", true), false);
  assert.equal(matchesLog(entry, "V3x1", true), false);
});

test("单条复制使用 Go 导出原文，保留报文和缩进，不追加换行", () => {
  assert.equal(logLine(reply), "[12:34:56.789] RX ADDR=0x0A 版本查询 ACK=0x0B 状态未知\n    7E 15 AB FF");
});
