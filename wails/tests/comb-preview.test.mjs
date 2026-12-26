import assert from "node:assert/strict";
import test from "node:test";
import { centerLabels, combOverlaps, combPlot } from "../frontend/comb-preview.js";
import { combSpan } from "../frontend/comb-ranges.js";
import { combRanges, nextPoint } from "../frontend/point-editor.js";

const signal05 = { lowMHz: 6000, highMHz: 8000 };
const signal06 = { lowMHz: 4000, highMHz: 5999 };
const draft = (rows) => ({
  points: rows.map(([center, width = "2"]) => ({ frequencyMHz: String(center), bandwidth: width })),
});
const evaluate = (rows) => combOverlaps(combRanges(draft(rows), signal05))
  .map(({ a, b, low, high }) => [a.index, b.index, low, high]);

test("梳状谱按最外侧两条边带计算总跨度，40 MHz 可用，超出 0.5 MHz 也要拦截", () => {
  const span = (rows) => combSpan(combRanges(draft(rows), { lowMHz: 1000, highMHz: 1999 }));
  assert.equal(span([[""]]), null);
  assert.deepEqual(span([[1500, "2"], [1520, "2"], [1530, "2"], [1540, "2"]]),
    { low: 1495, high: 1545, width: 50, exceeded: true });
  assert.deepEqual(span([[1520, "2"], [1530, "2"], [1500, "2"]]),
    { low: 1495, high: 1535, width: 40, exceeded: false });
  assert.deepEqual(span([[1533, "2"], [1500, "1"]]),
    { low: 1497.5, high: 1538, width: 40.5, exceeded: true });
  assert.equal(span([[1532, "2"], [1500, "1"]]).exceeded, false);
  assert.deepEqual(span([[1500, "8"]]), { low: 1480, high: 1520, width: 40, exceeded: false });
  for (const code of ["4", "6", "12"]) assert.equal(span([[1500, code]]), null);
  assert.deepEqual(span([[1500, "16"]]), { low: 1460, high: 1540, width: 80, exceeded: false });
});

