import assert from "node:assert/strict";
import test from "node:test";
import { combOverlaps, planCombCleanup, spaceCombRanges } from "../frontend/comb-ranges.js";
import { combRanges } from "../frontend/point-editor.js";

const signal06 = { lowMHz: 4000, highMHz: 5999 };
const signal05 = { lowMHz: 6000, highMHz: 8000 };

function ranges(centers, widths = 40, limits = signal06) {
  const individual = Array.isArray(widths);
  const points = centers.map((center, index) => ({
    frequencyMHz: String(center), bandwidth: String((individual ? widths[index] : widths) / 2.5),
  }));
  return combRanges({ points }, limits);
}

function adjusted(centers, widths, limits = signal06, others = []) {
  const rows = ranges(centers, widths, limits);
  const changes = spaceCombRanges(rows, limits, others);
  const next = centers.map((value, index) => changes.get(index) ?? value);
  const result = ranges(next, widths, limits);
  assert.equal(result.length, rows.length);
  assert.deepEqual(combOverlaps([...result, ...others]), []);
  assert.equal(spaceCombRanges(result, limits, others).size, 0);
  return next;
}

test("整组带宽变大仅错开重叠行，切回窄带宽不收拢", () => {
  const points = [4500, 4520, 4540, 4560, 4580];
  assert.deepEqual(adjusted(points, 2.5), points);
  assert.deepEqual(adjusted(points, 10), points);
  const spread = adjusted(points, 40);
  assert.deepEqual(spread, [4500, 4580, 4660, 4740, 4820]);
  assert.deepEqual(adjusted(spread, 2.5), spread);
});

test("保留无冲突行和已有间距，不向后连锁推移", () => {
  assert.deepEqual(adjusted([4100, 4300, 4310, 4700, 5900], 40), [4100, 4300, 4380, 4700, 5900]);
  assert.deepEqual(adjusted([4500, 4510, 4610], 40), [4430, 4510, 4610]);
  assert.deepEqual(adjusted([4000, 4080, 4090, 4170, 5200], 40), [4000, 4080, 4250, 4170, 5200]);
});

test("逐点带宽按两行实际宽度错开，取整且保留原始行号", () => {
  assert.deepEqual(adjusted([4500, 4505, 4800], [2.5, 10, 5], signal06), [4500, 4513, 4800]);
  assert.deepEqual(adjusted([7000, 7005, 7300], [2.5, 10, 5], signal05), [7000, 7013, 7300]);
  assert.deepEqual(adjusted([7005, 7300, 7000], [10, 5, 2.5], signal05), [7005, 7300, 6992]);
  assert.deepEqual(adjusted([6100, 6100, 6250], [20, 20, 20], signal05), [6100, 6140, 6250]);
});

test("靠近频段上限可向左调整，不改写空白和越界行", () => {
  assert.deepEqual(adjusted([5970, 5999], 40), [5919, 5999]);
  assert.deepEqual(adjusted([4100, "", 4110, 8001], 20), [4100, "", 4140, 8001]);
});

test("另一信号源固定，边界重叠只改当前组，边界相接保留", () => {
  const high = ranges([6015], [10], signal05);
  const low = ranges([5999], 2.5);
  assert.deepEqual(adjusted([5919, 5999], 40, signal06, high), [5919, 5839]);
  assert.deepEqual(adjusted([6015], [40], signal05, low), [6042]);
  assert.deepEqual(adjusted([5965], 40, signal06, high), [5965]);
  assert.equal(low[0].center, 5999);
  assert.equal(high[0].center, 6015);
});

test("没有足够空位时不部分改写，保留原有重叠提示", () => {
  const limits = { ...signal06, highMHz: 4090 };
  assert.equal(spaceCombRanges(ranges([4000, 4001, 4002], 40, limits), limits).size, 0);
});

test("一键整理只改重叠的行，原始草稿可供撤销", () => {
  const a = ranges([4500, 4585, 4663, 4748, 4826]);
  const b = ranges([7000, 7080, 7160, 7240, 7320], [2.5, 15, 30, 10, 30], signal05);
  const groups = [{ ...signal06, ranges: a }, { ...signal05, ranges: b }];
  const original = structuredClone(groups);
  assert.deepEqual(planCombCleanup(groups), [{ row: a[2], center: 4665 }, { row: a[4], center: 4828 }]);
  assert.deepEqual(groups, original);
  assert.deepEqual(planCombCleanup([groups[1]]), []);
});

test("两组同时有冲突时一次整理，跨组冲突不重复移动两端", () => {
  const a = ranges([4500, 4510, 5999], 10);
  const b = ranges([6000, 7000, 7005], [10, 10, 2.5], signal05);
  const changes = planCombCleanup([{ ...signal06, ranges: a }, { ...signal05, ranges: b }]);
  assert.deepEqual(changes, [
    { row: a[1], center: 4520 }, { row: a[2], center: 5980 }, { row: b[2], center: 7013 },
  ]);
});

test("任一组无法消除重叠时不返回部分结果", () => {
  const valid = { ...signal06, ranges: ranges([4500, 4510]) };
  const tight = { ...signal05, highMHz: 6010, ranges: ranges([6000, 6005], [10, 10], signal05) };
  assert.equal(planCombCleanup([valid, tight]), null);
});
