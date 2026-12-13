import assert from "node:assert/strict";
import test from "node:test";
import { bindLogSearch, logPosition, restoreLogPosition } from "../frontend/log-interactions.js";

function searchHarness(count) {
  const input = new EventTarget();
  const terms = [];
  bindLogSearch(input, () => count, term => terms.push(term));
  function send(type, value, props = {}) {
    input.value = value;
    input.dispatchEvent(Object.assign(new Event(type), props));
  }
  return { send, terms, input };
}

test("中文输入最后一次 input 仍在组词时，确认选词就更新搜索", () => {
  const { send, terms } = searchHarness(12);
  send("compositionstart", "");
  send("input", "banben", { isComposing: true });
  send("keydown", "banben", { key: "Escape" });
  send("input", "版本", { isComposing: true });
  assert.deepEqual(terms, []);
  send("compositionend", "版本");
  assert.deepEqual(terms, ["版本"]);
});

test("大量日志只应用最终搜索词，输入法组词和清空都取消旧计时", t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const { send, terms, input } = searchHarness(2000);
  send("input", "7");
  t.mock.timers.tick(100);
  send("input", " 7E ");
  t.mock.timers.tick(119);
  assert.deepEqual(terms, []);
  t.mock.timers.tick(1);
  assert.deepEqual(terms, ["7e"]);
  send("input", "7e15");
  send("compositionstart", "");
  send("input", "zhuangtai", { isComposing: true });
  t.mock.timers.tick(500);
  assert.deepEqual(terms, ["7e"]);
  send("compositionend", "状态");
  send("input", "状态");
  t.mock.timers.tick(120);
  assert.deepEqual(terms, ["7e", "状态"]);
  send("input", "新");
  send("keydown", "新", { key: "Escape" });
  assert.equal(input.value, "");
  assert.deepEqual(terms, ["7e", "状态", ""]);
  t.mock.timers.tick(500);
  assert.deepEqual(terms, ["7e", "状态", ""]);
});

test("报文改变行高时保留阅读行与偏移，目标消失时移到下一条记录", () => {
  const scroll = { scrollTop: 95, clientHeight: 120, getBoundingClientRect: () => ({ top: 30 }) };
  function row(id, y, height) {
    return {
      dataset: { id: String(id) },
      getBoundingClientRect() {
        const top = 30 + y - scroll.scrollTop;
        return { top, height, bottom: top + height };
      },
    };
  }
  const list = { children: [row(31, 0, 80), row(33, 80, 100), row(34, 180, 90)] };
  const position = logPosition(scroll, list);
  assert.deepEqual(position, { id: 33, offset: 15 });
  const rows = new Map([[31, { row: row(31, 0, 130) }], [33, { row: row(33, 130, 140) }]]);
  restoreLogPosition(scroll, rows, position);
  assert.equal(scroll.scrollTop, 145);
  restoreLogPosition(scroll, rows, { id: 33, offset: 300 });
  assert.equal(scroll.scrollTop, 130);
  restoreLogPosition(scroll, rows, { id: 32, offset: 10 });
  assert.equal(scroll.scrollTop, 130);
  scroll.scrollTop = 79.75;
  assert.deepEqual(logPosition(scroll, list), { id: 33, offset: 0 });
  scroll.clientHeight = 0;
  assert.equal(logPosition(scroll, list), undefined);
});
