import { focusField, frequencyError, integerError, setFieldError } from "./frequency-fields.js";
import { spaceCombRanges } from "./comb-ranges.js";

export const POINT_LIMIT = 5;

// 《特殊信号数字源》梳状谱带宽以 2.5 MHz 为单位，表单草稿沿用协议值。
export const BANDWIDTH_OPTIONS = [2.5, 5, 10, 15, 20, 30, 40].map((mhz) => ({
  mhz, value: String(mhz / 2.5),
}));
export const DEFAULT_BANDWIDTH = BANDWIDTH_OPTIONS.find(({ mhz }) => mhz === 10).value;
const GROUP_BANDWIDTHS = new Set(BANDWIDTH_OPTIONS
  .filter(({ mhz }) => mhz === 20 || mhz === 40)
  .map(({ value }) => value));
const WIDTH_MHZ = new Map(BANDWIDTH_OPTIONS.map(({ value, mhz }) => [value, mhz]));

// 跳过无效频点，但保留原始行号以便定位重叠。
export function combRanges({ points }, { lowMHz, highMHz }) {
  const ranges = [];
  points.forEach((point, index) => {
    const width = WIDTH_MHZ.get(point.bandwidth);
    if (!width || integerError({ value: point.frequencyMHz, min: lowMHz, max: highMHz })) return;
    const center = Number(point.frequencyMHz);
    ranges.push({ index, center, width, low: center - width, high: center + width });
  });
  return ranges;
}

export function nextPoint(draft, limits) {
  const ranges = combRanges(draft, limits);
  const previous = draft.points.at(-1);
  const bandwidth = GROUP_BANDWIDTHS.has(previous?.bandwidth) ? previous.bandwidth : DEFAULT_BANDWIDTH;
  const width = WIDTH_MHZ.get(bandwidth);
  let frequencyMHz = "";
  if (previous && width && ranges.length === draft.points.length) {
    const right = Math.max(...ranges.map(({ high }) => high));
    const next = Math.max(ranges.at(-1).center + 10, Math.ceil(right + width));
    if (next <= limits.highMHz) frequencyMHz = String(next);
  }
  return { frequencyMHz, bandwidth };
}

export function syncPointBandwidths(points, changedIndex) {
  const grouped = points.find(({ bandwidth }) => GROUP_BANDWIDTHS.has(bandwidth));
  if (!grouped) return points;
  // 切回普通档时，其他行仍是整组档，先一起切回，再允许逐行修改。
  const { bandwidth } = points[changedIndex] ?? grouped;
  return points.map((point) => point.bandwidth === bandwidth ? point : { ...point, bandwidth });
}

function bandwidthSelect(label, value) {
  const options = BANDWIDTH_OPTIONS.map((option) => {
    const note = GROUP_BANDWIDTHS.has(option.value)
      ? '<small slot="end">整组同步</small>' : "";
    const text = `${option.mhz} MHz`;
    return `<wa-option value="${option.value}" label="${text}" ${option.value === value ? "selected" : ""}>${text}${note}</wa-option>`;
  }).join("");
  return `<wa-select class="frequency-input point-bandwidth" label="${label}" size="s" value="${value}" required>${options}</wa-select>`;
}

export function pastePoints(points, start, text) {
  const values = text.trim().split(/[,，;；\s]+/);
  if (values.length < 2) return null;
  if (values.some((value) => !/^\d+$/.test(value))) throw new Error("仅限整数，未粘贴");
  if (start + values.length > POINT_LIMIT) throw new Error(`最多 ${POINT_LIMIT} 个频点，未粘贴`);
  const result = points.slice();
  values.forEach((frequencyMHz, index) => {
    const row = start + index;
    result[row] = { frequencyMHz, bandwidth: points[row]?.bandwidth ?? DEFAULT_BANDWIDTH };
  });
  return syncPointBandwidths(result);
}

