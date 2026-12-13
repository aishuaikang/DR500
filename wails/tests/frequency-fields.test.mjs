import assert from "node:assert/strict";
import test from "node:test";
import { integerError, noiseBandwidthError, frequencyError } from "../frontend/frequency-fields.js";
import { BANDWIDTH_OPTIONS, DEFAULT_BANDWIDTH, pastePoints, POINT_LIMIT, syncPointBandwidths } from "../frontend/point-editor.js";

test("噪声调频带宽至少 50 MHz，可覆盖整个通道", () => {
  const field = (value) => ({ value: String(value), min: 300, max: 999 });
  const error = (start, stop) => noiseBandwidthError(field(start), field(stop));
  assert.match(error(750, 749), /不能小于/);
  for (const width of [0, 49]) {
    assert.equal(error(300, 300 + width), `当前 ${width} MHz，带宽至少 50 MHz`);
  }
  for (const width of [50, 51, 100, 199, 200, 201, 400, 699]) {
    assert.equal(error(300, 300 + width), "");
  }
  assert.equal(error(799, 999), "");
  assert.equal(error("", 950), "");
  assert.equal(error(750, 1000), "");
});

test("选中频段包括两端，同源的其他频段也不能越界", () => {
  for (const [min, max] of [[300,999], [1000,1999], [2000,3999], [4000,5999], [6000,8000], [4000,8000]]) {
    const check = (value) => integerError({ min, max, value });
    assert.equal(check(String(min)), "");
    assert.equal(check(String(max)), "");
    for (const value of [min - 1, max + 1, "", null, " ", "2e3", min + 0.1]) assert.ok(check(value));
  }
});

test("取消带宽上限后，噪声调频截止频率仍不能越过通道边界", () => {
  for (const [min, max] of [[300, 999], [1000, 1999], [2000, 3999], [4000, 8000]]) {
    const check = (value) => frequencyError({
      value, min, max, matches: (selector) => selector.includes(".noise-stop"),
      parentElement: { querySelector: () => ({ value: min, min, max }) },
    });
    assert.equal(check(max), "");
    assert.match(check(max + 1), /请填/);
  }
});

test("带宽档位按文档换算，初始选择为 10 MHz", () => {
  assert.deepEqual(BANDWIDTH_OPTIONS.map(({ mhz, value }) => [mhz, Number(value)]), [
    [2.5, 1], [5, 2], [10, 4], [15, 6], [20, 8], [30, 12], [40, 16],
  ]);
  assert.equal(DEFAULT_BANDWIDTH, "4");
});

test("梳状谱任一行选择 20 或 40 MHz 时整组同步，切回普通档后可以逐行修改", () => {
  const frequencies = ["6500", "6600", "6700"];
  const draft = (widths) => frequencies.map((frequencyMHz, i) => ({ frequencyMHz, bandwidth: widths[i] }));
  let points = draft(["1", "4", "12"]);
  function change(index, bandwidth, expected) {
    points[index] = { ...points[index], bandwidth };
    points = syncPointBandwidths(points, index);
    assert.deepEqual(points, draft(expected));
  }
  change(1, "8", ["8", "8", "8"]);
  change(2, "16", ["16", "16", "16"]);
  change(0, "8", ["8", "8", "8"]);
  change(2, "6", ["6", "6", "6"]);
  change(0, "1", ["1", "6", "6"]);
  change(1, "12", ["1", "12", "6"]);
});

test("整组带宽在新增、粘贴和恢复草稿时保持一致，不改动原列表", () => {
  for (const bandwidth of ["8", "16"]) {
    const first = { frequencyMHz: "6500", bandwidth };
    const added = { frequencyMHz: "6600", bandwidth: DEFAULT_BANDWIDTH };
    const points = syncPointBandwidths([first, added]);
    assert.deepEqual(points, [first, { ...added, bandwidth }]);
    assert.equal(added.bandwidth, DEFAULT_BANDWIDTH);
    const pasted = pastePoints(points, 1, "6700, 6800, 6900, 7000");
    assert.deepEqual(pasted.map((point) => point.bandwidth), Array(POINT_LIMIT).fill(bandwidth));
    assert.deepEqual(syncPointBandwidths(pasted), pasted);
  }
});

test("批量粘贴保留普通带宽，新增行用默认档位，错误或数量过多不部分写入", () => {
  const first = { frequencyMHz: "6500", bandwidth: "1" };
  const second = { frequencyMHz: "6700", bandwidth: "12" };
  const points = [first, second];
  assert.deepEqual(pastePoints(points, 1, "6900，7000; 7100\n7200"), [
    first, { frequencyMHz: "6900", bandwidth: "12" },
    ...["7000", "7100", "7200"].map((frequencyMHz) => ({ frequencyMHz, bandwidth: "4" })),
  ]);
  assert.equal(pastePoints(points, 0, "6000"), null);
  const full = Array(POINT_LIMIT).fill("6500").join(",");
  assert.equal(pastePoints(points, 0, full).length, 5);
  assert.throws(() => pastePoints(points, 0, "6100,6200,6300,6400,6500,6600"), /最多 5 个频点/);
  assert.throws(() => pastePoints(points, 1, full), /最多/);
  assert.throws(() => pastePoints(points, 0, "6999, 7000.1"), /整数/);
  assert.deepEqual(points, [first, second]);
});
