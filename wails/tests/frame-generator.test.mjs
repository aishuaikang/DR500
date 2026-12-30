import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { runInNewContext } from 'node:vm';

// Exercise the exact encoder shipped in the standalone file, without a browser or device.
const html = readFileSync(new URL('../../DR500报文生成器.html', import.meta.url), 'utf8');
const [, source] = html.match(/<script id="dr500-protocol">([\s\S]*?)<\/script>/);
const { decode, encode, format, generate, templates } = runInNewContext(source + '\nDR500');
function build(kind, data = {}) {
  const spec = templates[kind];
  return format(generate(kind, { address: spec.address, func: spec.func, ack: spec.ack ?? '00', ...data }));
}

test('设备地址和标志按十六进制编码，心跳保留 FF', () => {
  assert.equal(build('heartbeat'), '7E 15 00 0A FF 00 E2 7F');
  assert.equal(build('version'), '7E 15 00 0B 00 00 E0 7F');
  assert.equal(build('version', { address: '01' }), '7E 15 01 0B 00 00 DF 7F');
  assert.equal(build('status', { address: '0x01' }), '7E 15 01 13 00 00 D7 7F');
  assert.equal(build('raw', { address: '10', func: 'ab', ack: 'fF', raw: '7e 7f' }), '7E 15 10 AB FF 02 7E 7F 32 7F');
  for (const address of ['', '100', '0x', 'QQ', '-1', '00 01']) {
    assert.throws(() => build('status', { address }), /设备地址/);
  }
});

test('Signal01 与 Signal06 的首段下限为 70 MHz', () => {
  assert.doesNotThrow(() => build('range', { start1: 70, stop1: 1000 }));
  assert.throws(() => build('range', { start1: 69, stop1: 1000 }), /起始频率/);
  assert.doesNotThrow(() => build('tone', { center: 70, duration: 0 }));
  assert.throws(() => build('tone', { center: 69, duration: 0 }), /Signal06/);
});

test('频段参数同步通道号，广播保留选中通道顺序和独立开关', () => {
  assert.equal(build('query', { address: '04' }), '7E 15 04 28 00 06 00 04 00 00 00 00 B5 7F');
  assert.equal(build('range', { start1: 750, stop1: 800 }), '7E 15 01 28 00 06 01 01 02 EE 03 20 A7 7F');
  const multi = { address: 'FF', use1: true, use3: true, use4: true,
    start1: 750, stop1: 800, start3: 2400, stop3: 2450, start4: 5600, stop4: 5650 };
  assert.equal(build('range', multi), '7E 15 FF 28 00 10 01 01 02 EE 03 20 03 09 60 09 92 04 15 E0 16 12 77 7F');
  assert.doesNotThrow(() => build('range', { start1: 980, stop1: 1000 }));
  assert.throws(() => build('range', { start1: 981, stop1: 1000 }), /20 MHz/);
  assert.throws(() => build('range', { start1: 980, stop1: 1001 }), /截止频率/);
  assert.equal(build('link', { address: 'FF', use1: true, use2: true, switch1: 1, switch2: 0 }), '7E 15 FF 21 00 05 02 01 01 02 00 C0 7F');
});

test('窄带只允许 PA1，开关各使用一条单通道报文', () => {
  assert.equal(build('narrow', { use1: true, switch1: 1 }), '7E 15 FF 2C 00 04 01 01 01 01 B8 7F');
  assert.equal(build('narrow', { use1: true, switch1: 0 }), '7E 15 FF 2C 00 04 01 01 01 00 B9 7F');
  assert.throws(() => build('narrow', { use2: true, switch2: 1 }), /仅支持 PA1/);
  assert.throws(() => build('narrow', { use1: true, use2: true, switch1: 1, switch2: 0 }), /仅支持 PA1/);
  assert.throws(() => build('narrow'), /至少选择/);
});

test('特殊信号的频移、频偏、倒计时与衰减采用协议单位', () => {
  assert.equal(build('tone', { center: 1500, duration: 0 }), '7E 15 06 31 00 05 00 05 DC 00 00 CE 7F');
  assert.equal(build('dual', { address: '05', center: 6500, offset: 1000, duration: 60 }), '7E 15 05 32 00 05 3C 05 DC 03 E8 A7 7F');
  assert.equal(build('gfsk', { center: 4100, duration: 60 }), '7E 15 06 33 00 03 3C 10 04 5F 7F');
  assert.equal(build('level', { db: '12.345' }), '7E 15 06 90 00 04 00 00 30 39 E8 7F');
  assert.equal(build('close'), '7E 15 06 0D 00 02 01 00 D5 7F');
  assert.throws(() => build('level', { db: 12.3456 }), /衰减/);
  assert.throws(() => build('tone', { center: 6000, duration: 1 }), /Signal06/);
  assert.throws(() => build('dual', { address: '05', center: 5999, offset: 1, duration: 0 }), /Signal05/);
  assert.throws(() => build('gfsk', { center: 1500, duration: 256 }), /倒计时/);
});

