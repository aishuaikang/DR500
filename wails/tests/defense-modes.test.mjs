import assert from "node:assert/strict";
import test from "node:test";
import { aimedNoiseRange, DEFENSE_MODES, DEFENSE_NOISE_PRESETS } from "../frontend/defense-modes.js";

const noiseBands = Object.freeze([[70, 1000], [1000, 2000], [2000, 4000], [4000, 8000]]
  .map(([lowMHz, highMHz], index) => Object.freeze({ source: index + 1, lowMHz, highMHz })));

test("四种模式复用现有波形，预设频段与截图一致", () => {
  assert.deepEqual(DEFENSE_MODES, [
    { id: "aimed", label: "定频瞄准防御", waveform: 52 },
    { id: "barrage", label: "宽带拦阻防御", waveform: 52 },
    { id: "sweep", label: "扫频防御", waveform: 52 },
    { id: "comb", label: "梳状防御", waveform: 40 },
  ]);
  assert.deepEqual(DEFENSE_NOISE_PRESETS, [
    { source: 1, startMHz: 860, stopMHz: 915 },
    { source: 2, startMHz: 1550, stopMHz: 1650 },
    { source: 3, startMHz: 2400, stopMHz: 2485 },
    { source: 4, startMHz: 5725, stopMHz: 5850 },
  ]);
});

test("普通中心频点按所属信号源取前后各 40 MHz", () => {
  for (const [center, source, startMHz, stopMHz] of [
    [900, 1, 860, 940],
    [1600, 2, 1560, 1640],
    [2450, 3, 2410, 2490],
    [5800, 4, 5760, 5840],
  ]) {
    assert.deepEqual(aimedNoiseRange(noiseBands, center), { source, startMHz, stopMHz }, String(center));
    assert.deepEqual(aimedNoiseRange(noiseBands, ` ${center} `), { source, startMHz, stopMHz }, `字符串 ${center}`);
  }
});

test("每个信号源的边界及距边界 40 MHz 处均保持 80 MHz 总带宽", () => {
  for (const [center, source, startMHz, stopMHz] of [
    [70, 1, 70, 150], [109, 1, 70, 150], [110, 1, 70, 150], [111, 1, 71, 151],
    [299, 1, 259, 339], [300, 1, 260, 340],
    [959, 1, 919, 999], [960, 1, 920, 1000], [995, 1, 920, 1000], [999, 1, 920, 1000],
    [1000, 2, 1000, 1080], [1040, 2, 1000, 1080], [1041, 2, 1001, 1081],
    [1959, 2, 1919, 1999], [1960, 2, 1920, 2000], [1999, 2, 1920, 2000],
    [2000, 3, 2000, 2080], [2040, 3, 2000, 2080],
    [3959, 3, 3919, 3999], [3960, 3, 3920, 4000], [3999, 3, 3920, 4000],
    [4000, 4, 4000, 4080], [4040, 4, 4000, 4080],
    [7960, 4, 7920, 8000], [8000, 4, 7920, 8000],
  ]) {
    assert.deepEqual(aimedNoiseRange(noiseBands, String(center)), { source, startMHz, stopMHz }, String(center));
  }
});

test("覆盖全部整数频点：路由正确、带宽固定、不越界且包含输入中心", () => {
  for (let center = 70; center <= 8000; center++) {
    const source = center < 1000 ? 1 : center < 2000 ? 2 : center < 4000 ? 3 : 4;
    const band = noiseBands[source - 1];
    const range = aimedNoiseRange(noiseBands, center);
    assert.equal(range.source, band.source, String(center));
    assert.equal(range.stopMHz - range.startMHz, 80, String(center));
    assert.ok(range.startMHz >= band.lowMHz && range.stopMHz <= band.highMHz, String(center));
    assert.ok(range.startMHz <= center && center <= range.stopMHz, String(center));
    if (center - band.lowMHz >= 40 && band.highMHz - center >= 40) {
      assert.equal(center - range.startMHz, 40, String(center));
      assert.equal(range.stopMHz - center, 40, String(center));
    }
  }
});

test("共享分界点归下一信号源，输入顺序不改变归属", () => {
  const reversed = [...noiseBands].reverse();
  for (const [center, source] of [[1000, 2], [2000, 3], [4000, 4]]) {
    const expected = { source, startMHz:center, stopMHz:center + 80 };
    assert.deepEqual(aimedNoiseRange(noiseBands, center), expected);
    assert.deepEqual(aimedNoiseRange(reversed, center), expected);
  }
  assert.deepEqual(reversed.map(band => band.source), [4, 3, 2, 1]);
});

test("空值、小数、非数字及超出信号源范围的中心频点都不能生成设置", () => {
  for (const input of ["", " ", null, undefined]) {
    assert.throws(() => aimedNoiseRange(noiseBands, input), /请填写中心频点/, String(input));
  }
  for (const input of ["900.5", 900.5, "900.0", "abc", "900MHz", "1e3", "0x1000", "+300", "-300", NaN, Infinity, true, [900], {}, Number.MAX_SAFE_INTEGER + 1]) {
    assert.throws(() => aimedNoiseRange(noiseBands, input), /中心频点需为 MHz 整数/, String(input));
  }
  for (const input of ["0", "69", "8001", "999999"]) {
    assert.throws(() => aimedNoiseRange(noiseBands, input), /中心频点不在可用信号源频段内/, input);
  }
  assert.throws(() => aimedNoiseRange([noiseBands[0], noiseBands[2]], "1500"), /中心频点不在可用信号源频段内/);
});

test("只使用传入的信号源边界，不改写频段、预设或上一次结果", () => {
  const bands = [{ source: 9, lowMHz: 100, highMHz: 500, note: "独立频段" }];
  const before = structuredClone(bands);
  const presetsBefore = structuredClone(DEFENSE_NOISE_PRESETS);
  const first = aimedNoiseRange(bands, "100");
  assert.deepEqual(first, { source: 9, startMHz: 100, stopMHz: 180 });
  first.startMHz = 999;
  assert.deepEqual(aimedNoiseRange(bands, "100"), { source: 9, startMHz: 100, stopMHz: 180 });
  assert.deepEqual(bands, before);
  assert.deepEqual(DEFENSE_NOISE_PRESETS, presetsBefore);
  assert.deepEqual(aimedNoiseRange([{ source: 9, lowMHz: 100, highMHz: 180 }], "140"), { source: 9, startMHz: 100, stopMHz: 180 });
  assert.throws(() => aimedNoiseRange([{ source: 9, lowMHz: 100, highMHz: 179 }], "140"), /频段不足 80 MHz/);
});