export function createPointEditor(container, id) {
  container.classList.add("point-editor");
  container.setAttribute("role", "group");
  container.setAttribute("aria-labelledby", `point-title-${id}`);
  container.innerHTML = `
    <div class="point-toolbar">
      <h4 class="point-title" id="point-title-${id}"></h4>
      <span class="paste-error" role="alert" hidden></span>
      <span class="point-range"></span>
      <span class="point-count" aria-live="polite"></span>
      <wa-button class="button point-add" id="add-frequency-${id}" type="button" size="s" variant="brand" appearance="plain">
        <wa-icon slot="start" src="./assets/icons/plus.svg" aria-hidden="true"></wa-icon>添加频点
      </wa-button>
    </div>
    <div class="point-head"><span aria-hidden="true">#</span><span>频点（MHz）</span><span class="width-column" aria-live="polite"></span></div>
    <div class="point-list" id="frequency-list-${id}"></div>`;
  const list = container.querySelector(".point-list");
  const count = container.querySelector(".point-count");
  const add = container.querySelector(".point-add");
  const error = container.querySelector(".paste-error");
  const title = container.querySelector(".point-title");
  const range = container.querySelector(".point-range");
  const widthColumn = container.querySelector(".width-column");
  const previousWidths = new WeakMap();
  let limits;

  function updateBandwidthLabels() {
    for (const field of list.querySelectorAll("wa-select")) previousWidths.set(field, field.value);
    const grouped = GROUP_BANDWIDTHS.has(list.querySelector(".point-bandwidth")?.value);
    const label = grouped ? "带宽 · 整组同步" : "逐点带宽";
    if (widthColumn.textContent !== label) widthColumn.textContent = label;
    widthColumn.classList.toggle("is-synced", grouped);
  }

  function read() {
    const points = Array.from(list.children, (row) => ({
      frequencyMHz: row.querySelector(".point-frequency").value,
      bandwidth: row.querySelector(".point-bandwidth").value,
    }));
    return { points };
  }

  function configure({ lowMHz, highMHz, name }) {
    title.textContent = name;
    range.textContent = `${lowMHz}–${highMHz} MHz`;
    add.title = `${name} · 添加频点`;
    add.setAttribute("aria-label", `${name} 添加频点`);
    if (limits?.lowMHz === lowMHz && limits.highMHz === highMHz) return;
    limits = { lowMHz, highMHz };
    error.hidden = true;
    for (const field of list.querySelectorAll(".point-frequency")) {
      field.min = lowMHz;
      field.max = highMHz;
      if (field.hasAttribute("aria-invalid")) setFieldError(field, frequencyError(field));
    }
    updateBandwidthLabels();
  }

  function makeRow(point, index, total) {
    const row = document.createElement("div");
    row.className = "point-row";
    row.dataset.index = String(index);
    row.innerHTML = `
      <span class="point-index" aria-hidden="true">${index + 1}</span>
      <wa-number-input class="frequency-input point-frequency" size="s" label="第 ${index + 1} 个频点（MHz）" step="1" required></wa-number-input>
      ${bandwidthSelect(`第 ${index + 1} 个频点带宽`, point.bandwidth)}
      <wa-button type="button" appearance="plain" size="s" class="point-remove" data-remove-point="${index}" title="移除频点 ${index + 1}">
        <wa-icon src="./assets/icons/trash-2.svg" aria-hidden="true"></wa-icon><span class="sr-only">移除频点 ${index + 1}</span>
      </wa-button>`;
    const frequency = row.querySelector(".point-frequency");
    frequency.min = limits.lowMHz;
    frequency.max = limits.highMHz;
    frequency.value = point.frequencyMHz;
    if (point.frequencyMHz) setFieldError(frequency, frequencyError(frequency));
    row.querySelector(".point-bandwidth").value = point.bandwidth;
    row.querySelector(".point-remove").disabled = total === 1;
    return row;
  }

  function render({ points }, focusIndex) {
    error.hidden = true;
    list.replaceChildren(...syncPointBandwidths(points).map((point, index) => makeRow(point, index, points.length)));
    updateBandwidthLabels();
    count.textContent = `${points.length} / ${POINT_LIMIT}`;
    add.disabled = points.length >= POINT_LIMIT;
    if (focusIndex === undefined) return;
    const row = list.children[Math.min(focusIndex, points.length - 1)];
    container.dispatchEvent(new Event("input", { bubbles: true }));
    focusField(list.querySelector('[aria-invalid="true"]') ?? row.querySelector(".point-frequency"));
  }

  add.addEventListener("click", () => {
    const draft = read();
    if (draft.points.length >= POINT_LIMIT) return;
    draft.points.push(nextPoint(draft, limits));
    render(draft, draft.points.length - 1);
  });
  list.addEventListener("click", (event) => {
    const button = event.target.closest("[data-remove-point]");
    if (!button || button.disabled) return;
    const draft = read();
    const index = Number(button.dataset.removePoint);
    draft.points.splice(index, 1);
    render(draft, index);
  });
  list.addEventListener("input", ({ target }) => {
    error.hidden = true;
    if (!target.matches(".point-bandwidth")) return;
    if (target.closest("[hidden]") || previousWidths.get(target) === target.value) return;
    const draft = read();
    const index = Number(target.closest(".point-row").dataset.index);
    draft.points = syncPointBandwidths(draft.points, index);
    list.querySelectorAll(".point-bandwidth").forEach((field, i) => {
      if (field.value !== draft.points[i].bandwidth) field.value = draft.points[i].bandwidth;
    });
    updateBandwidthLabels();
    // 在原 input 事件冒泡到预览之前完成整组调整，不重建列表或移动焦点。
    const ranges = combRanges(draft, limits);
    for (const [index, center] of spaceCombRanges(ranges, limits)) {
      const field = list.children[index].querySelector(".point-frequency");
      field.value = String(center);
      setFieldError(field);
    }
  });
  list.addEventListener("paste", (event) => {
    const input = event.target;
    if (!input.matches(".point-frequency")) return;
    const index = Number(input.closest(".point-row").dataset.index);
    const draft = read();
    try {
      const points = pastePoints(draft.points, index, event.clipboardData.getData("text"));
      if (!points) return;
      event.preventDefault();
      render({ points }, index);
    } catch (problem) {
      event.preventDefault();
      error.textContent = problem.message;
      error.hidden = false;
      error.scrollIntoView({ block: "nearest" });
    }
  });
  function spectrum(source) {
    const ranges = combRanges(read(), limits);
    for (const range of ranges) {
      range.field = list.children[range.index].querySelector(".point-frequency");
      range.source = source;
    }
    const { lowMHz, highMHz } = limits;
    return { source, lowMHz, highMHz, ranges, total: list.children.length };
  }
  return { configure, read, render, spectrum };
}
