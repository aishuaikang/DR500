const NOISE_FM_SETTLE_MS = 500;
export const NARROW_SETTLE_MS = 500;

async function waitForChannelAck(group, addresses, getState, subscribe, check, timeoutMessage, timeoutMs, signal) {
  const name = group === "narrow" ? "窄带" : "噪声调频";
  signal?.throwIfAborted();
  const initialState = await getState();
  signal?.throwIfAborted();
  const minimumRevision = Number(initialState.revision);
  return new Promise((resolve, reject) => {
    let finished = false;
    let timer;
    let unsubscribe = () => {};
    const finish = (error, state) => {
      if (finished) return;
      finished = true;
      clearTimeout(timer);
      signal?.removeEventListener("abort", abort);
      unsubscribe();
      if (error) reject(error);
      else resolve(state);
    };
    const abort = () => finish(signal.reason);
    signal?.addEventListener("abort", abort, { once: true });
    const inspect = (state) => {
      if (finished || !state || Number(state.revision) < minimumRevision) return;
      if (state.connection?.phase !== "connected") {
        finish(new Error("设备连接已断开，已取消后续启动"));
        return;
      }
      const cards = addresses.map((address) => state[group]?.find((card) => card.address === address));
      if (cards.some((card) => !card)) {
        finish(new Error(`缺少${name}通道状态，已取消后续启动`));
        return;
      }
      const result = check(cards);
      if (result instanceof Error) finish(result);
      else if (result) finish(null, state);
    };
    unsubscribe = subscribe(inspect);
    timer = setTimeout(() => finish(new Error(timeoutMessage)), timeoutMs);
    inspect(initialState);
    if (!finished) Promise.resolve().then(getState).then(inspect, finish);
  });
}

export function waitForLegacyFrequencyAck(addresses, getState, subscribe, timeoutMs = 8000, signal) {
  return waitForChannelAck("legacy", addresses, getState, subscribe, (cards) => {
    const failed = cards.find((card) => card.frequencyResult === "error");
    if (failed) return new Error(`Signal${String(failed.address).padStart(2, "0")} ${failed.status}，未开启噪声调频`);
    return cards.every((card) => card.frequencyResult === "success");
  }, "频段设置应答超时，未开启噪声调频", timeoutMs, signal);
}

export function waitForLegacyDisableAck(addresses, getState, subscribe, timeoutMs = 8000, signal) {
  return waitForChannelAck("legacy", addresses, getState, subscribe, (cards) => {
    const failed = cards.find((card) => card.enableResult === "error");
    if (failed) return new Error(`Signal${String(failed.address).padStart(2, "0")} 关闭失败：${failed.enableError || failed.status}，未开启新频段`);
    return cards.every((card) => !card.enabled && card.enableConfirmed);
  }, "原频段关闭应答超时，未开启新频段", timeoutMs, signal);
}

function waitUntil(deadline, signal) {
  signal.throwIfAborted();
  return new Promise((resolve, reject) => {
    let timer;
    const abort = () => {
      clearTimeout(timer);
      reject(signal.reason);
    };
    function checkTime() {
      const remaining = deadline - performance.now();
      if (remaining > 0) {
        timer = setTimeout(checkTime, Math.ceil(remaining));
        return;
      }
      signal.removeEventListener("abort", abort);
      resolve();
    }
    signal.addEventListener("abort", abort, { once: true });
    checkTime();
  });
}

function narrowIsOn(channel) {
  return channel?.enabled && channel.confirmed && !channel.pending && !channel.closing &&
    (!channel.autoStopAt || Date.parse(channel.autoStopAt) > Date.now());
}

function checkNarrow(state, addresses) {
  for (const address of addresses) {
    const channel = state.narrow?.find((card) => card.address === address);
    if (state.connection?.phase !== "connected" || !narrowIsOn(channel)) {
      throw new Error(`窄带 PA${address} 状态已变化，已取消后续启动`);
    }
  }
}

async function rollbackNarrow(addresses, deadline, api, subscribe, signal) {
  if (!await api.rollbackStartupNarrowband(deadline)) return false;
  await waitForChannelAck("narrow", addresses, api.getState, subscribe, (channels) => {
    const failed = channels.find((ch) => !ch.pending && (!ch.confirmed || ch.enabled));
    if (failed) return new Error(`PA${failed.address} ${failed.status || "关闭未确认"}`);
    return channels.every((ch) => !ch.pending && !ch.enabled && ch.confirmed);
  }, "窄带关闭应答超时", 8000, signal);
  return true;
}

