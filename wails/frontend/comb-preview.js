import { focusField } from "./frequency-fields.js";
import { sourceName } from "./output-bands.js";
import { combOverlaps, planCombCleanup } from "./comb-ranges.js";

export { combOverlaps };

function conflictText({ a, b, low, high }, multipleSources = false) {
  const prefix = multipleSources ? `${sourceName(a.source)} ` : "";
  const rows = a.source === b.source ? `${prefix}第 ${a.index + 1}、${b.index + 1} 行`
    : `${sourceName(a.source)} 第 ${a.index + 1} 行与 ${sourceName(b.source)} 第 ${b.index + 1} 行`;
  return `${rows}重叠 ${high - low} MHz`;
}

// 横轴按实际频率等比例绘制，中心相距太近时合并文字，保留各自的竖线。
export function centerLabels(positions, separation) {
  const labels = [];
  for (const point of [...positions].sort((a, b) => a.x - b.x)) {
    const last = labels.at(-1);
    if (last && point.x - last.x < separation) {
      last.x = (last.start + point.x) / 2;
      last.text = `${++last.count} 点`;
    } else {
      labels.push({ x: point.x, start: point.x, count: 1, text: String(point.center) });
    }
  }
  return labels;
}

export function combPlot({ source, lowMHz: low, highMHz: high, ranges, overlaps }, large) {
  if (!source) return '<p class="comb-empty">填写有效的首行频点后显示频段</p>';
  // 横轴始终对应所选频段。保留完整区间的中点，只在图框内裁切超出部分。
  const x = (value) => 100 * (value - low) / (high - low);
  const position = (r) => `left:${x(r.low)}%;width:${x(r.high) - x(r.low)}%`;
  const labels = centerLabels(ranges.map(({ center }) => ({ center, x: x(center) })), large ? 11 : 19);
  const description = ranges.map((r) => `第 ${r.index + 1} 行，中心 ${r.center}，范围 ${r.low}–${r.high} MHz`).join("。");
  const conflicts = overlaps.map((o) => {
    const start = Math.max(low, o.low);
    const end = Math.min(high, o.high);
    if (start >= end) return "";
    return `<span class="comb-overlap" style="--start:${x(start)}%;width:${x(end) - x(start)}%"
      title="${conflictText(o)} · ${o.low}–${o.high} MHz"></span>`;
  });
  return `<div class="comb-plot" role="img" aria-label="频段 ${low}–${high} MHz。${description}">
    <div class="comb-track">
      <div class="comb-marks">
        ${ranges.map((r) => `<span class="comb-band${r.center === low || r.center === high ? " at-edge" : ""}" style="${position(r)}"
          title="第 ${r.index + 1} 行 · ${r.center} ± ${r.width} MHz · ${r.low}–${r.high} MHz"></span>`).join("")}
        ${conflicts.join("")}
      </div>
      ${labels.map(({ x, text }) => `<span class="comb-label" style="left:${x}%">${text}</span>`).join("")}
    </div>
    <div class="comb-scale"><span>${low}</span>MHz<span>${high}</span></div>
  </div>`;
}

function smallChart(group) {
  const { ranges, total, overlaps, source } = group;
  const status = overlaps.length ? `${overlaps.length} 对重叠` :
    ranges.length < total ? `${total - ranges.length} 行待完善` :
    total === 1 ? `± ${ranges[0].width} MHz` : "无重叠";
  return `<section>
    <div class="comb-caption">
      <strong>${source ? sourceName(source) : "频点范围"}</strong>
      <span data-tone="${overlaps.length ? "error" : "neutral"}">${status}</span>
    </div>
    ${combPlot(group, false)}
  </section>`;
}

function largeChart(group) {
  const { source, ranges, total, overlaps } = group;
  const rows = ranges.map((r, index) => {
    const conflict = overlaps.some(({ a, b }) => a === r || b === r);
    return `<tr${conflict ? ' data-tone="error"' : ""}>
      <th scope="row">${r.index + 1}</th><td>${r.center} ± ${r.width}</td><td>${r.low}–${r.high}</td>
      <td><wa-button type="button" size="s" variant="brand" appearance="plain" data-locate="${index}"
        aria-label="定位到${source ? sourceName(source) : ""}第 ${r.index + 1} 行">定位</wa-button></td>
    </tr>`;
  });
  return `<section class="comb-detail">
    <h3>${source ? sourceName(source) : "频点范围"}</h3>
    <div>${combPlot(group, true)}</div>
    <table>
      <thead><tr><th>行</th><th>中心 ± 带宽</th><th>占用范围</th><th><span class="sr-only">操作</span></th></tr></thead>
      <tbody>${rows.join("")}</tbody>
    </table>
    ${ranges.length < total ? '<p>仅显示填写有效的频点</p>' : ""}
  </section>`;
}

