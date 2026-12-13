import assert from "node:assert/strict";
import test from "node:test";
import { startConfiguredNoiseFM, waitForLegacyDisableAck, waitForLegacyFrequencyAck } from "../frontend/frequency-ack.js";

function state(revision, first, fourth, phase = "connected") {
  return {
    revision,
    connection: { phase },
    legacy: [
      { address: 1, ...first },
      { address: 4, ...fourth },
    ],
  };
}

test("多选频段全部应答成功后才允许开启", async () => {
  const pending = { frequencyResult: "pending", status: "频段设置：成功" };
  const success = { frequencyResult: "success", status: "功放状态：已更新" };
  let current = state(2, pending, pending);
  const listeners = new Set();
  let subscribed;
  const ready = new Promise((resolve) => { subscribed = resolve; });
  const waiting = waitForLegacyFrequencyAck([1, 4], async () => current, (listener) => {
    listeners.add(listener);
    subscribed();
    return () => listeners.delete(listener);
  }, 1000);
  await ready;
  for (const listener of listeners) listener(state(1, success, success));
  current = state(3, success, pending);
  for (const listener of listeners) listener(current);
  assert.equal(listeners.size, 1);
  current = state(4, success, success);
  for (const listener of listeners) listener(current);
  await waiting;
  assert.equal(listeners.size, 0);
});

test("任一路频段设置失败时阻止开启", async () => {
  const pending = { frequencyResult: "pending" };
  let current = state(2, pending, pending);
  const listeners = new Set();
  let subscribed;
  const ready = new Promise((resolve) => { subscribed = resolve; });
  const waiting = waitForLegacyFrequencyAck([1, 4], async () => current, (listener) => {
    listeners.add(listener);
    subscribed();
    return () => listeners.delete(listener);
  }, 1000);
  await ready;
  current = state(3, { status: "频段设置：命令超时", frequencyResult: "error" }, pending);
  for (const listener of listeners) listener(current);
  await assert.rejects(waiting, /Signal01.*未开启噪声调频/);
  assert.equal(listeners.size, 0);
});

test("旧频段关闭得到应答后才允许开启新频段", async () => {
  const pending = { status: "命令已发送：关闭链路", tone: "warning", enabled: true, enableConfirmed: false };
  let current = state(5, pending, pending);
  const listeners = new Set();
  let subscribed;
  const ready = new Promise((resolve) => { subscribed = resolve; });
  const waiting = waitForLegacyDisableAck([1], async () => current, (listener) => {
    listeners.add(listener);
    subscribed();
    return () => listeners.delete(listener);
  }, 1000);
  await ready;
  current = state(6, { status: "链路控制：成功", tone: "success", enabled: false, enableConfirmed: true }, pending);
  for (const listener of listeners) listener(current);
  await waiting;
  assert.equal(listeners.size, 0);
});

test("旧频段关闭失败时阻止开启新频段", async () => {
  const pending = { status: "命令已发送：关闭链路", tone: "warning", enabled: true, enableConfirmed: false };
  let current = state(5, pending, pending);
  const listeners = new Set();
  let subscribed;
  const ready = new Promise((resolve) => { subscribed = resolve; });
  const waiting = waitForLegacyDisableAck([1], async () => current, (listener) => {
    listeners.add(listener);
    subscribed();
    return () => listeners.delete(listener);
  }, 1000);
  await ready;
  current = state(6, { status: "链路控制：控制失败", enableResult: "error", enabled: true, enableConfirmed: false }, pending);
  for (const listener of listeners) listener(current);
  await assert.rejects(waiting, /关闭失败.*未开启新频段/);
  assert.equal(listeners.size, 0);
});

test("取消等待时立即清理订阅，不再处理后续应答", async () => {
  for (const wait of [waitForLegacyFrequencyAck, waitForLegacyDisableAck]) {
    const controller = new AbortController();
    const listeners = new Set();
    const getState = async () => state(1, { frequencyResult: "pending", enableResult: "pending" }, {});
    const waiting = wait([1], getState, (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    }, 1000, controller.signal);
    await Promise.resolve();
    assert.equal(listeners.size, 1);
    controller.abort();
    assert.equal(listeners.size, 0);
    await assert.rejects(waiting, { name: "AbortError" });
    await assert.rejects(wait([1], getState, () => assert.fail("取消后不应订阅"), 1000, controller.signal),
      { name: "AbortError" });
  }
});

