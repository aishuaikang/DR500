import assert from "node:assert/strict";
import test from "node:test";
import { combOverlaps, planCombCleanup, spaceCombRanges } from "../frontend/comb-ranges.js";
import { combRanges } from "../frontend/point-editor.js";

const signal06 = { lowMHz: 4000, highMHz: 5999 };
const signal05 = { lowMHz: 6000, highMHz: 8000 };

function ranges(centers, widths, limits = signal06) {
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
  assert.deepEqual(adjusted(points, 5), points);
  const spread = adjusted(points, 20);
  assert.deepEqual(spread, [4500, 4540, 4580, 4620, 4660]);
  assert.deepEqual(adjusted(spread, 2.5), spread);
});

test("保留无冲突行和已有间距，不向后连锁推移", () => {
  assert.deepEqual(adjusted([4100, 4300, 4310, 4700, 5900], 20), [4100, 4300, 4340, 4700, 5900]);
  assert.deepEqual(adjusted([4500, 4510, 4560], 20), [4470, 4510, 4560]);
  assert.deepEqual(adjusted([4000, 4040, 4050, 4090, 5200], 20), [4000, 4040, 4130, 4090, 5200]);
});

test("逐点带宽按两行实际宽度错开，取整且保留原始行号", () => {
  assert.deepEqual(adjusted([4500, 4505, 4800], [2.5, 5, 5], signal06), [4500, 4508, 4800]);
  assert.deepEqual(adjusted([7000, 7005, 7300], [2.5, 5, 5], signal05), [7000, 7008, 7300]);
  assert.deepEqual(adjusted([7005, 7300, 7000], [5, 5, 2.5], signal05), [7005, 7300, 6997]);
  assert.deepEqual(adjusted([6100, 6100, 6250], [20, 20, 20], signal05), [6100, 6140, 6250]);
});

test("靠近频段上限可向左调整，不改写空白和越界行", () => {
  assert.deepEqual(adjusted([5970, 5999], 20), [5959, 5999]);
  assert.deepEqual(adjusted([4100, "", 4110, 8001], 20), [4100, "", 4140, 8001]);
});

test("另一信号源固定，边界重叠只改当前组，边界相接保留", () => {
  const high = ranges([6010], [5], signal05);
  const low = ranges([5999], 2.5);
  assert.deepEqual(adjusted([5959, 5999], 20, signal06, high), [5959, 5919]);
  assert.deepEqual(adjusted([6015], [20], signal05, low), [6022]);
  assert.deepEqual(adjusted([5985], 20, signal06, high), [5985]);
  assert.equal(low[0].center, 5999);
  assert.equal(high[0].center, 6010);
});

test("没有足够空位时不部分改写，保留原有重叠提示", () => {
  const limits = { ...signal06, highMHz: 4079 };
  assert.equal(spaceCombRanges(ranges([4000, 4001, 4002], 20, limits), limits).size, 0);
});

test("一键整理只改重叠的行，原始草稿可供撤销", () => {
  const a = ranges([4500, 4506, 4510, 4517, 4521], 2.5);
  const b = ranges([7000, 7005, 7013, 7021, 7029], [2.5, 2.5, 5, 2.5, 5], signal05);
  const groups = [{ ...signal06, ranges: a }, { ...signal05, ranges: b }];
  const original = structuredClone(groups);
  assert.deepEqual(planCombCleanup(groups), [{ row: a[2], center: 4511 }, { row: a[4], center: 4522 }]);
  assert.deepEqual(groups, original);
  assert.deepEqual(planCombCleanup([groups[1]]), []);
});

test("两组同时有冲突时一次整理，跨组冲突不重复移动两端", () => {
  const a = ranges([5980, 5984, 5999], 2.5);
  const b = ranges([6000, 6016, 6020], 2.5, signal05);
  const changes = planCombCleanup([{ ...signal06, ranges: a }, { ...signal05, ranges: b }]);
  assert.deepEqual(changes, [
    { row: a[1], center: 5985 }, { row: a[2], center: 5995 }, { row: b[2], center: 6021 },
  ]);
});

test("整理结果允许恰好 40 MHz，任一组超限或无法消除重叠时不返回部分结果", () => {
  const valid = { ...signal06, ranges: ranges([4500, 4510, 4520, 4525], 5) };
  const tooWide = { ...signal05, ranges: ranges([7000, 7010, 7020, 7030, 7040], 5, signal05) };
  const tight = { ...signal05, highMHz: 6008, ranges: ranges([6000, 6005], 5, signal05) };
  assert.deepEqual(planCombCleanup([valid]), [{ row: valid.ranges[3], center: 4530 }]);
  assert.equal(planCombCleanup([valid, tooWide]), null);
  assert.equal(planCombCleanup([valid, tight]), null);
});

test("只有主动整理才收拢超限的频点，保留带宽、原始行号和可撤销的原值", () => {
  const limits = { lowMHz: 1000, highMHz: 1999 };
  const rows = ranges([1520, 1500, 1530, 1540], 5, limits);
  const group = { ...limits, ranges: rows };
  const original = structuredClone(rows);
  assert.equal(planCombCleanup([group], { allowCompression: false }), null);
  assert.deepEqual(planCombCleanup([group]), [{ row: rows[1], center: 1510 }]);
  assert.deepEqual(rows, original);
});

test("单点允许超过 40 MHz，整理无需调整；增加第二点后才限制跨度", () => {
  for (const width of [20, 40]) {
    const rows = ranges([4500], width);
    assert.deepEqual(planCombCleanup([{ ...signal06, ranges: rows }]), []);
    assert.equal(planCombCleanup([{ ...signal06, ranges: ranges([4500, 4550], [width, 5]) }]), null);
    assert.equal(rows[0].width, width);
    assert.equal(rows[0].center, 4500);
  }
});
