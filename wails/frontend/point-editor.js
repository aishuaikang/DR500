import { focusField, frequencyError, integerError, setFieldError } from "./frequency-fields.js";
import { MAX_COMB_SPAN_MHZ, combSpan, planCombCleanup } from "./comb-ranges.js";
import { specialBandDisplayHighMHz } from "./output-bands.js";

export const POINT_LIMIT = 5;

// 所有档位都表示单侧宽度，表单草稿沿用每档 2.5 MHz 的协议值。
export const BANDWIDTH_OPTIONS = [2.5, 5, 20, 40].map((mhz) => ({
  mhz, value: String(mhz / 2.5),
  singleOnly: 2 * mhz >= MAX_COMB_SPAN_MHZ,
}));
export const DEFAULT_BANDWIDTH = BANDWIDTH_OPTIONS.find(({ mhz }) => mhz === 5).value;
const BANDWIDTH_BY_CODE = new Map(BANDWIDTH_OPTIONS.map((option) => [option.value, option]));

// 跳过无效频点，但保留原始行号以便定位重叠。
export function combRanges({ points }, { lowMHz, highMHz }) {
  const ranges = [];
  points.forEach((point, index) => {
    const width = BANDWIDTH_BY_CODE.get(point.bandwidth)?.mhz;
    if (!width || integerError({ value: point.frequencyMHz, min: lowMHz, max: highMHz })) return;
    const center = Number(point.frequencyMHz);
    ranges.push({ index, center, width, low: center - width, high: center + width });
  });
  return ranges;
}

function newRowBandwidth(points) {
  const first = points[0]?.bandwidth;
  return BANDWIDTH_BY_CODE.has(first) && points.every((p) => p.bandwidth === first) ? first : DEFAULT_BANDWIDTH;
}

export function nextPoint(draft, limits) {
  const ranges = combRanges(draft, limits);
  const bandwidth = newRowBandwidth(draft.points);
  const empty = { frequencyMHz: "", bandwidth };
  if (!ranges.length || ranges.length !== draft.points.length || ranges.length >= POINT_LIMIT) return empty;
  if (ranges.some((r) => r.width * 2 >= MAX_COMB_SPAN_MHZ)) return empty;

  // 先向右添加，再找已有空隙和左侧空间。只为新行尝试更窄的档位。
  const { low, high } = combSpan(ranges);
  const ordered = [...ranges].sort((a, b) => b.high - a.high);
  const preferredWidth = BANDWIDTH_BY_CODE.get(bandwidth).mhz;
  for (const option of [...BANDWIDTH_OPTIONS].reverse()) {
    if (option.mhz > preferredWidth) continue;
    const width = option.mhz;
    const positions = ordered.map((r) => Math.ceil(r.high + width));
    positions.push(Math.floor(low - width));
    const next = positions.find((center) => center >= limits.lowMHz && center <= limits.highMHz &&
      Math.max(center + width, high) - Math.min(center - width, low) <= MAX_COMB_SPAN_MHZ &&
      ranges.every((r) => center + width <= r.low || center - width >= r.high));
    if (next !== undefined) return { frequencyMHz: String(next), bandwidth: option.value };
  }
  return empty;
}

function disabledBandwidth(option, total) {
  return option.singleOnly && total > 1;
}

function bandwidthSelect(label, value, total) {
  const options = BANDWIDTH_OPTIONS.map((option) => {
    const disabled = disabledBandwidth(option, total);
    const hint = `占用 ${2 * option.mhz} MHz${option.singleOnly ? " · 仅限单点" : ""}`;
    const text = `${option.mhz} MHz`;
    return `<wa-option value="${option.value}" label="${text}" ${disabled ? "disabled" : ""} ${option.value === value ? "selected" : ""}>${text}<small slot="end">${hint}</small></wa-option>`;
  }).join("");
  return `<wa-select class="frequency-input point-bandwidth" label="${label}" size="s" required>${options}</wa-select>`;
}

