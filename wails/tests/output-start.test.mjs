import assert from "node:assert/strict";
import test from "node:test";
import { startConfiguredOutput } from "../frontend/frequency-ack.js";

const special = { source: 5, mode: 49, centerMHz: 7000, durationSeconds: 60, offsetKHz: 0 };
const noise = [{ address: 2, startMHz: 1500, stopMHz: 1550 }];
const on = { enabled: true, confirmed: true, pending: false, autoStopAt: new Date(Date.now() + 60000).toISOString() };
const closed = { enabled: false, confirmed: true, pending: false, closing: false, autoStopAt: "" };

function scenario(t, selection = { special }) {
  let now = 0;
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.mock.method(performance, "now", () => now);
  const tick = async (ms) => {
    now += ms;
    t.mock.timers.tick(ms);
    await new Promise(setImmediate);
  };
  const listeners = new Set();
  const abort = new AbortController();
  const calls = [];
  const request = { narrow: [1, 2], durationSeconds: 60, ...selection };
  let snapshot = {
    revision: 1, connection: { phase: "connected" }, legacy: [{ address: 2 }],
    narrow: request.narrow.map((address) => ({ address, enabled: true, pending: true })),
  };
  function publish(changes) {
    snapshot = { ...snapshot, ...changes, revision: snapshot.revision + 1 };
    for (const listener of listeners) listener(snapshot);
  }
  const channel = (address, changes) => publish({
    narrow: snapshot.narrow.map((ch) => ch.address === address ? { ...ch, ...changes } : ch),
  });
  const api = {
    getState: async () => snapshot,
    setOutputNarrowband: async (ids, seconds) => calls.push(["narrow", now, ids, seconds]),
    rollbackStartupNarrowband: async (deadline) => {
      if (snapshot.connection.phase !== "connected" ||
          !snapshot.narrow.some((ch) => ch.enabled && ch.confirmed && ch.autoStopAt === deadline)) return false;
      calls.push(["rollback", now, deadline]);
      publish({ narrow: snapshot.narrow.map((ch) => ({
        ...ch, closing: true, pending: true, confirmed: false, autoStopAt: "",
      })) });
      return true;
    },
    startSpecial: async (value) => calls.push(["special", now, value]),
    batchLegacyFrequency: async (entries) => {
      calls.push(["frequency", now, entries]);
      publish({ legacy: [{ ...entries[0], frequencyResult: "pending" }] });
    },
    startNoiseFM: async (ids, seconds) => calls.push(["noise", now, ids, seconds]),
  };
  const task = startConfiguredOutput(request, api, (listener) => {
    listeners.add(listener);
    return () => listeners.delete(listener);
  }, abort.signal);
  t.after(() => assert.equal(listeners.size, 0));
  return { task, calls, tick, channel, publish, abort, api };
}

for (const reason of ["拒绝", "超时"]) {
  test(`频段设置${reason}只回退本次窄带，等全部关闭确认后报告原始原因`, async (t) => {
    const { task, calls, tick, channel, publish } = scenario(t, { noise });
    const failure = assert.rejects(task, reason === "拒绝" ? /频段被拒绝.*窄带已关闭/ : /频段设置应答超时.*窄带已关闭/);
    let finished = false;
    failure.then(() => { finished = true; }, () => {});
    await tick(0);
    channel(1, on);
    channel(2, on);
    await tick(0);
    await tick(500);
    if (reason === "拒绝") publish({ legacy: [{ ...noise[0], frequencyResult: "error", status: "频段被拒绝" }] });
    await tick(reason === "超时" ? 8000 : 0);
    assert.deepEqual(calls.map(([name]) => name), ["narrow", "frequency", "rollback"]);
    assert.equal(calls[2][2], on.autoStopAt);
    channel(1, closed);
    publish({ legacy: [{ ...noise[0], frequencyResult: "success" }] });
    await tick(100);
    assert.equal(finished, false);
    channel(2, closed);
    await failure;
    assert.equal(calls.length, 3);
  });
}

for (const method of ["batchLegacyFrequency", "startNoiseFM", "startSpecial"]) {
  test(`${method} 调用失败后清理窄带，关闭应答可以先于调用返回`, async (t) => {
    const { task, api, calls, tick, channel, publish } = scenario(t,
      { narrow: [1], ...(method === "startSpecial" ? { special } : { noise }) });
    api[method] = async () => { throw new Error("请求失败"); };
    const rollback = api.rollbackStartupNarrowband;
    api.rollbackStartupNarrowband = async (deadline) => {
      const sent = await rollback(deadline);
      channel(1, closed);
      return sent;
    };
    const failure = assert.rejects(task, /请求失败.*窄带已关闭/);
    await tick(0);
    channel(1, on);
    await tick(0);
    await tick(500);
    if (method === "startNoiseFM") {
      publish({ legacy: [{ ...noise[0], frequencyResult: "success" }] });
      await tick(0);
      await tick(500);
    }
    await failure;
    assert.equal(calls.filter(([name]) => name === "rollback").length, 1);
  });
}

