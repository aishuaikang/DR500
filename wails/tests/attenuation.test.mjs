import assert from "node:assert/strict";
import test from "node:test";
import { attenuationError, attenuationStatus } from "../frontend/attenuation.js";
import { COMB_MODE, plannedSignal06Preset, signal06Preset, specialBandHint } from "../frontend/output-bands.js";

test("功放 ATT 允许 0 档，禁止小数、空值和超范围值", () => {
  for (const source of [1, 2, 3, 4]) {
    for (const value of ["0", "5", "10"]) assert.equal(attenuationError(source, value), "");
    for (const value of ["", "-1", "1.1", "11", "1e1"]) assert.ok(attenuationError(source, value));
  }
});

test("数字源按千分之一 dB 输入，已下发与设备回读分开", () => {
  for (const source of [5, 6]) {
    for (const value of ["10", "10.001", "12.345", "40"]) assert.equal(attenuationError(source, value), "");
    for (const value of ["", "5", "9.999", "10.0001", "40.1"]) assert.ok(attenuationError(source, value));
    const label = source === 5 ? "上次下发" : "手动下发";
    assert.equal(attenuationStatus(source, { phase: "sent", value: 12.345 }), label + " 12.345 dB");
  }
  assert.equal(attenuationStatus(1, { phase: "read", value: 0 }), "已读取 0 档");
  assert.equal(attenuationStatus(3, { phase: "saved", value: 10 }), "已保存 10 档");
});

test("Signal05 只显示该设备的下发记录，没有记录时不显示 0 或 Signal06 预设", () => {
  assert.equal(attenuationStatus(5, {}, 20), "暂无下发记录");
  assert.equal(attenuationStatus(5, { lastSentDB: 12.345 }, 20), "上次下发 12.345 dB");
  assert.equal(attenuationStatus(5, { phase: "sent", value: 18, lastSentDB: 16 }), "上次下发 18 dB");
});

test("Signal06 启动预设随波形和实际频段切换，手动值优先且不放宽手动范围", () => {
  const band = { source: 6, startupAttenuationDB: 5, combPreset: { startupAttenuationDB: 1 } };
  for (const mode of [49, 50, 51, COMB_MODE]) {
    const db = signal06Preset(band, mode).startupAttenuationDB;
    assert.equal(attenuationStatus(6, {}, db), mode === COMB_MODE ? "自动预设 1 dB" : "自动预设 5 dB");
    assert.ok(attenuationError(6, String(db)));
    assert.equal(attenuationStatus(6, { phase: "sent", value: 25.5 }, db), "手动下发 25.5 dB");
  }
  for (const preset of [signal06Preset(undefined, 49), signal06Preset(band, 0),
    signal06Preset(band, 52), signal06Preset({ source: 5 }, 49)]) {
    assert.equal(preset, undefined);
    assert.equal(attenuationStatus(6, {}, preset?.startupAttenuationDB), "自动 · 待选频段");
  }
});

test("运行任务的 Signal06 预设按任务频点解析，包含整千边界和梳状防御", () => {
  const bands = [
    { source: 6, lowMHz: 2000, highMHz: 3999, startupAttenuationDB: 20, combPreset: { startupAttenuationDB: 10 } },
    { source: 6, lowMHz: 4000, highMHz: 5999, startupAttenuationDB: 5, combPreset: { startupAttenuationDB: 1 } },
  ];
  const preset = (special) => plannedSignal06Preset(bands, { special })?.startupAttenuationDB;
  assert.equal(preset({ source: 6, mode: 49, centerMHz: 3999 }), 20);
  assert.equal(preset({ source: 6, mode: 51, centerMHz: 4000 }), 5);
  assert.equal(preset({ source: 6, mode: 40, frequenciesText: " 4100，4120" }), 1);
  assert.equal(preset({ source: 6, mode: 40, frequenciesText: "2400; 2420" }), 10);
  assert.equal(preset({ source: 5, mode: 49, centerMHz: 6500 }), undefined);
  assert.equal(preset(null), undefined);
});

test("Signal06 手动设置覆盖自动提示，恢复后按原波形显示", () => {
  const band = { source: 6, startupAttenuationDB: 20, combPreset: { startupAttenuationDB: 5, powerNoteW: 110 } };
  const manual = specialBandHint(band, 40, 12.345);
  assert.match(manual, /手动衰减 12.345 dB/);
  assert.doesNotMatch(manual, /自动|110 W/);
  assert.match(specialBandHint(band, 40), /自动衰减 5 dB/);
  assert.doesNotMatch(specialBandHint({ source: 5 }, 40, 12.345), /手动/);
});
