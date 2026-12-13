import assert from "node:assert/strict";
import test from "node:test";
import { clockSummary, outputClocks, remainingTime } from "../frontend/output-timing.js";

const now = Date.parse("2026-12-13T23:59:30+08:00");
const future = (ms) => new Date(now + ms).toISOString();

test("从控制器截止时间重新计算，跨分钟或重新打开窗口时不会延长倒计时", () => {
  const deadline = "2026-12-14T00:00:30.000000000+08:00";
  assert.equal(remainingTime(deadline, now), "剩余 01:00");
  assert.equal(remainingTime(deadline, now + 17000), "剩余 00:43");
  assert.equal(remainingTime(deadline, now + 59999), "剩余 00:01");
  assert.equal(remainingTime(deadline, now + 60000), "等待关闭应答");
  assert.equal(remainingTime(deadline, now + 60001), "等待关闭应答");
  assert.equal(remainingTime(future(255000), now), "剩余 04:15");
  assert.equal(remainingTime("invalid", now), "");
});

test("同时到期只显示一个倒计时，分别确认的通道按各自时间显示，未确认不计时", () => {
  const state = {
    connection: { phase: "connected" },
    legacy: [
      { address: 1, enabled: true, enableConfirmed: true, autoStopAt: future(10000) },
      { address: 3, enabled: true, enableConfirmed: false, enableResult: "error" },
    ],
    narrow: [
      { address: 1, enabled: true, confirmed: true, autoStopAt: future(10000) },
      { address: 2, enabled: true, pending: true },
    ],
    special: { activeOutputs: [{ source: 6, autoStopAt: future(10000) }] },
  };
  const summary = () => clockSummary(outputClocks(state, now));
  assert.equal(summary(), "剩余 00:10");
  assert.equal(clockSummary(outputClocks(state, now), true), "Signal01、PA1、Signal06 剩余 00:10");
  state.special.activeOutputs[0].autoStopAt = future(3000);
  state.narrow[0].autoStopAt = "";
  assert.equal(summary(), "Signal01 剩余 00:10　PA1 不定时　Signal06 剩余 00:03");
  state.special.pendingStops = [6];
  state.legacy[0].closing = true;
  assert.equal(summary(), "不定时");
  state.connection.phase = "reconnecting";
  assert.equal(summary(), "");
});

test("多路噪声共用一个截止时间时缩短名称，独立时间仍列出通道", () => {
  const state = {
    connection: { phase: "connected" },
    legacy: [1, 2, 3, 4].map((address) => ({ address, enabled: true, enableConfirmed: true, autoStopAt: future(9000) })),
    narrow: [1, 2].map((address) => ({ address, enabled: true, confirmed: true, autoStopAt: future(9200) })),
  };
  assert.equal(clockSummary(outputClocks(state, now)), "噪声调频 剩余 00:09　PA1、PA2 剩余 00:10");
  state.legacy[3].autoStopAt = future(3000);
  assert.equal(clockSummary(outputClocks(state, now)), "Signal01、Signal02、Signal03 剩余 00:09　Signal04 剩余 00:03　PA1、PA2 剩余 00:10");
});

test("应答相差不到一秒，倒计时不会在每次跳秒时交替合并和展开", () => {
  const state = {
    connection: { phase: "connected" },
    legacy: [{ address: 1, enabled: true, enableConfirmed: true, autoStopAt: future(10000) }],
    narrow: [{ address: 2, enabled: true, confirmed: true, autoStopAt: future(10230) }],
  };
  const at = (offset) => clockSummary(outputClocks(state, now + offset));
  assert.equal(at(0), "Signal01 剩余 00:10　PA2 剩余 00:11");
  assert.equal(at(1000), "Signal01 剩余 00:09　PA2 剩余 00:10");
  assert.equal(at(1250), "Signal01 剩余 00:09　PA2 剩余 00:09");
  assert.equal(at(10000), "Signal01 等待关闭应答　PA2 剩余 00:01");
  state.legacy[0].closing = true;
  assert.equal(at(10000), "剩余 00:01");
  state.narrow[0].pending = true;
  assert.equal(at(10230), "");
});