test("小图和放大图的横轴固定为所选频段，增删频点和修改带宽不改变起止值", () => {
  for (const [source, band, rows] of [
    [6, signal06, [[4500], [4520], [4540], [4560], [4580]]],
    [5, signal05, [[7000]]],
    [5, signal05, [[7000, "16"], [7600, "16"]]],
    [5, signal05, [[""]]],
  ]) {
    const ranges = combRanges(draft(rows), band);
    for (const large of [false, true]) {
      const html = combPlot({ source, ...band, ranges, overlaps: [] }, large);
      const displayHighMHz = source === 6 ? 6000 : 8000;
      assert.ok(html.includes(`<span>${band.lowMHz}</span>MHz<span>${displayHighMHz}</span>`));
      if (source === 5 && ranges.length) assert.match(html, /left:50%">7000/);
    }
  }
  assert.doesNotMatch(combPlot({ ranges: [], overlaps: [] }, false), /comb-scale/);
});

test("梳状谱和梳状防御的整千横轴不会放行下一功放的中心频点", () => {
  for (const [lowMHz, highMHz, displayHighMHz] of [
    [300,999,1000],[1000,1999,2000],[2000,3999,4000],[4000,5999,6000],
  ]) {
    const band = {lowMHz,highMHz};
    const ranges = combRanges(draft([[highMHz], [displayHighMHz]]), band);
    assert.deepEqual(ranges.map(({center}) => center), [highMHz]);
    const html = combPlot({source:6,...band,ranges,overlaps:[]}, false);
    assert.match(html, new RegExp(`频段 ${lowMHz}–${displayHighMHz} MHz`));
    assert.ok(html.includes(`<span>${displayHighMHz}</span>`));
    const suggested = nextPoint(draft([[highMHz]]), band);
    assert.ok(!suggested.frequencyMHz || Number(suggested.frequencyMHz) < displayHighMHz);
  }
});

test("边界频点在横轴两端，超出频段的部分仅在图上裁切，保留原始占用范围", () => {
  const ranges = combRanges(draft([[6000], [8000]]), signal05);
  const overlap = { a: ranges[0], b: ranges[1], low: 5998, high: 6005 };
  const outside = { ...overlap, low: 5990, high: 5995 };
  const html = combPlot({ source: 5, ...signal05, ranges, overlaps: [overlap, outside] }, true);
  assert.match(html, /left:0%">6000/);
  assert.match(html, /left:100%">8000/);
  assert.match(html, /5995–6005 MHz/);
  assert.match(html, /7995–8005 MHz/);
  assert.equal(html.match(/class="comb-overlap"/g).length, 1);
  assert.match(html, /--start:0%;width:0.25%/);
});

test("中心 ± 显示带宽，单点和边界相接允许，正长度交集精确到 0.5 MHz", () => {
  assert.deepEqual(combRanges(draft([[7000]]), signal05), [
    { index: 0, center: 7000, width: 5, low: 6995, high: 7005 },
  ]);
  assert.deepEqual(evaluate([[7010], [7000]]), []);
  assert.deepEqual(evaluate([[7000], [7005]]), [[0, 1, 7000, 7005]]);
  assert.deepEqual(evaluate([[7000, "1"], [7005, "1"]]), []);
  assert.deepEqual(evaluate([[7000, "1"], [7007]]), [[0, 1, 7002, 7002.5]]);
  assert.deepEqual(evaluate([[7000, "1"], [7008]]), []);
});

test("重复、完全包含和乱序频点均按原始行号逐对检查", () => {
  assert.deepEqual(evaluate([[7000], [7400], [7000, "2"], [6999, "1"]]), [
    [0, 2, 6995, 7005], [0, 3, 6996.5, 7001.5], [2, 3, 6996.5, 7001.5],
  ]);
  assert.equal(evaluate(Array(5).fill([7000])).length, 10);
});

test("未填、越界、非整数与无效带宽不产生伪区间，其余行不重编号", () => {
  for (const row of [[""], [5999], [8001], ["7000.5"], ["7e3"], [7000, ""], [7000, "4"], [7000, "6"], [7000, "12"]]) {
    assert.deepEqual(evaluate([[7000], row, [7001]]), [[0, 2, 6996, 7005]]);
  }
  assert.deepEqual(evaluate([[6000], [8000]]), []);
});

test("两路逐行使用各自带宽，边界相接允许，任一行加宽后检测重叠", () => {
  for (const [band, center] of [[signal05, 7000], [signal06, 4500]]) {
    const value = draft([[center, "1"], [center + 5, "1"], [center + 13, "2"]]);
    const ranges = combRanges(value, band);
    assert.deepEqual(ranges.map(({ width }) => width), [2.5, 2.5, 5]);
    assert.deepEqual(combOverlaps(ranges), []);
    value.points[0].bandwidth = "2";
    const overlaps = combOverlaps(combRanges(value, band));
    assert.deepEqual(overlaps.map(({ a, b }) => [a.index, b.index]), [[0, 1]]);
  }
});

test("两路的旧草稿均按单侧带宽预览，不将 40 MHz 折半或覆盖其他行", () => {
  for (const [band, center] of [[signal05, 7000], [signal06, 4500]]) {
    const value = draft([[center, "16"], [center + 40, "2"]]);
    const original = structuredClone(value);
    const ranges = combRanges(value, band);
    assert.deepEqual(ranges.map(({ width }) => width), [40, 5]);
    assert.equal(combSpan(ranges).width, 85);
    assert.equal(combSpan(ranges).exceeded, true);
    assert.equal(combSpan(ranges.slice(0, 1)).exceeded, false);
    assert.equal(nextPoint(value, band).frequencyMHz, "");
    assert.deepEqual(value, original);
  }
});

test("新增行优先沿用带宽，利用中间空隙或左侧空间，放不下时不生成超限频点", () => {
  for (const [value, band, expected] of [
    [draft([[7000]]), signal05, "7010"],
    [draft([[7000, "1"]]), signal05, "7005"],
    [draft([[7000, "1"], [7008, "2"]]), signal05, "7018"],
    [draft([[7000, "2"], [7020, "2"], [7030, "2"]]), signal05, "7010"],
    [draft([[7000, "1"], [7005, "1"], [7010, "1"], [7015, "1"], [7020, "1"]]), signal05, ""],
    [draft([[7000], [7010], [7020], [7030]]), signal05, ""],
    [draft([[7100, "12"], [7000]]), signal05, ""],
    [draft([[4500, "16"]]), signal06, ""],
    [draft([[5990, "8"]]), signal06, ""],
    [draft([[""]]), signal05, ""],
    [draft([[7995]]), signal05, "7985"],
  ]) assert.equal(nextPoint(value, band).frequencyMHz, expected);
  for (const code of ["4", "6", "12"]) {
    assert.deepEqual(nextPoint(draft([[7000, code]]), signal05), { frequencyMHz: "", bandwidth: "2" });
  }
  assert.deepEqual(nextPoint(draft([[7000, "8"]]), signal05), { frequencyMHz: "", bandwidth: "8" });
  assert.deepEqual(nextPoint(draft([[7000, "16"]]), signal05), { frequencyMHz: "", bandwidth: "16" });
});

test("合并挤在一起的中心标签，保留实际坐标和原始顺序", () => {
  const points = [{ center: 7500, x: 88 }, { center: 7000, x: 10 }, { center: 7001, x: 11 }];
  const labels = centerLabels(points, 19);
  assert.deepEqual(labels.map(({ text, x }) => [text, x]), [["2 点", 10.5], ["7500", 88]]);
  assert.equal(points[0].center, 7500);
});