export function createCombPreview(container) {
  container.innerHTML = `
    <div class="comb-heading">
      <strong>梳状谱预览</strong>
      <wa-button class="comb-expand" type="button" appearance="plain" size="s" variant="brand" aria-haspopup="dialog">
        <wa-icon src="./assets/icons/open-window.svg" slot="start" aria-hidden="true"></wa-icon>放大
      </wa-button>
    </div>
    <div class="comb-charts"></div>
    <p class="comb-note">中心频点 ± 带宽，端点可相接</p>`;
  const charts = container.querySelector(".comb-charts");
  const expand = container.querySelector(".comb-expand");
  const tidy = document.getElementById("tidy-comb");
  const dialog = document.createElement("wa-dialog");
  dialog.className = "comb-dialog";
  dialog.label = "梳状谱预览";
  document.body.append(dialog);
  let groups = [];
  let overlaps = [];
  let undo = null;
  let applying = false;

  tidy.addEventListener("click", (event) => {
    if (event.detail > 1 || applying || tidy.hidden || tidy.disabled) return;
    const changes = undo ?? planCombCleanup(groups);
    if (!changes) {
      tidy.textContent = "需手动调整";
      tidy.title = "未能在所选频段内消除所有重叠，已保留原值，请手动调整";
      tidy.setAttribute("aria-label", tidy.title);
      tidy.disabled = true;
      return;
    }
    if (!changes.length) return;
    undo = undo ? null : changes.map(({ row }) => ({ row, center: row.field.value }));
    for (const { row, center } of changes) row.field.value = String(center);
    // 整组写完只刷新一次，沿用手动编辑的校验和预览，不触发表单提交。
    applying = true;
    try {
      changes[0].row.field.dispatchEvent(new Event("input", { bubbles: true }));
    } finally {
      applying = false;
    }
  });

  expand.addEventListener("click", () => {
    dialog.innerHTML = `
      <div class="comb-legend">
        <span>中心频点</span><span>占用范围</span><span>重叠范围</span>
        <span>单位 MHz · 横轴为所选频段 · 端点可相接</span>
      </div>
      ${groups.map(largeChart).join("")}
      ${overlaps.map((o) => `<p class="comb-warning">${conflictText(o, groups.length > 1)}（${o.low}–${o.high} MHz）</p>`).join("")}`;
    dialog.querySelectorAll(".comb-detail").forEach((section, i) => {
      const bands = section.querySelectorAll(".comb-band");
      for (const button of section.querySelectorAll("[data-locate]")) {
        const band = bands[button.dataset.locate];
        const row = button.closest("tr");
        const { field } = groups[i].ranges[button.dataset.locate];
        for (const event of ["mouseenter", "mouseleave", "focusin", "focusout"]) {
          row.addEventListener(event, () => band.classList.toggle("is-current", row.matches(":hover, :focus-within")));
        }
        button.addEventListener("click", () => {
          // 等待对话框恢复触发按钮的焦点，再跳到表单行。
          dialog.addEventListener("wa-after-hide", () => setTimeout(() => focusField(field)), { once: true });
          dialog.open = false;
        });
      }
    });
    dialog.open = true;
  });

  function render(spectra) {
    const ranges = spectra.flatMap((s) => s.ranges);
    for (const { a, b } of overlaps) {
      for (const { field } of [a, b]) {
        field.removeAttribute("data-overlap");
        field.removeAttribute("aria-description");
        field.removeAttribute("title");
      }
    }
    overlaps = combOverlaps(ranges);
    // 下一次编辑或切换草稿即清除撤销记录，避免覆盖新输入。
    if (!applying) undo = null;
    tidy.hidden = !overlaps.length && !undo;
    tidy.disabled = false;
    tidy.textContent = undo ? "撤销整理" : "一键整理";
    tidy.title = undo ? `撤销对 ${undo.length} 个频点的调整` : "一键整理所选频段的重叠频点，保留其余频点和带宽";
    tidy.setAttribute("aria-label", undo ? `撤销整理，恢复 ${undo.length} 个频点` : "一键整理重叠频点");
    for (const overlap of overlaps) {
      for (const { field } of [overlap.a, overlap.b]) {
        const message = conflictText(overlap);
        field.dataset.overlap = "";
        field.title = field.title ? `${field.title}；${message}` : message;
        field.setAttribute("aria-description", field.title);
      }
    }
    groups = spectra.map((s) => ({
      ...s, overlaps: overlaps.filter(({ a, b }) => s.ranges.includes(a) || s.ranges.includes(b)),
    }));
    container.hidden = !groups.length;
    expand.disabled = !ranges.length;
    charts.innerHTML = groups.map(smallChart).join("");
  }

  function message() {
    if (!overlaps.length) return "";
    const first = overlaps[0];
    return conflictText(first, groups.length > 1) + (overlaps.length > 1 ? `，共 ${overlaps.length} 对` : "");
  }

  function validate() {
    if (!overlaps.length) return true;
    focusField(overlaps[0].b.field);
    return false;
  }
  return { render, message, validate };
}