// SetOutputNarrowband resolves after the write. Only the device reply confirms power-on.
export async function startConfiguredOutput({ narrow, clearNarrow, durationSeconds, noise, special }, api, subscribe, signal) {
  signal.throwIfAborted();
  if (narrow.length || clearNarrow) {
    await api.setOutputNarrowband(narrow, durationSeconds);
    signal.throwIfAborted();
  }
  if (!noise && !special) return;
  let deadline;
  if (narrow.length) {
    const ack = await waitForChannelAck("narrow", narrow, api.getState, subscribe, (channels) => {
      const failed = channels.find((ch) => ch.closing || (!ch.pending && !narrowIsOn(ch)));
      if (failed) {
        const reason = failed.tone === "error" && failed.status ? failed.status : "开启未确认";
        return new Error(`窄带 PA${failed.address} ${reason}，已取消后续启动`);
      }
      return channels.every(narrowIsOn);
    }, "窄带开启应答超时，已取消后续启动", 8000, signal);
    deadline = ack.narrow.find((ch) => ch.address === narrow[0]).autoStopAt;
    await waitUntil(performance.now() + NARROW_SETTLE_MS, signal);
  }
  signal.throwIfAborted();
  try {
    if (noise) {
      await startConfiguredNoiseFM(noise, durationSeconds, api, subscribe, signal, narrow);
    } else {
      if (narrow.length) checkNarrow(await api.getState(), narrow);
      signal.throwIfAborted();
      await api.startSpecial(special);
    }
  } catch (error) {
    // Manual cancellation already owns the stop. A disconnected session must not replay it.
    if (!deadline || signal.aborted) throw error;
    const reason = error?.message ?? String(error);
    let closed;
    try {
      closed = await rollbackNarrow(narrow, deadline, api, subscribe, signal);
    } catch (stopError) {
      signal.throwIfAborted();
      throw new Error(`${reason}。窄带关闭未确认（${stopError?.message ?? stopError}），请重试关闭`, { cause: error });
    }
    if (closed) throw new Error(`${reason}。本次窄带已关闭`, { cause: error });
    throw error;
  }
}

// Only the operation console combines frequency writes and link activation.
export async function startConfiguredNoiseFM(entries, durationSeconds, api, subscribe, signal, narrow = []) {
  const addresses = entries.map((entry) => entry.address);
  const state = await api.getState();
  signal.throwIfAborted();
  checkNarrow(state, narrow);
  const removed = state.legacy
    .filter((channel) => channel.enabled && !addresses.includes(channel.address))
    .map((channel) => channel.address);
  await api.batchLegacyFrequency(entries);
  const ack = await waitForLegacyFrequencyAck(addresses, api.getState, subscribe, undefined, signal);
  signal.throwIfAborted();
  // Count from the last successful reply. Closing old channels can use this time.
  const readyAt = performance.now() + NOISE_FM_SETTLE_MS;
  const changed = (snapshot) => snapshot.connection?.phase !== "connected" || entries.some((entry) => {
    const card = snapshot.legacy?.find((channel) => channel.address === entry.address);
    return card?.frequencyResult !== "success" || card.closing || card.enableResult === "pending" ||
      card.startMHz !== entry.startMHz || card.stopMHz !== entry.stopMHz;
  });
  // A later command can supersede this start, even with the same values.
  let superseded = false;
  const unsubscribe = subscribe((snapshot) => {
    if (snapshot.revision > ack.revision && changed(snapshot)) superseded = true;
  });
  try {
    if (removed.length > 0) {
      await api.closePreviousNoiseFM(removed);
      await waitForLegacyDisableAck(removed, api.getState, subscribe, undefined, signal);
    }
    await waitUntil(readyAt, signal);
    const latest = await api.getState();
    signal.throwIfAborted();
    checkNarrow(latest, narrow);
    if (superseded || changed(latest)) {
      throw new Error("等待期间通道状态已变化，未开启噪声调频，请检查后重试");
    }
  } finally {
    unsubscribe();
  }
  await api.startNoiseFM(addresses, durationSeconds);
}