function noiseStartup(t, { multi = false, replace = false } = {}) {
  let now = 0;
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.mock.method(performance, "now", () => now);
  const tick = async (ms) => {
    now += ms;
    t.mock.timers.tick(ms);
    await new Promise(setImmediate);
  };
  const controller = new AbortController();
  const listeners = new Set();
  const calls = [];
  const entries = [{ address: 1, startMHz: 750, stopMHz: 800 }];
  if (multi) entries.push({ address: 4, startMHz: 5600, stopMHz: 5650 });
  let current = state(1, {}, { enabled: replace });
  const update = (address, changes) => {
    current = { ...current, revision: current.revision + 1, legacy: current.legacy.map((card) =>
      card.address === address ? { ...card, ...changes } : card) };
    for (const listener of listeners) listener(current);
  };
  const api = {
    getState: async () => current,
    batchLegacyFrequency: async (bands) => {
      calls.push(["set", now]);
      for (const band of bands) update(band.address, { ...band, frequencyResult: "pending" });
    },
    closePreviousNoiseFM: async (addresses) => {
      calls.push(["close", now, addresses]);
      for (const address of addresses) update(address, { closing: true, enableResult: "pending" });
    },
    startNoiseFM: async (addresses, duration) => calls.push(["start", now, addresses, duration]),
  };
  const task = startConfiguredNoiseFM(entries, 12, api, (listener) => {
    listeners.add(listener);
    return () => listeners.delete(listener);
  }, controller.signal);
  t.after(() => assert.equal(listeners.size, 0));
  return { tick, task, update, calls, controller };
}

test("多路设置分批成功，从最后一次应答算满 500 毫秒，只开启一次", async (t) => {
  const { tick, task, update, calls } = noiseStartup(t, { multi: true });
  await tick(0);
  await tick(200);
  update(1, { frequencyResult: "success" });
  await tick(600);
  update(4, { frequencyResult: "success" });
  await tick(0);
  await tick(499);
  assert.deepEqual(calls, [["set", 0]]);
  await tick(1);
  await task;
  assert.deepEqual(calls, [["set", 0], ["start", 1300, [1, 4], 12]]);
});

for (const closeTime of [200, 650]) {
  test(`旧频段关闭耗时 ${closeTime} 毫秒，等待关闭应答和 500 毫秒两个条件都满足`, async (t) => {
    const { tick, task, update, calls } = noiseStartup(t, { replace: true });
    await tick(0);
    update(1, { frequencyResult: "success" });
    await tick(0);
    await tick(closeTime);
    assert.deepEqual(calls, [["set", 0], ["close", 0, [4]]]);
    update(4, { closing: false, enabled: false, enableConfirmed: true, enableResult: "success" });
    await tick(0);
    await tick(Math.max(0, 500 - closeTime));
    await task;
    assert.deepEqual(calls[2], ["start", Math.max(500, closeTime), [1], 12]);
  });
}

test("等待期间停止，后续不再开启", async (t) => {
  const { tick, task, update, controller, calls } = noiseStartup(t);
  await tick(0);
  update(1, { frequencyResult: "success" });
  await tick(0);
  await tick(499);
  controller.abort();
  await assert.rejects(task, { name: "AbortError" });
  await tick(1000);
  assert.deepEqual(calls, [["set", 0]]);
});

test("等待期间重新设置了同一频段，取消原启动", async (t) => {
  const { tick, task, update, calls } = noiseStartup(t);
  await tick(0);
  update(1, { frequencyResult: "success" });
  await tick(0);
  update(1, { frequencyResult: "pending" });
  update(1, { frequencyResult: "success" });
  const rejected = assert.rejects(task, /通道状态已变化/);
  await tick(500);
  await rejected;
  assert.deepEqual(calls, [["set", 0]]);
});

test("频段设置超时后收到迟到的成功应答也不开启", async (t) => {
  const { tick, task, update, calls } = noiseStartup(t);
  const rejected = assert.rejects(task, /频段设置应答超时/);
  await tick(0);
  await tick(8000);
  await rejected;
  update(1, { frequencyResult: "success" });
  await tick(500);
  assert.deepEqual(calls, [["set", 0]]);
});
