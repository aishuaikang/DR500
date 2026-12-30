import assert from "node:assert/strict";
import test from "node:test";
import { buildOutputRequest } from "../frontend/output-request.js";

const common = { defense: "", waveform: 52, durationSeconds: "60", narrowChannels: [], noise: [] };

test("普通噪声提交完整参数和显式窄带选择，不从旧状态继承", () => {
  const request = buildOutputRequest({ ...common, narrowChannels: ["1"], noise: [
    {address:"1", startMHz:"860", stopMHz:"915"}, {address:2, startMHz:1550, stopMHz:1650},
  ] });
  assert.deepEqual(request, { kind:"waveform", name:"", waveform:52, durationSeconds:60, narrowChannels:[1], noise:[
    {address:1,startMHz:860,stopMHz:915}, {address:2,startMHz:1550,stopMHz:1650},
  ] });
  assert.deepEqual(buildOutputRequest(common).narrowChannels, []);
});

test("防御请求只选模式，固定频段由Go生成，不能夹带上方波形或频率覆盖", () => {
  for (const defense of ["aimed", "barrage", "sweep"]) {
    const request = buildOutputRequest({ ...common, defense, waveform:52, band:{source:1},
      centerMHz:"999", noise:[{address:1,startMHz:300,stopMHz:999}], narrowChannels:[1] });
    assert.equal(request.kind, "defense");
    assert.equal(request.name, defense);
    assert.equal(request.waveform, 0);
    assert.deepEqual(request.noise, []);
    assert.equal(Object.hasOwn(request, "source"), false);
    assert.equal(Object.hasOwn(request, "centerMHz"), defense === "aimed");
    if (defense === "aimed") assert.equal(request.centerMHz, 999);
  }
});

test("梳状防御与梳状谱保留相同频点顺序，但波形与模式字段保持互斥", () => {
  const input = { ...common, waveform:40, band:{source:6}, draft:{points:[
    {frequencyMHz:"4500", bandwidth:"1"}, {frequencyMHz:"4520", bandwidth:"2"},
  ]} };
  const waveform = buildOutputRequest(input);
  const defense = buildOutputRequest({ ...input, defense:"comb", waveform:52, narrowChannels:[1] });
  assert.equal(waveform.kind, "waveform");
  assert.equal(waveform.waveform, 40);
  assert.equal(defense.kind, "defense");
  assert.equal(defense.name, "comb");
  assert.equal(defense.waveform, 0);
  for (const request of [waveform, defense]) {
    assert.equal(request.source, 6);
    assert.equal(request.frequenciesText, "4500, 4520");
    assert.equal(request.bandwidthsText, "1, 2");
  }
});

test("仅窄带不提交上次波形，单音不提交双音频偏草稿", () => {
  assert.deepEqual(buildOutputRequest({ ...common, waveform:0, narrowChannels:[1] }), {
    kind:"narrow", name:"", waveform:0, durationSeconds:60, narrowChannels:[1], noise:[],
  });
  const input = { ...common, waveform:49, band:{source:6}, draft:{centerMHz:"500"}, offsetKHz:"1234" };
  assert.equal(buildOutputRequest(input).offsetKHz, 0);
  assert.equal(buildOutputRequest({ ...input, waveform:50 }).offsetKHz, 1234);
});

test("默认噪声波形未勾频段时可单独提交 PA1，拒绝旧通道和重复选择", () => {
  assert.deepEqual(buildOutputRequest({ ...common, narrowChannels:[1] }), {
    kind:"narrow", name:"", waveform:0, durationSeconds:60, narrowChannels:[1], noise:[],
  });
  for (const narrowChannels of [[2], [1, 2], [1, 1]]) {
    assert.throws(() => buildOutputRequest({ ...common, narrowChannels }), /仅支持 PA1/);
  }
});

test("未选信号源时，旧特殊波形和频率草稿不带入窄带独立输出", () => {
  for (const waveform of [40, 49, 50, 51]) {
    for (const defense of ["", ...(waveform === 40 ? ["comb"] : [])]) {
      const request = buildOutputRequest({ ...common, waveform, defense, narrowChannels:[1],
        draft:{centerMHz:"500", points:[{frequencyMHz:"500", bandwidth:"1"}]}, offsetKHz:"100" });
      assert.deepEqual(request, {
        kind:"narrow", name:"", waveform:0, durationSeconds:60, narrowChannels:[1], noise:[],
      });
    }
  }
});
