import assert from "node:assert/strict";
import test from "node:test";
import { createBands, selectedBands, specialBandHint, specialRequest, toggleBand } from "../frontend/output-bands.js";

const legacy = [[300,1000],[1000,2000],[2000,4000],[4000,8000]]
  .map(([lowMHz, highMHz], i) => ({ address: i + 1, lowMHz, highMHz, startMHz: lowMHz, stopMHz: highMHz }));
const bands = createBands({ legacy, special: { bands: [
  ...[[300,999],[1000,1999],[2000,3999],[4000,5999]].map(([lowMHz, highMHz], index) => ({
    source: 6, lowMHz, highMHz, startupAttenuationDB: [20, 20, 20, 5][index],
    combPreset: { startupAttenuationDB: [5, 10, 10, 1][index], powerNoteW: index === 0 ? 110 : undefined },
  })),
  {source: 5, lowMHz: 6000, highMHz: 8000},
] } });

test("波形与梳状防御显示整千频段，保留分界点归下一功放的实际范围", () => {
  assert.deepEqual(bands.noise.map(({lowMHz, highMHz}) => [lowMHz, highMHz]), [
    [300,1000],[1000,2000],[2000,4000],[4000,8000],
  ]);
  assert.deepEqual(bands.special.map(({lowMHz, highMHz}) => [lowMHz, highMHz]), [
    [300,999],[1000,1999],[2000,3999],[4000,5999],[6000,8000],
  ]);
  assert.deepEqual(bands.special.map(({lowMHz, displayHighMHz}) => [lowMHz, displayHighMHz]), [
    [300,1000],[1000,2000],[2000,4000],[4000,6000],[6000,8000],
  ]);
});

test("频段提示使用控制端的启动衰减值，切换到 Signal05 或取消选择时清除", () => {
  const selected = new Map();
  const hint = (mode = 49) => specialBandHint(selectedBands(bands, selected, mode)[0], mode);
  for (const [index, db] of [[0, 20], [2, 20], [3, 5], [1, 20]]) {
    toggleBand(selected, bands.special[index]);
    assert.ok(hint().endsWith(`启动前自动衰减 ${db} dB`));
  }
  toggleBand(selected, bands.special[1]);
  assert.doesNotMatch(hint(), /衰减/);
  assert.doesNotMatch(hint(40), /衰减|功率/);
  toggleBand(selected, bands.special[4]);
  assert.doesNotMatch(hint(), /衰减/);
  assert.doesNotMatch(hint(40), /衰减|功率/);
});

test("切换波形后按当前频段更新衰减，仅最低频段的梳状谱附带功率备注", () => {
  for (const [index, toneDB, combDB] of [[0, 20, 5], [1, 20, 10], [2, 20, 10], [3, 5, 1]]) {
    const band = bands.special[index];
    for (const mode of [49, 40, 50, 51, 40, 49]) {
      const hint = specialBandHint(band, mode);
      assert.ok(hint.includes(`启动前自动衰减 ${mode === 40 ? combDB : toneDB} dB`), hint);
      assert.equal(hint.includes("功率备注 110 W"), mode === 40 && index === 0, hint);
    }
  }
});

test("单音、双音、GFSK 和梳状谱共用一个选择，切换信号源和同源频段都会替换，重复点击取消", () => {
  const selected = new Map();
  const check = (...expected) => {
    for (const mode of [49, 50, 51, 40]) {
      assert.deepEqual(selectedBands(bands, selected, mode), expected, "波形 " + mode);
    }
  };
  check();
  for (const index of [0, 1, 4, 2, 4, 3]) {
    toggleBand(selected, bands.special[index]);
    check(bands.special[index]);
  }
  toggleBand(selected, bands.special[3]);
  check();
});

test("噪声调频支持四路多选，保留与其他波形相互独立的选择", () => {
  const selected = new Map();
  for (const band of bands.noise) toggleBand(selected, band);
  toggleBand(selected, bands.special[2]);
  toggleBand(selected, bands.special[4]);
  assert.deepEqual(selectedBands(bands, selected, 0), [], "不选波形时不能提交上次的频段");
  assert.deepEqual(selectedBands(bands, selected, 52), bands.noise);
  toggleBand(selected, bands.noise[1]);
  assert.deepEqual(selectedBands(bands, selected, 52), [bands.noise[0], bands.noise[2], bands.noise[3]]);
  assert.deepEqual(selectedBands(bands, selected, 40), [bands.special[4]]);
  toggleBand(selected, bands.special[4]);
  assert.deepEqual(selectedBands(bands, selected, 49), []);
  assert.equal(selectedBands(bands, selected, 52).length, 3);
});

test("提交只包含所选波形需要的字段，两路梳状谱均按频点顺序提交带宽", () => {
  const draft = {centerMHz: "6500", points: [
    {frequencyMHz: "6500", bandwidth: "1"}, {frequencyMHz: "6520", bandwidth: "2"},
  ]};
  const request = (mode) => specialRequest(mode, bands.special[4], draft, "60", "123");
  assert.deepEqual(request(49), {source:5,mode:49,centerMHz:6500,durationSeconds:60,offsetKHz:0});
  assert.deepEqual(request(50), {source:5,mode:50,centerMHz:6500,durationSeconds:60,offsetKHz:123});
  assert.deepEqual(request(51), {source:5,mode:51,centerMHz:6500,durationSeconds:60});
  assert.deepEqual(request(40), {source:5,mode:40,durationSeconds:60,frequenciesText:"6500, 6520",bandwidthsText:"1, 2"});
  for (const widths of [["1", "2"], ["2", "1"], ["2", "2"]]) {
    draft.points = [{frequencyMHz: "4500", bandwidth: widths[0]}, {frequencyMHz: "4520", bandwidth: widths[1]}];
    assert.deepEqual(specialRequest(40, bands.special[3], draft, "2", ""), {
      source:6,mode:40,durationSeconds:2,frequenciesText:"4500, 4520",bandwidthsText:widths.join(", "),
    });
  }
});

test("单音忽略双音频偏草稿，切回双音时仍采用填写值", () => {
  const request = (mode, offset) => specialRequest(mode, bands.special[0], {centerMHz: "500"}, "0", offset);
  assert.equal(request(50, "2345").offsetKHz, 2345);
  for (const draft of ["2345", "", "20001", undefined]) {
    assert.equal(request(49, draft).offsetKHz, 0);
  }
  assert.equal(request(50, "2345").offsetKHz, 2345);
});
