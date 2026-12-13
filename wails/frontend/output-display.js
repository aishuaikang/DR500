const PHASE_LABELS = {
  idle: "待机",
  starting: "等待确认",
  running: "输出中",
  stopping: "正在关闭",
  unknown: "状态未确认",
};

const SEGMENTS = [
  "M5 1H40L34 7H11Z",
  "M43 3V35L39 39L36 36V10Z",
  "M39 42L43 46V78L36 71V45Z",
  "M5 80H40L34 74H11Z",
  "M5 42L8 45V71L1 78V46Z",
  "M1 3L8 10V36L5 39L1 35Z",
  "M6 40.5L10 37H34L38 40.5L34 44H10Z",
];
const DIGITS = ["012345", "12", "01346", "01236", "1256", "02356", "023456", "012", "0123456", "012356"]
  .map((indices) => [...indices].map((index) => SEGMENTS[index]).join(""));
const LAMP_COUNT = 60;

// The controller owns time. A missing deadline is different from zero seconds left.
export function outputReadout({ phase, duration, remaining }) {
  if (!Object.hasOwn(PHASE_LABELS, phase)) phase = "unknown";
  const total = Number.isInteger(duration) && duration > 0 ? duration : null;
  const left = phase === "running" && Number.isFinite(remaining)
    ? Math.min(total ?? Infinity, Math.max(0, Math.ceil(remaining))) : null;
  const seconds = phase === "idle" ? total : left;
  const ratio = total && left !== null ? left / total : null;
  const pad = (value) => String(value).padStart(2, "0");
  return {
    phase,
    status: PHASE_LABELS[phase],
    total,
    clock: seconds === null ? "--:--" : `${pad(Math.floor(seconds / 60))}:${pad(seconds % 60)}`,
    percent: ratio === null ? "—" : `${Math.round(ratio * 100)}%`,
    lamps: ratio === null ? 0 : Math.ceil(left * LAMP_COUNT / total),
  };
}

const digitGroups = [0, 54, 139, 193].map((x) => `
  <g transform="translate(${x} 0)">
    <path class="instrument-shadow" d="${SEGMENTS.join("")}"/>
    <path class="instrument-digit"/>
  </g>`).join("");

function setLabel(node, text) {
  if (node.textContent !== text) node.textContent = text;
}

export function createOutputDisplay(element) {
  element.setAttribute("aria-label", "输出状态");
  element.innerHTML = `
    <div class="instrument-glass">
      <div class="instrument-status">
        <div class="instrument-state" role="status"></div>
        <div class="instrument-description"><span></span><small></small></div>
      </div>
      <div class="instrument-meter" aria-hidden="true">
        <div class="instrument-heading">剩余时间<span></span></div>
        <div class="instrument-track"><div class="instrument-fill"></div></div>
        <div class="instrument-scale"><span></span><span></span><span></span><span></span><span></span></div>
      </div>
      <div class="instrument-clock">
        <div class="instrument-heading"><span></span><small aria-hidden="true">MIN / SEC</small></div>
        <svg viewBox="0 0 238 81" aria-hidden="true">${digitGroups}
          <path d="M115 23h7v8h-7zM115 51h7v8h-7z"/>
        </svg>
        <span class="sr-only" role="timer"></span>
      </div>
    </div>`;

  const select = (selector) => element.querySelector(selector);
  const status = select(".instrument-state");
  const mode = select(".instrument-description span");
  const summary = select(".instrument-description small");
  const percent = select(".instrument-meter .instrument-heading span");
  const fill = select(".instrument-fill");
  const scale = element.querySelectorAll(".instrument-scale span");
  const title = select(".instrument-clock .instrument-heading span");
  const clock = select('[role="timer"]');
  const digits = element.querySelectorAll(".instrument-digit");
  let previous = {};

  return (state) => {
    const next = outputReadout(state);
    if (previous.phase !== next.phase) {
      element.dataset.phase = next.phase;
      setLabel(status, next.status);
      setLabel(title, next.phase === "idle" ? "设定时间" : "倒计时");
    }
    setLabel(mode, state.mode ?? "");
    setLabel(summary, state.summary ?? "");
    if (summary.title !== summary.textContent) summary.title = summary.textContent;
    if (previous.total !== next.total) {
      scale.forEach((node, i) => {
        const value = next.total === null ? "" : String(next.total * i / 4) + (i === 4 ? " s" : "");
        setLabel(node, value);
      });
    }
    if (previous.clock !== next.clock) {
      setLabel(clock, next.clock);
      const values = next.clock.replace(":", "");
      digits.forEach((path, i) => path.setAttribute("d", DIGITS[values[i]] ?? SEGMENTS[6]));
    }
    // Keep the sweep on the same DOM node as the countdown advances.
    if (previous.lamps !== next.lamps) fill.style.width = `${next.lamps * 100 / LAMP_COUNT}%`;
    setLabel(percent, next.percent);
    previous = next;
  };
}