test('衰减设置可以只省略校验和，保留 4 字节参数和帧尾', () => {
  const level = { address: '01', db: '20' };
  assert.equal(build('level', level), '7E 15 01 90 00 04 00 00 4E 20 E8 7F');
  assert.equal(build('level', { ...level, omitChecksum: true }), '7E 15 01 90 00 04 00 00 4E 20 7F');
  assert.throws(() => build('level', { db: 9, omitChecksum: true }), /衰减/);
  const short = generate('level', { address: '06', ack: '00', db: '10.111', omitChecksum: true });
  assert.equal(format(short), '7E 15 06 90 00 04 00 00 27 7F 7F');
  for (const style of ['spaced', 'compact', 'prefix']) {
    const data = decode(format(short, style));
    assert.equal(data.raw, '00 00 27 7F');
    assert.equal(build('raw', data), format(short));
    assert.equal(build('raw', { ...data, omitChecksum: false }), build('level', { db: '10.111' }));
  }
});

test('所有模板和自定义报文均可单独省略校验和，参数和帧尾保持不变', () => {
  const inputs = {
    raw: { func: 'AB', raw: '7E 7F' }, status: {}, version: {}, heartbeat: {},
    range: { start1: 750, stop1: 800 }, query: {}, link: { switch1: 1 },
    narrow: { use1: true, switch1: 0 }, tone: { center: 1500, duration: 0 },
    dual: { center: 1500, offset: 1000, duration: 60 }, gfsk: { center: 4100, duration: 60 },
    comb: { count: 1, point1: 1500, width1: 1, duration: 0 }, level: { db: 20 }, close: {},
  };
  for (const kind of Object.keys(templates)) {
    const full = build(kind, inputs[kind]);
    const short = build(kind, { ...inputs[kind], omitChecksum: true });
    assert.equal(short, full.slice(0, -5) + '7F', kind);
    const decoded = decode(short);
    assert.equal(decoded.omitChecksum, true, kind);
    assert.equal(build('raw', decoded), short, kind);
    assert.equal(build('raw', { ...decoded, omitChecksum: false }), full, kind);
  }
  assert.equal(build('heartbeat', { omitChecksum: true }), '7E 15 00 0A FF 00 7F');
});

test('导入报文时仍校验已有的校验和、帧尾和参数长度', () => {
  assert.throws(() => decode('7E 15 01 90 00 04 00 00 4E 20 00 7F'), /校验和/);
  assert.throws(() => decode('7E 15 00 0B 00 7F'), /至少需要 7 字节/);
  assert.throws(() => decode('7E 15 00 0B 00 00 E0 00 7F'), /参数长度/);
  assert.throws(() => decode('7E 15 00 0B 00 02 E0 7F'), /参数长度/);
  assert.throws(() => decode('7E 15 00 0B 00 00 E1 7F'), /校验和/);
  assert.throws(() => decode('7E 15 00 0B 00 00 E0 FF'), /开头/);
});

test('梳状谱同时校验单侧带宽、功放归属、重叠和总跨度', () => {
  const comb = { count: 2, duration: 0, point1: 1500, width1: 1, point2: 1516, width2: 1 };
  assert.equal(build('comb', comb), '7E 15 06 28 00 09 01 00 02 05 DC 01 05 EC 01 DD 7F');
  assert.doesNotThrow(() => build('comb', { ...comb, point2: 1505 }));
  assert.doesNotThrow(() => build('comb', { ...comb, point2: 1535 }));
  assert.throws(() => build('comb', { ...comb, point2: 1504 }), /重叠/);
  assert.throws(() => build('comb', { ...comb, point2: 1536 }), /跨度/);
  assert.throws(() => build('comb', { ...comb, point2: 2000 }), /同一个功放/);
  assert.throws(() => build('comb', { ...comb, width1: 8 }), /一个频点/);
});

test('所有合法长度、三种复制格式和内嵌帧头尾均可无损回读', () => {
  for (let size = 0; size <= 248; size++) {
    const params = Array.from({ length: size }, (_, i) => (126 + i) & 255);
    for (const omitChecksum of [false, true]) {
      const bytes = encode(0x01, 0x88, 0xFF, params, omitChecksum);
      assert.equal(bytes.length, size + (omitChecksum ? 7 : 8));
      assert.equal(bytes[5], size);
      if (!omitChecksum) assert.equal(bytes.slice(1, -1).reduce((sum, b) => sum + b, 0) & 255, 0);
      for (const style of ['spaced', 'compact', 'prefix']) {
        const decoded = decode(format(bytes, style));
        assert.equal(decoded.omitChecksum, omitChecksum);
        assert.equal(decoded.raw, format(params));
        assert.equal(build('raw', decoded), format(bytes));
      }
    }
  }
  assert.equal(build('raw', { func: '0b', raw: '0x03，01\n', address: '00' }), '7E 15 00 0B 00 02 03 01 DA 7F');
  assert.throws(() => build('raw', { raw: 'AA'.repeat(249) }), /248/);
  assert.throws(() => build('raw', { raw: '0 A' }), /两位/);
  assert.throws(() => build('raw', { raw: 'ZZ' }), /十六进制/);
});