for (const reason of ["发送失败", "拒绝", "超时"]) {
  test(`窄带回退${reason}保留原始错误和关闭失败提示`, async (t) => {
    const { task, api, tick, channel, publish } = scenario(t, { narrow: [1], noise });
    if (reason === "发送失败") api.rollbackStartupNarrowband = async () => { throw new Error(reason); };
    const failure = assert.rejects(task, new RegExp(`频段错误.*${reason}.*重试关闭`));
    await tick(0);
    channel(1, on);
    await tick(0);
    await tick(500);
    publish({ legacy: [{ ...noise[0], frequencyResult: "error", status: "频段错误" }] });
    await tick(0);
    if (reason === "拒绝") channel(1, { pending: false, closing: false, confirmed: false, status: reason });
    if (reason === "超时") await tick(8000);
    await failure;
  });
}

for (const reason of ["取消", "断线", "已定时关闭"]) {
  test(`等待频段时${reason}不额外关闭窄带`, async (t) => {
    const { task, tick, calls, channel, publish, abort } = scenario(t, { narrow: [1], noise });
    const failure = assert.rejects(task, reason === "取消" ? { name: "AbortError" } : /断开|频段错误/);
    await tick(0);
    channel(1, on);
    await tick(0);
    await tick(500);
    if (reason === "取消") abort.abort();
    else if (reason === "断线") publish({ connection: { phase: "reconnecting" } });
    else channel(1, closed);
    publish({ legacy: [{ ...noise[0], frequencyResult: "error", status: "频段错误" }] });
    await failure;
    assert.deepEqual(calls.map(([name]) => name), ["narrow", "frequency"]);
  });
}

test("两路窄带在同一条命令中开启，最后一路确认 500 毫秒后才允许启动特殊波形", async (t) => {
  const { task, calls, tick, channel } = scenario(t);
  await tick(0);
  channel(1, on);
  await tick(1600);
  channel(2, on);
  await tick(0);
  await tick(499);
  assert.deepEqual(calls, [["narrow", 0, [1, 2], 60]]);
  await tick(1);
  await task;
  assert.deepEqual(calls[1], ["special", 2100, special]);
});

test("窄带和噪声频段设置分别从各自应答算满 500 毫秒", async (t) => {
  const { task, calls, tick, channel, publish } = scenario(t, { narrow: [2], noise });
  await tick(800);
  channel(2, on);
  await tick(0);
  await tick(500);
  await tick(200);
  publish({ legacy: [{ ...noise[0], frequencyResult: "success" }] });
  await tick(0);
  await tick(499);
  assert.deepEqual(calls, [["narrow", 0, [2], 60], ["frequency", 1300, noise]]);
  await tick(1);
  await task;
  assert.deepEqual(calls[2], ["noise", 2000, [2], 60]);
});

test("窄带开启超时后即使收到迟到的成功应答，也不设置频段", async (t) => {
  const { task, calls, tick, channel } = scenario(t, { narrow: [1], noise });
  const failure = assert.rejects(task, /窄带开启应答超时/);
  await tick(0);
  await tick(8000);
  await failure;
  channel(1, on);
  await tick(1000);
  assert.deepEqual(calls, [["narrow", 0, [1], 60]]);
});

for (const reason of ["拒绝", "断线", "取消", "到期"]) {
  test(`窄带${reason}时不继续启动波形`, async (t) => {
    const { task, calls, tick, channel, publish, abort } = scenario(t, { narrow: [1], special });
    const failure = assert.rejects(task, reason === "取消" ? { name: "AbortError" } : /已取消后续启动/);
    await tick(0);
    if (reason === "拒绝") channel(1, { pending: false, confirmed: false, tone: "error" });
    else if (reason === "断线") publish({ connection: { phase: "reconnecting" } });
    else {
      channel(1, on);
      await tick(0);
      await tick(499);
      if (reason === "取消") abort.abort();
      else channel(1, { autoStopAt: new Date(Date.now() - 1).toISOString() });
    }
    await tick(500);
    await failure;
    assert.deepEqual(calls, [["narrow", 0, [1], 60]]);
  });
}

test("只开窄带或只选波形时不插入额外命令和等待", async (t) => {
  const narrowOnly = scenario(t, { narrow: [2] });
  await narrowOnly.task;
  assert.deepEqual(narrowOnly.calls, [["narrow", 0, [2], 60]]);
  const calls = [];
  await startConfiguredOutput({ narrow: [], special, durationSeconds: 60 },
    { startSpecial: async (request) => calls.push(request) }, null, new AbortController().signal);
  assert.deepEqual(calls, [special]);
});
