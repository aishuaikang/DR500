import assert from "node:assert/strict";
import test from "node:test";
import { integerError, noiseBandwidthError, frequencyError } from "../frontend/frequency-fields.js";
import { BANDWIDTH_OPTIONS, DEFAULT_BANDWIDTH, pastePoints, POINT_LIMIT } from "../frontend/point-editor.js";

test("噪声调频带宽至少 20 MHz，可覆盖整个通道", () => {
  const field = (value) => ({ value: String(value), min: 300, max: 1000 });
  const error = (start, stop) => noiseBandwidthError(field(start), field(stop));
  assert.match(error(750, 749), /不能小于/);
  for (const width of [0, 19]) {
    assert.equal(error(300, 300 + width), `当前 ${width} MHz，带宽至少 20 MHz`);
  }
  for (const width of [20, 21, 49, 50, 51, 100, 199, 200, 201, 400, 700]) {
    assert.equal(error(300, 300 + width), "");
  }
  assert.equal(error(980, 1000), "");
  assert.equal(error("", 950), "");
  assert.equal(error(750, 1000), "");
});

test("选中频段包括两端，同源的其他频段也不能越界", () => {
  for (const [min, max] of [[300,1000], [1000,2000], [2000,4000], [4000,8000], [300,999], [1000,1999], [2000,3999], [4000,5999], [6000,8000]]) {
    const check = (value) => integerError({ min, max, value });
    assert.equal(check(String(min)), "");
    assert.equal(check(String(max)), "");
    for (const value of [min - 1, max + 1, "", null, " ", "2e3", min + 0.1]) assert.ok(check(value));
  }
});

test("整千频段上界可作为截止频率，19 MHz或超出上界仍被拒绝", () => {
  for (const [min, max] of [[300, 1000], [1000, 2000], [2000, 4000], [4000, 8000]]) {
    const check = (start, value) => frequencyError({
      value, min, max, matches: (selector) => selector.includes(".noise-stop"),
      parentElement: { querySelector: () => ({ value: start, min, max }) },
    });
    assert.equal(check(min, max), "");
    assert.equal(check(max - 20, max), "");
    assert.match(check(max - 19, max), /带宽至少 20 MHz/);
    assert.match(check(max - 20, max + 1), /请填/);
  }
});

test("特殊波形按整千分界提示，边界频点需选择下一段，8000 MHz可用", () => {
  for (const [min, max, displayHighMHz] of [[300,999,1000],[1000,1999,2000],[2000,3999,4000],[4000,5999,6000]]) {
    const check = value => frequencyError({
      value,min,max,dataset:{displayHighMHz:String(displayHighMHz)},matches:selector=>selector.includes(".point-frequency"),
    });
    assert.equal(check(min), "");
    assert.equal(check(max), "");
    assert.equal(check(displayHighMHz), `请填 ${min} ≤ 频点 < ${displayHighMHz} MHz 的整数`);
  }
  const finalBand = {min:6000,max:8000,dataset:{displayHighMHz:"8000"},matches:selector=>selector.includes(".point-frequency")};
  assert.equal(frequencyError({...finalBand,value:8000}), "");
  assert.equal(frequencyError({...finalBand,value:8001}), "请填 6000–8000 MHz 的整数");
});

test("梳状谱只提供四档单侧带宽，默认 5 MHz，协议值不重排", () => {
  assert.deepEqual(BANDWIDTH_OPTIONS.map(({ mhz, value }) => [mhz, Number(value)]), [
    [2.5, 1], [5, 2], [20, 8], [40, 16],
  ]);
  assert.equal(DEFAULT_BANDWIDTH, "2");
});

test("多点只允许 2.5 和 5 MHz，20 和 40 MHz 仅限单点", () => {
  assert.deepEqual(BANDWIDTH_OPTIONS.filter((o) => !o.singleOnly).map((o) => o.mhz), [2.5, 5]);
});

test("旧档位不能通过批量粘贴扩散，保留原值等待重选", () => {
  for (const bandwidth of ["4", "6", "12"]) {
    const draft = [{ frequencyMHz: "1500", bandwidth }];
    assert.throws(() => pastePoints(draft, 0, "1500 1510"), /重新选择带宽/);
    assert.deepEqual(draft, [{ frequencyMHz: "1500", bandwidth }]);
  }
});

test("仅限单点的档位不允许批量粘贴，保留原有草稿", () => {
  for (const bandwidth of ["8", "16"]) {
    const first = { frequencyMHz: "6500", bandwidth };
    assert.throws(() => pastePoints([first], 0, "6500, 6510"), /只能设置一个频点/);
    assert.deepEqual(first, { frequencyMHz: "6500", bandwidth });
  }
});

test("先选 5 MHz 再粘贴四个频点，新增行沿用统一带宽", () => {
  const first = { frequencyMHz: "1500", bandwidth: "2" };
  const pasted = pastePoints([first], 0, "1500 1520 1530 1540");
  assert.deepEqual(pasted.map((p) => p.bandwidth), ["2", "2", "2", "2"]);
  assert.deepEqual(pasted.map((p) => p.frequencyMHz), ["1500", "1520", "1530", "1540"]);
});

test("批量粘贴保留混合带宽，新增行用默认档位，错误或数量过多不部分写入", () => {
  const first = { frequencyMHz: "6500", bandwidth: "1" };
  const second = { frequencyMHz: "6700", bandwidth: "2" };
  const points = [first, second];
  assert.deepEqual(pastePoints(points, 1, "6900，7000; 7100\n7200"), [
    first, { frequencyMHz: "6900", bandwidth: "2" },
    ...["7000", "7100", "7200"].map((frequencyMHz) => ({ frequencyMHz, bandwidth: "2" })),
  ]);
  assert.equal(pastePoints(points, 0, "6000"), null);
  const full = Array(POINT_LIMIT).fill("6500").join(",");
  assert.equal(pastePoints(points, 0, full).length, 5);
  assert.throws(() => pastePoints(points, 0, "6100,6200,6300,6400,6500,6600"), /最多 5 个频点/);
  assert.throws(() => pastePoints(points, 1, full), /最多/);
  assert.throws(() => pastePoints(points, 0, "6999, 7000.1"), /整数/);
  assert.deepEqual(points, [first, second]);
});