export function pastePoints(points, start, text) {
  const values = text.trim().split(/[,，;；\s]+/);
  if (values.length < 2) return null;
  const options = points.map((point) => BANDWIDTH_BY_CODE.get(point.bandwidth));
  if (options.includes(undefined)) throw new Error("请先重新选择带宽");
  if (options.some((option) => option.singleOnly)) throw new Error("当前带宽只能设置一个频点");
  if (values.some((value) => !/^\d+$/.test(value))) throw new Error("仅限整数，未粘贴");
  if (start + values.length > POINT_LIMIT) throw new Error(`最多 ${POINT_LIMIT} 个频点，未粘贴`);
  const result = points.slice();
  const bandwidth = newRowBandwidth(points);
  values.forEach((frequencyMHz, index) => {
    const row = start + index;
    result[row] = { frequencyMHz, bandwidth: points[row]?.bandwidth ?? bandwidth };
  });
  return result;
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
    <div class="point-head"><span aria-hidden="true">#</span><span>频点（MHz）</span><span>单侧带宽</span></div>
    <div class="point-list" id="frequency-list-${id}"></div>
    <p class="point-advice" id="point-advice-${id}" role="status" hidden></p>`;
  const list = container.querySelector(".point-list");
  const count = container.querySelector(".point-count");
  const add = container.querySelector(".point-add");
  const advice = container.querySelector(".point-advice");
  add.setAttribute("aria-describedby", advice.id);
  const error = container.querySelector(".paste-error");
  const title = container.querySelector(".point-title");
  const range = container.querySelector(".point-range");
  const previousWidths = new WeakMap();
  let limits;

  function updateAddButton(draft, ranges) {
    const total = draft.points.length;
    const single = total === 1 && BANDWIDTH_BY_CODE.get(draft.points[0].bandwidth)?.singleOnly;
    const full = total >= POINT_LIMIT;
    const next = single || full ? null : nextPoint(draft, limits);
    const noRoom = next && !next.frequencyMHz && ranges.length === total && !combSpan(ranges)?.exceeded;
    count.textContent = `${total} / ${single ? 1 : POINT_LIMIT}`;
    add.disabled = !next?.frequencyMHz;
    advice.hidden = !single && !noRoom;
    advice.textContent = single ? "当前档位仅限单点，多点请选 2.5 或 5 MHz。" :
      noRoom ? "没有可用间隙，请先减小带宽或调整频点。" : "";
    add.title = next?.frequencyMHz ? `添加 ${next.frequencyMHz} MHz，单侧带宽 ${BANDWIDTH_BY_CODE.get(next.bandwidth).mhz} MHz` :
      advice.textContent || (full ? `最多 ${POINT_LIMIT} 个频点` : "请先修正已有频点");
  }

  function read() {
    const points = Array.from(list.children, (row) => {
      const field = row.querySelector(".point-bandwidth");
      return {
        frequencyMHz: row.querySelector(".point-frequency").value,
        bandwidth: field.value || field.dataset.invalidWidth,
      };
    });
    return { points };
  }

  function configure(band) {
    const { lowMHz, highMHz, name } = band;
    const displayHighMHz = band.displayHighMHz ?? specialBandDisplayHighMHz(band);
    title.textContent = name;
    range.textContent = `${lowMHz}–${displayHighMHz} MHz${displayHighMHz > highMHz ? "（不含上限）" : ""}`;
    add.title = `${name} · 添加频点`;
    add.setAttribute("aria-label", `${name} 添加频点`);
    if (limits?.lowMHz === lowMHz && limits.highMHz === highMHz && limits.displayHighMHz === displayHighMHz) return;
    limits = { lowMHz, highMHz, displayHighMHz };
    error.hidden = true;
    for (const field of list.querySelectorAll(".point-frequency")) {
      field.min = lowMHz;
      field.max = highMHz;
      field.dataset.displayHighMHz = String(displayHighMHz);
      if (field.hasAttribute("aria-invalid")) setFieldError(field, frequencyError(field));
    }
  }

  function makeRow(point, index, total) {
    const row = document.createElement("div");
    row.className = "point-row";
    row.dataset.index = String(index);
    row.innerHTML = `
      <span class="point-index" aria-hidden="true">${index + 1}</span>
      <wa-number-input class="frequency-input point-frequency" size="s" label="第 ${index + 1} 个频点（MHz）" step="1" required></wa-number-input>
      ${bandwidthSelect(`第 ${index + 1} 个频点单侧带宽`, point.bandwidth, total)}
      <wa-button type="button" appearance="plain" size="s" class="point-remove" data-remove-point="${index}" title="移除频点 ${index + 1}">
        <wa-icon src="./assets/icons/trash-2.svg" aria-hidden="true"></wa-icon><span class="sr-only">移除频点 ${index + 1}</span>
      </wa-button>`;
    const frequency = row.querySelector(".point-frequency");
    frequency.min = limits.lowMHz;
    frequency.max = limits.highMHz;
    frequency.dataset.displayHighMHz = String(limits.displayHighMHz);
    frequency.value = point.frequencyMHz;
    if (point.frequencyMHz) setFieldError(frequency, frequencyError(frequency));
    const bandwidth = row.querySelector(".point-bandwidth");
    const option = BANDWIDTH_BY_CODE.get(point.bandwidth);
    if (!option || disabledBandwidth(option, total)) {
      // 旧草稿保留原值；已移除的档位不参与预览，等待用户重新选择。
      bandwidth.dataset.invalidWidth = point.bandwidth ?? "";
      bandwidth.placeholder = option ? `${option.mhz} MHz` : "请重选";
      bandwidth.setAttribute("aria-invalid", "true");
    } else {
      bandwidth.value = point.bandwidth;
    }
    previousWidths.set(bandwidth, point.bandwidth);
    row.querySelector(".point-remove").disabled = total === 1;
    return row;
  }

  function render({ points }, focusIndex) {
    error.hidden = true;
    list.replaceChildren(...points.map((point, index) => makeRow(point, index, points.length)));
    if (focusIndex === undefined) return;
    const row = list.children[Math.min(focusIndex, points.length - 1)];
    container.dispatchEvent(new Event("input", { bubbles: true }));
    focusField(list.querySelector('[aria-invalid="true"]') ?? row.querySelector(".point-frequency"));
  }

  add.addEventListener("click", () => {
    const draft = read();
    if (add.disabled || draft.points.length >= POINT_LIMIT) return;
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
    if (target.value && target.hasAttribute("data-invalid-width")) {
      delete target.dataset.invalidWidth;
      target.placeholder = "";
      target.removeAttribute("aria-invalid");
    }
    previousWidths.set(target, target.value);
    // 在 input 事件冒泡到预览之前错开重叠行，不改动其他带宽或移动焦点。
    const ranges = combRanges(read(), limits);
    const changes = planCombCleanup([{ ...limits, ranges }], { allowCompression: false });
    for (const { row, center } of changes ?? []) {
      const field = list.children[row.index].querySelector(".point-frequency");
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
    const draft = read();
    const ranges = combRanges(draft, limits);
    updateAddButton(draft, ranges);
    for (const range of ranges) {
      const row = list.children[range.index];
      range.field = row.querySelector("[data-invalid-width]") ?? row.querySelector(".point-frequency");
      range.source = source;
    }
    let incomplete;
    if (ranges.length < list.children.length) {
      const index = [...list.children].findIndex((_, i) => !ranges.some((r) => r.index === i));
      const row = list.children[index];
      const frequency = row.querySelector(".point-frequency");
      const error = frequencyError(frequency);
      incomplete = {
        field: error ? frequency : row.querySelector(".point-bandwidth"),
        message: `第 ${index + 1} 行${error || "带宽不可用，请重新选择带宽"}`,
      };
    }
    return { source, ...limits, ranges, total: list.children.length, incomplete };
  }
  return { configure, read, render, spectrum };
}
