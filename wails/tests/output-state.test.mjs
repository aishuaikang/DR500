import assert from "node:assert/strict";
import test from "node:test";
import { narrowStartupHint, outputState, stopTargets } from "../frontend/output-state.js";
import { outputClocks } from "../frontend/output-timing.js";

function snapshot(changes = {}) {
  return { connection: { phase: "connected" }, legacy: [], narrow: [], special: {}, ...changes };
}

const active = { address: 2, enabled: true, enableConfirmed: true };
const starting = { address: 3, enabled: true, enableResult: "pending" };
const failed = { address: 3, enabled: true, enableResult: "error" };

test("按下启动立即锁定，取消启动优先于启动中的快照", () => {
  const state = snapshot();
  assert.deepEqual(outputState(state), { locked: false, phase: "idle", label: "启动输出" });
  assert.deepEqual(outputState(state, { start: true }), { locked: true, phase: "starting", label: "取消启动" });
  assert.deepEqual(outputState(state, { start: true, stop: true }), { locked: true, phase: "stopping", label: "正在关闭…" });
  assert.equal(outputState(snapshot({ outputLocked: true })).locked, true);
});

test("所有开启应答到齐才显示输出中，部分失败保留关闭入口", () => {
  const state = snapshot({ legacy: [active, starting] });
  assert.equal(outputState(state).phase, "starting");
  state.legacy = [active];
  assert.deepEqual(outputState(state), { locked: true, phase: "running", label: "关闭当前输出" });
  state.narrow = [{ enabled: true, pending: true }];
  assert.equal(outputState(state).phase, "starting");
  state.narrow = [{ enabled: true, confirmed: true }];
  assert.equal(outputState(state).phase, "running");
  state.legacy.push(failed);
  assert.deepEqual(outputState(state), { locked: true, phase: "unknown", label: "重试关闭" });
});

test("断线与重连都不能提前解锁，重试只涉及尚未关闭的通道", () => {
  const state = snapshot({ legacy: [{ address: 2, enabled: false, enableConfirmed: true }, failed] });
  state.connection.phase = "reconnecting";
  assert.deepEqual(outputState(state), { locked: true, phase: "unknown", label: "等待重连" });
  state.connection.phase = "connected";
  assert.equal(outputState(state).label, "重试关闭");
  assert.deepEqual(stopTargets(state).noise, [3]);
  state.legacy[1] = { ...starting, closing: true };
  assert.deepEqual(stopTargets(state).noise, []);
  assert.equal(outputState(state).phase, "stopping");
  state.legacy[1] = { address: 3, enabled: false, enableConfirmed: true };
  assert.equal(outputState(state).locked, false);
});

test("特殊波形和窄带的待应答、未知、已请求关闭状态分别处理", () => {
  const state = snapshot({ special: { pendingStarts: [6] }, narrow: [{ enabled: true, pending: true }] });
  assert.equal(outputState(state).phase, "starting");
  assert.deepEqual(stopTargets(state), { noise: [], special: [6], narrow: true });
  state.special = { activeOutputs: [{ source: 6 }], unconfirmed: [5, 6] };
  state.narrow = [{ enabled: true, confirmed: false }];
  assert.equal(outputState(state).label, "重试关闭");
  assert.deepEqual(stopTargets(state).special, [6, 5]);
  state.special.pendingStops = [6];
  state.narrow[0].closing = true;
  assert.deepEqual(outputState(state), { locked: true, phase: "unknown", label: "重试关闭" });
  assert.deepEqual(stopTargets(state), { noise: [], special: [5], narrow: false });
  state.special = { activeOutputs: [{ source: 6 }] };
  state.narrow = [];
  assert.equal(outputState(state).phase, "running");
  state.special = { pendingStops: [6] };
  assert.equal(outputState(state).phase, "stopping");
  state.special = { tone: "error", unconfirmed: [6] };
  assert.equal(outputState(state).label, "重试关闭");
});

