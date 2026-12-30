import assert from "node:assert/strict";
import test from "node:test";
import { sources, mapPoint } from "../web/map/layers.js";

test("地图提供参考项目的四种在线底图和两种取图网络", () => {
  assert.deepEqual(Object.keys(sources), ["gaodeSatellite", "gaodeMap", "googleSatellite", "googleMap"]);
  for (const source of Object.values(sources)) {
    assert.ok(source.client.startsWith("https://"));
    assert.ok(source.device.startsWith("/"));
    for (const param of ["{x}", "{y}", "{z}"]) {
      assert.ok(source.client.includes(param) && source.device.includes(param));
    }
  }
});

test("高德图层只转换地图标记，切换图层保留原始定位", () => {
  const fix = Object.freeze({ latitude: 39.915, longitude: 116.404 });
  const expected = [39.916404, 116.410244];
  for (const layer of [sources.gaodeSatellite, sources.gaodeMap]) {
    assert.deepEqual(mapPoint(fix, layer).map((n) => Number(n.toFixed(6))), expected);
  }
  assert.deepEqual(mapPoint(fix, sources.googleSatellite), [39.915, 116.404]);
  assert.deepEqual(mapPoint(fix, sources.googleMap), [39.915, 116.404]);
  assert.deepEqual(mapPoint({latitude: -33.85, longitude: 151.2}, sources.gaodeSatellite), [-33.85, 151.2]);
});
