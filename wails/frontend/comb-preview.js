import { focusField } from "./frequency-fields.js";
import { sourceName, specialBandDisplayHighMHz } from "./output-bands.js";
import { MAX_COMB_SPAN_MHZ, combOverlaps, combSpan, planCombCleanup } from "./comb-ranges.js";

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

export function combPlot({ source, lowMHz: low, highMHz, displayHighMHz, ranges, overlaps }, large) {
  if (!source) return '<p class="comb-empty">填写有效的首行频点后显示频段</p>';
  const high = displayHighMHz ?? specialBandDisplayHighMHz({ source, highMHz });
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

function spanEdge(row, span) {
  if (!span?.exceeded) return "";
  if (row.low === span.low) return `左边界 ${span.low} MHz`;
  if (row.high === span.high) return `右边界 ${span.high} MHz`;
  return "";
}

function spanSummary({ span, total, ranges, overlaps }) {
  if (!span) return '<p class="comb-empty">补全频点和带宽后显示总跨度</p>';
  if (total === 1) {
    return `<div class="comb-usage">
      <div class="comb-caption"><strong>单点占用 ${span.width} MHz</strong><span>${span.low}–${span.high} MHz</span></div>
    </div>`;
  }
  const remaining = MAX_COMB_SPAN_MHZ - span.width;
  const status = span.exceeded ? `超出 ${-remaining} MHz` :
    overlaps.length ? `${overlaps.length} 对重叠` :
    ranges.length < total ? `${total - ranges.length} 行待完善` :
    remaining ? `剩余 ${remaining} MHz` : "已达上限";
  const scale = Math.max(MAX_COMB_SPAN_MHZ, span.width);
  return `<div class="comb-usage">
    <div class="comb-caption">
      <strong>总跨度 ${span.width} MHz</strong>
      <span data-tone="${span.exceeded || overlaps.length ? "error" : "neutral"}">${status}</span>
    </div>
    <div class="comb-meter" aria-hidden="true" style="--used:${100 * Math.min(span.width, MAX_COMB_SPAN_MHZ) / scale}%;--end:${100 * span.width / scale}%"></div>
    <div class="comb-caption"><span>${span.low}–${span.high} MHz</span><span>上限 ${MAX_COMB_SPAN_MHZ} MHz</span></div>
  </div>`;
}

function smallChart(group) {
  return `<section>
    ${spanSummary(group)}
    ${combPlot(group, false)}
  </section>`;
}

function largeChart(group) {
  const { source, ranges, total, overlaps, span } = group;
  const caption = total === 1 ? `单点占用 ${span?.width} MHz` :
    `总跨度 ${span?.width} MHz（上限 ${MAX_COMB_SPAN_MHZ} MHz）`;
  const rows = ranges.map((r, index) => {
    const conflict = spanEdge(r, span) || overlaps.some(({ a, b }) => a === r || b === r);
    return `<tr${conflict ? ' data-tone="error"' : ""}>
      <th scope="row">${r.index + 1}</th><td>${r.center} ± ${r.width}</td><td>${r.low}–${r.high}</td>
      <td><wa-button type="button" size="s" variant="brand" appearance="plain" data-locate="${index}"
        aria-label="定位到${source ? sourceName(source) : ""}第 ${r.index + 1} 行">定位</wa-button></td>
    </tr>`;
  });
  return `<section class="comb-detail">
    <h3>${source ? sourceName(source) : "频点范围"}
      ${span ? `<span data-tone="${span.exceeded ? "error" : "neutral"}"> · ${span.low}–${span.high} MHz · ${caption}</span>` : ""}
    </h3>
    <div>${combPlot(group, true)}</div>
    <table>
      <thead><tr><th>行</th><th>中心 ± 单侧带宽</th><th>占用范围</th><th><span class="sr-only">操作</span></th></tr></thead>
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
    <div class="comb-charts"></div>`;
  const charts = container.querySelector(".comb-charts");
  const expand = container.querySelector(".comb-expand");
  const tidy = document.getElementById("tidy-comb");
  const dialog = document.createElement("wa-dialog");
  dialog.className = "comb-dialog";
  dialog.label = "梳状谱预览";
  document.body.append(dialog);
  let groups = [];
  let overlaps = [];
  let overLimit;
  let incomplete;
  let proposal = null;
  let undo = null;
  let applying = false;

  tidy.addEventListener("click", (event) => {
    if (event.detail > 1 || applying || tidy.hidden || tidy.disabled) return;
    const changes = undo ?? proposal;
    if (!changes?.length) return;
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

  function updateCleanup() {
    if (!applying) undo = null;
    proposal = !incomplete && (overLimit || overlaps.length) ? planCombCleanup(groups) : null;
    tidy.hidden = !proposal?.length && !undo;
    if (tidy.hidden) return;
    tidy.textContent = undo ? "撤销整理" : "一键整理";
    tidy.title = undo ? `恢复原来的 ${undo.length} 个频点` :
      proposal.map(({ row, center }) => `第 ${row.index + 1} 行 ${row.center} → ${center} MHz`).join("，");
    tidy.setAttribute("aria-label", `${tidy.textContent}，${tidy.title}`);
  }

  function render(spectra) {
    const ranges = spectra.flatMap((s) => s.ranges);
    for (const { field } of groups.flatMap((g) => g.ranges)) {
      field.removeAttribute("data-overlap");
      field.removeAttribute("data-span-edge");
      field.removeAttribute("aria-description");
      field.removeAttribute("title");
    }
    overlaps = combOverlaps(ranges);
    groups = spectra.map((s) => ({
      ...s, span: combSpan(s.ranges, s.total),
      overlaps: overlaps.filter(({ a, b }) => s.ranges.includes(a) || s.ranges.includes(b)),
    }));
    overLimit = groups.find((group) => group.span?.exceeded);
    incomplete = groups.find((group) => group.incomplete)?.incomplete;
    for (const group of groups) {
      for (const row of group.ranges) {
        const edge = spanEdge(row, group.span);
        const conflicts = group.overlaps.filter(({ a, b }) => a === row || b === row);
        if (!edge && !conflicts.length) continue;
        if (edge) row.field.dataset.spanEdge = "";
        if (conflicts.length) row.field.dataset.overlap = "";
        row.field.title = [edge, ...conflicts.map((o) => conflictText(o))].filter(Boolean).join("；");
        row.field.setAttribute("aria-description", row.field.title);
      }
    }
    updateCleanup();
    container.hidden = !groups.length;
    expand.disabled = !ranges.length;
    charts.innerHTML = groups.map(smallChart).join("");
  }

  function message() {
    if (incomplete) return incomplete.message;
    if (!overLimit && !overlaps.length) return "";
    let reason;
    if (overLimit) {
      const { low, high, width } = overLimit.span;
      reason = `${low}–${high} MHz，总跨度 ${width} MHz，超过 ${MAX_COMB_SPAN_MHZ} MHz`;
    } else {
      reason = conflictText(overlaps[0], groups.length > 1) + (overlaps.length > 1 ? `，共 ${overlaps.length} 对` : "");
    }
    if (!proposal?.length) return `${reason}。请减小带宽或减少频点`;
    if (proposal.length > 1) return `${reason}。可调整 ${proposal.length} 个频点，带宽不变`;
    const { row, center } = proposal[0];
    return `${reason}。可将第 ${row.index + 1} 行调至 ${center} MHz`;
  }

  function validate() {
    const invalid = incomplete ?? overlaps[0]?.b ?? overLimit?.ranges.find((r) => r.high === overLimit.span.high);
    if (!invalid) return true;
    focusField(invalid.field);
    return false;
  }
  return { render, message, validate };
}
