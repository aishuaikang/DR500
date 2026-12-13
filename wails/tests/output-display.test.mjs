import assert from "node:assert/strict";
import test from "node:test";
import { outputReadout } from "../frontend/output-display.js";

test("待机只显示设定时间，等待确认、关闭和未知状态不会点亮灯带或沿用倒计时", () => {
  for (const [phase, status] of [
    ["idle", "待机"],
    ["starting", "等待确认"],
    ["stopping", "正在关闭"],
    ["unknown", "状态未确认"],
    ["unrecognised", "状态未确认"],
  ]) {
    const display = outputReadout({ phase, duration: 60, remaining: 42 });
    assert.equal(display.status, status);
    assert.equal(display.clock, phase === "idle" ? "01:00" : "--:--");
    assert.equal(display.percent, "—");
    assert.equal(display.lamps, 0);
  }
});

test("确认输出后按实际持续时间点亮 60 格，倒计时精确到秒", () => {
  for (const [duration, remaining, clock, percent, lamps] of [
    [60, 42, "00:42", "70%", 42],
    [60, 31, "00:31", "52%", 31],
    [10, 8.2, "00:09", "90%", 54],
    [120, 120, "02:00", "100%", 60],
    [120, 61, "01:01", "51%", 31],
    [120, 1, "00:01", "1%", 1],
    [120, 0, "00:00", "0%", 0],
    [10, -1, "00:00", "0%", 0],
    [10, 11, "00:10", "100%", 60],
  ]) {
    const display = outputReadout({ phase: "running", duration, remaining });
    assert.equal(display.status, "输出中");
    assert.deepEqual([display.clock, display.percent, display.lamps], [clock, percent, lamps]);
  }
});

test("未知倒计时与实际归零分开显示，缺少总时长也不虚构百分比", () => {
  for (const remaining of [null, undefined, NaN, Infinity]) {
    const display = outputReadout({ phase: "running", duration: 60, remaining });
    assert.deepEqual([display.clock, display.percent, display.lamps], ["--:--", "—", 0]);
  }
  for (const duration of [0, -1, NaN, null]) {
    assert.equal(outputReadout({ phase: "idle", duration }).clock, "--:--");
    const display = outputReadout({ phase: "running", duration, remaining: 17 });
    assert.deepEqual([display.clock, display.percent, display.lamps], ["00:17", "—", 0]);
  }
});
