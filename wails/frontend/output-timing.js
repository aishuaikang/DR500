import { sourceName } from "./output-bands.js";

// The Go controller owns the timers. Recompute from its deadline after a
// window is restored instead of counting UI ticks or sending a stop from JS.
export function remainingTime(deadline, now = Date.now()) {
  if (!deadline) return "";
  const seconds = Math.ceil((Date.parse(deadline) - now) / 1000);
  if (!Number.isFinite(seconds)) return "";
  if (seconds <= 0) return "等待关闭应答";
  const pad = (n) => String(n).padStart(2, "0");
  return `剩余 ${pad(Math.floor(seconds / 60))}:${pad(seconds % 60)}`;
}

export function outputClocks(state, now = Date.now()) {
  if (state?.connection?.phase !== "connected") return [];
  const clocks = [];
  function add(id, name, deadline) {
    const text = deadline ? remainingTime(deadline, now) : "不定时";
    if (text) clocks.push({ id, name, text, deadline: deadline || "" });
  }
  for (const card of state.legacy ?? []) {
    if (card.enabled && card.enableConfirmed && !card.closing) {
      add("legacy-status-" + card.address, sourceName(card.address), card.autoStopAt);
    }
  }
  for (const channel of state.narrow ?? []) {
    if (channel.enabled && channel.confirmed && !channel.pending) {
      add("narrow-status-" + channel.address, "PA" + channel.address, channel.autoStopAt);
    }
  }
  const special = state.special ?? {};
  for (const output of special.activeOutputs ?? []) {
    if (special.pendingStops?.includes(output.source) || special.unconfirmed?.includes(output.source)) continue;
    add("special-status", sourceName(output.source), output.autoStopAt);
  }
  return clocks;
}

export function clockSummary(clocks, showNames = false) {
  // Two replies a fraction of a second apart must not split and merge
  // the labels whenever one countdown rolls over before the other.
  const groups = new Map();
  for (const clock of clocks) {
    if (!groups.has(clock.deadline)) groups.set(clock.deadline, []);
    groups.get(clock.deadline).push(clock);
  }
  if (groups.size === 1 && !showNames) return clocks[0].text;
  const noise = clocks.filter(({ id }) => id.startsWith("legacy-status-"));
  return [...groups.values()].map((group) => {
    // The output heading already lists the individual noise channels.
    const groupedNoise = !showNames && noise.length > 1 && noise.every((clock) => group.includes(clock));
    const names = groupedNoise
      ? ["噪声调频", ...group.filter((clock) => !noise.includes(clock)).map(({ name }) => name)]
      : group.map(({ name }) => name);
    return names.join("、") + " " + group[0].text;
  }).join("　");
}

export function createCountdown(render) {
  let timer;
  let state;
  function refresh() {
    clearTimeout(timer);
    const clocks = outputClocks(state);
    render(clocks);
    if (clocks.some(({ text }) => text.startsWith("剩余"))) {
      timer = setTimeout(refresh, 250);
    }
  }
  document.addEventListener("visibilitychange", refresh);
  return (snapshot) => {
    state = snapshot;
    refresh();
  };
}