const paClosing = { address: 1, enabled: true, confirmed: false, pending: true, closing: true };
const paClosed = { address: 1, enabled: false, confirmed: true, pending: false, closing: false };

test("窄带先到期，保留其他输出的倒计时和关闭入口，全部请求关闭后才禁用", () => {
  const state = snapshot({
    narrow: [paClosing],
    legacy: [{ ...active, autoStopAt: new Date(18000).toISOString() }],
  });
  assert.deepEqual(outputState(state), { locked: true, phase: "running", label: "关闭当前输出" });
  assert.deepEqual(stopTargets(state), { noise: [2], special: [], narrow: false });
  assert.deepEqual(outputClocks(state, 10000).map((clock) => clock.text), ["剩余 00:08"]);
  assert.equal(outputState(state, { stop: true }).phase, "stopping");
  state.connection.phase = "reconnecting";
  assert.equal(outputState(state).label, "等待重连");
  state.connection.phase = "connected";
  state.legacy = [{ ...active, closing: true, enableConfirmed: false, enableResult: "pending" }];
  assert.deepEqual(stopTargets(state), { noise: [], special: [], narrow: false });
  assert.deepEqual(outputState(state), { locked: true, phase: "stopping", label: "正在关闭…" });
  state.narrow = [paClosed];
  assert.equal(outputState(state).phase, "stopping");
  state.legacy = [];
  assert.equal(outputState(state).locked, false);
});

test("部分关闭时允许关闭剩余窄带或特殊波形，等待应答的目标不重复关闭", () => {
  const state = snapshot({
    narrow: [{ address: 1, enabled: true, confirmed: true }],
    special: { activeOutputs: [{ source: 6 }], pendingStops: [6] },
  });
  assert.equal(outputState(state).phase, "running");
  assert.deepEqual(stopTargets(state), { noise: [], special: [], narrow: true });
  state.narrow = [paClosing];
  state.special = { activeOutputs: [{ source: 6 }] };
  assert.equal(outputState(state).phase, "running");
  assert.deepEqual(stopTargets(state), { noise: [], special: [6], narrow: false });
  state.special.pendingStops = [6];
  assert.equal(outputState(state).phase, "stopping");
});

test("启动失败后仅有窄带在回退，直到关闭确认前保持锁定且不能重复关闭", () => {
  const state = snapshot({ narrow: [paClosing], legacy: [{ address: 2, frequencyResult: "error" }] });
  assert.deepEqual(outputState(state, { start: true }), { locked: true, phase: "stopping", label: "正在关闭…" });
  assert.deepEqual(stopTargets(state), { noise: [], special: [], narrow: false });
  state.narrow = [paClosed];
  assert.equal(outputState(state).locked, false);
});

test("只在窄带确实等待开启应答时提示等待窄带确认", () => {
  const state = snapshot({ narrow: [paClosed] });
  assert.equal(narrowStartupHint(state, []), "");
  assert.equal(narrowStartupHint(state, [1]), "");
  state.narrow = [{ address: 1, enabled: true, pending: true }];
  assert.equal(narrowStartupHint(state, [1]), "等待窄带开启确认");
  state.narrow = [{ address: 1, enabled: true, confirmed: true }];
  assert.equal(narrowStartupHint(state, [1]), "窄带已开启，等待波形启动");
  assert.equal(narrowStartupHint(state, [2]), "");
});

test("波形应答晚于窄带定时关闭时，给出准确提示并保留取消入口", () => {
  for (const wave of [{ legacy: [starting] }, { special: { pendingStarts: [6] } }]) {
    const state = snapshot({ ...wave, narrow: [paClosing] });
    assert.equal(outputState(state).label, "取消启动");
    assert.equal(narrowStartupHint(state, [1]), "窄带正在关闭，等待波形应答");
    assert.equal(outputState(state, { stop: true }).phase, "stopping");
    state.narrow = [paClosed];
    assert.equal(outputState(state).label, "取消启动");
    assert.equal(narrowStartupHint(state, [1]), "窄带已关闭，等待波形应答");
  }
});
