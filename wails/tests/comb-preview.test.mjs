import assert from "node:assert/strict";
import test from "node:test";
import { centerLabels, combOverlaps, combPlot } from "../frontend/comb-preview.js";
import { combRanges, nextPoint, syncPointBandwidths } from "../frontend/point-editor.js";

const signal05 = { lowMHz: 6000, highMHz: 8000 };
const signal06 = { lowMHz: 4000, highMHz: 5999 };
const draft = (rows) => ({
  points: rows.map(([center, width = "4"]) => ({ frequencyMHz: String(center), bandwidth: width })),
});
const evaluate = (rows) => combOverlaps(combRanges(draft(rows), signal05))
  .map(({ a, b, low, high }) => [a.index, b.index, low, high]);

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
      assert.ok(html.includes(`<span>${band.lowMHz}</span>MHz<span>${band.highMHz}</span>`));
      if (source === 5 && ranges.length) assert.match(html, /left:50%">7000/);
    }
  }
  assert.doesNotMatch(combPlot({ ranges: [], overlaps: [] }, false), /comb-scale/);
});

test("边界频点在横轴两端，超出频段的部分仅在图上裁切，保留原始占用范围", () => {
  const ranges = combRanges(draft([[6000], [8000]]), signal05);
  const overlap = { a: ranges[0], b: ranges[1], low: 5998, high: 6005 };
  const outside = { ...overlap, low: 5990, high: 5995 };
  const html = combPlot({ source: 5, ...signal05, ranges, overlaps: [overlap, outside] }, true);
  assert.match(html, /left:0%">6000/);
  assert.match(html, /left:100%">8000/);
  assert.match(html, /5990–6010 MHz/);
  assert.match(html, /7990–8010 MHz/);
  assert.equal(html.match(/class="comb-overlap"/g).length, 1);
  assert.match(html, /--start:0%;width:0.25%/);
});

test("中心 ± 显示带宽，单点和边界相接允许，正长度交集精确到 0.5 MHz", () => {
  assert.deepEqual(combRanges(draft([[7000]]), signal05), [
    { index: 0, center: 7000, width: 10, low: 6990, high: 7010 },
  ]);
  assert.deepEqual(evaluate([[7020], [7000]]), []);
  assert.deepEqual(evaluate([[7000], [7015]]), [[0, 1, 7005, 7010]]);
  assert.deepEqual(evaluate([[7000, "1"], [7005, "1"]]), []);
  assert.deepEqual(evaluate([[7000, "1"], [7012]]), [[0, 1, 7002, 7002.5]]);
  assert.deepEqual(evaluate([[7000, "1"], [7013]]), []);
});

test("重复、完全包含和乱序频点均按原始行号逐对检查", () => {
  assert.deepEqual(evaluate([[7000], [7400], [7000, "2"], [6999, "1"]]), [
    [0, 2, 6995, 7005], [0, 3, 6996.5, 7001.5], [2, 3, 6996.5, 7001.5],
  ]);
  assert.equal(evaluate(Array(5).fill([7000])).length, 10);
});

test("未填、越界、非整数与无效带宽不产生伪区间，其余行不重编号", () => {
  for (const row of [[""], [5999], [8001], ["7000.5"], ["7e3"], [7000, ""]]) {
    assert.deepEqual(evaluate([[7000], row, [7001]]), [[0, 2, 6991, 7010]]);
  }
  assert.deepEqual(evaluate([[6000], [8000]]), []);
});

test("两路逐行使用各自带宽，边界相接允许，任一行加宽后检测重叠", () => {
  for (const [band, center] of [[signal05, 7000], [signal06, 4500]]) {
    const value = draft([[center, "2"], [center + 15, "4"], [center + 55, "12"]]);
    const ranges = combRanges(value, band);
    assert.deepEqual(ranges.map(({ width }) => width), [5, 10, 30]);
    assert.deepEqual(combOverlaps(ranges), []);
    value.points[0].bandwidth = "6";
    const overlaps = combOverlaps(combRanges(value, band));
    assert.deepEqual(overlaps.map(({ a, b }) => [a.index, b.index]), [[0, 1]]);
  }
});

test("两路整组档位同步预览和新增行，退出后可逐点编辑", () => {
  for (const [band, center] of [[signal05, 7000], [signal06, 4500]]) {
    const value = draft([[center], [center + 40]]);
    function change(index, bandwidth, widths) {
      value.points[index].bandwidth = bandwidth;
      value.points = syncPointBandwidths(value.points, index);
      const ranges = combRanges(value, band);
      assert.deepEqual(ranges.map(({ width }) => width), widths);
      return combOverlaps(ranges).length;
    }
    assert.equal(change(1, "8", [20, 20]), 0);
    assert.equal(nextPoint(value, band).bandwidth, "8");
    assert.equal(change(0, "16", [40, 40]), 1);
    assert.equal(nextPoint(value, band).bandwidth, "16");
    assert.equal(change(1, "6", [15, 15]), 0);
    assert.equal(change(0, "2", [5, 15]), 0);
  }
});

test("新增行避开已有区间，保留整组档位，超出本段或草稿未填时留空", () => {
  for (const [value, band, expected] of [
    [draft([[7000]]), signal05, "7020"],
    [draft([[7000, "1"]]), signal05, "7013"],
    [draft([[7100, "12"], [7000]]), signal05, "7140"],
    [draft([[4500, "16"]]), signal06, "4580"],
    [draft([[5990, "8"]]), signal06, ""],
    [draft([[""]]), signal05, ""],
    [draft([[7990]]), signal05, ""],
  ]) assert.equal(nextPoint(value, band).frequencyMHz, expected);
  assert.deepEqual(nextPoint(draft([[7000, "8"]]), signal05), { frequencyMHz: "7040", bandwidth: "8" });
  assert.deepEqual(nextPoint(draft([[7000, "16"]]), signal05), { frequencyMHz: "7080", bandwidth: "16" });
});

test("合并挤在一起的中心标签，保留实际坐标和原始顺序", () => {
  const points = [{ center: 7500, x: 88 }, { center: 7000, x: 10 }, { center: 7001, x: 11 }];
  const labels = centerLabels(points, 19);
  assert.deepEqual(labels.map(({ text, x }) => [text, x]), [["2 点", 10.5], ["7500", 88]]);
  assert.equal(points[0].center, 7500);
});
