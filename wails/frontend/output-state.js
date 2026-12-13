function waveformOpening({ legacy = [], special = {} }) {
  return legacy.some((card) => !card.closing && card.enableResult === "pending") || special.pendingStarts?.length > 0;
}

export function narrowStartupHint(state, addresses) {
  if (!addresses.length) return "";
  const channels = addresses.map((address) => state.narrow.find((channel) => channel.address === address));
  if (channels.some((channel) => channel?.pending && !channel.closing)) return "等待窄带开启确认";
  if (channels.every((channel) => channel?.enabled && channel.confirmed && !channel.closing)) {
    return "窄带已开启，等待波形启动";
  }
  // A previous run may have left a confirmed off state before this run's first write.
  if (!waveformOpening(state)) return "";
  if (channels.some((channel) => channel?.closing)) return "窄带正在关闭，等待波形应答";
  if (channels.every((channel) => channel?.confirmed && !channel.enabled)) return "窄带已关闭，等待波形应答";
  return "等待波形应答";
}

// The button and the display must agree even if only some channels have replied.
export function outputState(state, pending = {}) {
  const { legacy = [], narrow = [], special = {}, connection } = state;
  const enabled = legacy.filter((card) => card.enabled && !card.closing);
  const pa = narrow.filter((card) => card.enabled && !card.closing);
  const closing = legacy.some((card) => card.closing) || narrow.some((card) => card.closing) ||
    special.pendingStops?.length;
  const opening = waveformOpening(state) || narrow.some((card) => !card.closing && card.pending);
  const uncertain = enabled.some((card) => card.enableResult === "error") ||
    pa.some((card) => !card.confirmed && !card.pending) ||
    special.unconfirmed?.some((source) => !special.pendingStops?.includes(source));
  const confirmed = enabled.some((card) => card.enableConfirmed) ||
    pa.some((card) => card.confirmed) ||
    special.activeOutputs?.some(({ source }) => !special.pendingStops?.includes(source));
  const locked = Boolean(state.outputLocked || pending.start || pending.stop || closing || opening ||
    enabled.length || pa.length || special.activeOutputs?.length || special.unconfirmed?.length);
  if (!locked) return { locked, phase: "idle", label: "启动输出" };
  if (connection?.phase !== "connected") return { locked, phase: "unknown", label: "等待重连" };
  // An automatic stop can be in flight while other outputs still need a manual stop.
  if (pending.stop || (closing && !hasStopTargets(state))) return { locked, phase: "stopping", label: "正在关闭…" };
  if (uncertain) return { locked, phase: "unknown", label: "重试关闭" };
  if (pending.start || opening) return { locked, phase: "starting", label: "取消启动" };
  if (confirmed) return { locked, phase: "running", label: "关闭当前输出" };
  return { locked, phase: "unknown", label: "关闭当前输出" };
}

function hasStopTargets(state) {
  const { noise, special, narrow } = stopTargets(state);
  return narrow || noise.length > 0 || special.length > 0;
}

export function stopTargets({ legacy = [], special = {}, narrow = [] }) {
  const sources = new Set([
    ...(special.activeOutputs ?? []).map((output) => output.source),
    ...(special.pendingStarts ?? []),
    ...(special.unconfirmed ?? []),
  ]);
  for (const source of special.pendingStops ?? []) sources.delete(source);
  return {
    noise: legacy.filter((card) => card.enabled && !card.closing).map((card) => card.address),
    special: [...sources],
    narrow: narrow.some((channel) => channel.enabled && !channel.closing),
  };
}
