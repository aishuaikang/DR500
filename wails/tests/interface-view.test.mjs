import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { activeRun, connectionFormValues, connectionSettings, connectionSettingsError, controlSource, deviceHeaderLabel, deviceRows,
  filteredLogs, heartbeatView, interfaceOutputState, mqttCredentialsChanged, mqttPasswordHint,
  plannedOutputNames, powerAmplifierRows, signalPowerRows } from "../frontend/interface-view.js";

const emptyDevice = { connection:{phase:"connected"}, legacy:[], narrow:[], special:{activeOutputs:[]} };
test("页头只简化自动生成的设备编号，保留自定义名称", () => {
  assert.equal(deviceHeaderLabel("dr500-012345abcdef"), "设备 · 012345abcdef");
  assert.equal(deviceHeaderLabel("现场 01"), "现场 01");
  assert.equal(deviceHeaderLabel(), "接口服务");
});
const baseSettings = {
  deviceId:"dr500-01", heartbeatIntervalSeconds:2, heartbeatTimeoutSeconds:6, pollIntervalSeconds:5,
  tcp:{enabled:true,host:"127.0.0.1",port:9000,token:"",hasToken:true,maxClients:8,tls:false,certFile:"",keyFile:""},
  mqtt:{enabled:true,brokerUrl:"mqtts://broker.example:8883",clientId:"dr500-01",username:"",password:"",hasPassword:true,
    topicPrefix:"dr500/v1",keepAliveSeconds:30,caFile:"",certFile:"",keyFile:""},
};

test("后台任务先于设备快照时也锁定配置，并保留远程未确认任务的关闭入口", () => {
  assert.deepEqual(interfaceOutputState(emptyDevice, {phase:"starting"}), {locked:true,phase:"starting",label:"取消启动"});
  assert.deepEqual(interfaceOutputState(emptyDevice, {phase:"stopping"}), {locked:true,phase:"stopping",label:"正在关闭…"});
  assert.deepEqual(interfaceOutputState(emptyDevice, {phase:"unconfirmed"}), {locked:true,phase:"unknown",label:"重试关闭"});
  assert.deepEqual(interfaceOutputState({...emptyDevice,connection:{phase:"disconnected"}}, {phase:"unconfirmed"}),
    {locked:true,phase:"unknown",label:"关闭待确认输出"});
  assert.equal(interfaceOutputState(emptyDevice, {phase:"stopped"}).locked, false);
  assert.equal(activeRun({phase:"failed"}), false);
});

test("运行类型和来源取后台任务，结束后来源回到当前控制会话", () => {
  assert.equal(controlSource({phase:"running",source:"mqtt",clientId:"平台01"}, null), "MQTT / 平台01");
  assert.equal(controlSource({phase:"stopped",source:"mqtt",clientId:"旧平台"}, {transport:"tcp",clientId:"主控02"}), "TCP / 主控02");
  assert.deepEqual(plannedOutputNames({targets:{legacy:[1,2,2],special:[6],narrow:[1]}}), ["Signal01","Signal02","Signal06","PA1"]);
});

test("应用心跳按服务端截止时间显示，超时与缺少反馈不会伪装在线", () => {
  const now = Date.parse("2026-12-16T08:00:00Z");
  assert.deepEqual(heartbeatView({expiresAt:"2026-12-16T08:00:06Z"}, now), {text:"有效 · 6 秒后超时",tone:"success"});
  assert.deepEqual(heartbeatView({expiresAt:"2026-12-16T07:59:59Z"}, now), {text:"心跳超时",tone:"error"});
  assert.deepEqual(heartbeatView({}, now), {text:"未提供心跳时间",tone:"neutral"});
});

test("操作台和运维台仅显示窄带 PA1，三个频段一致", () => {
  const html = readFileSync(new URL("../frontend/index.html", import.meta.url), "utf8");
  const [, section] = html.match(/<section class="narrow-control"[^>]*>(.*?)<\/section>/s);
  assert.equal(section.match(/class="narrow-channel"/g)?.length, 1);
  assert.match(section, /value="1" aria-label="PA1"/);
  const ranges = ["2400–2500 MHz", "5150–5250 MHz", "5720–5860 MHz"];
  assert.ok(section.includes(ranges.join("<br>")));
  const rows = deviceRows({ ...emptyDevice, narrow: [{ address: 1 }, { address: 2 }] });
  const narrow = rows.filter((row) => row.name.startsWith("窄带"));
  assert.deepEqual(narrow.map((row) => row.name), ["窄带 PA1"]);
  assert.equal(narrow[0].range, ranges.join("、"));
});

test("运维状态区分设备确认、待确认与未知，离线后不沿用历史确认值", () => {
  const device = {connection:{phase:"connected"}, legacy:[
    {address:1,startMHz:860,stopMHz:915,enabled:true,enableConfirmed:true},
    {address:2,startMHz:1550,stopMHz:1650,enabled:true,enableResult:"pending"},
  ], narrow:[{address:1,enabled:false,confirmed:false}], special:{activeOutputs:[]}};
  const rows = deviceRows(device);
  assert.equal(rows[0].status, "开启已确认");
  assert.equal(rows[0].evidence, "设备控制应答");
  assert.equal(rows[1].status, "等待开启确认");
  assert.equal(rows.at(-1).status, "未知");
  assert.ok(deviceRows({...device,connection:{phase:"disconnected"}}).every(row=>row.status.startsWith("未知")));
});

test("物理功放缺少测量时保持四路未知，不把 null 或 RF dBm 当作电功率", () => {
  const rows = powerAmplifierRows({connection:{phase:"connected"}, powerAmplifiers:[{address:1,rfPowerDBM:45.2,
    voltageMV:null,currentMA:null,electricalPowerW:null,queryState:"stale",updatedAt:""}]});
  assert.equal(rows.length, 4);
  assert.deepEqual(rows.map(row=>row.name), ["物理功放 1","物理功放 2","物理功放 3","物理功放 4"]);
  assert.ok(rows.every(row=>row.watts === "—" && row.volts === "—" && row.amps === "—"));
  assert.equal(rows[0].status, "未知");
  assert.equal(rows[0].updatedAt, "未提供");
});

test("六源按 source 匹配，Signal04 与 Signal05 展示共享 PA4 的同一读数", () => {
  const readings = [1,2,3,4].map(address=>({address,voltageMV:28000,currentMA:address*100,electricalPowerW:address*2.8,
    queryState:"confirmed",updatedAt:"2026-12-16T08:00:00Z"}));
  const signalPowers = [5,3,1,4,2].map(source=>({source,powerAmplifier:Math.min(source,4),routeState:"fixed",reading:readings[Math.min(source,4)-1]}));
  const rows = signalPowerRows({connection:{phase:"connected"},powerAmplifiers:readings,signalPowers});
  assert.deepEqual(rows.map(row=>row.name), ["Signal01","Signal02","Signal03","Signal04","Signal05","Signal06"]);
  assert.equal(rows[3].powerAmplifier, 4);
  assert.equal(rows[4].powerAmplifier, 4);
  assert.equal(rows[3].watts, "11.20");
  assert.equal(rows[4].watts, rows[3].watts);
  assert.equal(rows[4].volts, rows[3].volts);
  assert.equal(rows[4].amps, rows[3].amps);
  assert.equal(rows[5].watts, "—");
  assert.equal(rows[5].powerAmplifier, null);
  assert.equal(rows[5].status, "路由未知");
});

test("Signal06 只显示已确认路由，关闭后即使 PA 有新读数仍明确保留历史路由", () => {
  const reading = {address:2,voltageMV:28000,currentMA:100,electricalPowerW:2.8,queryState:"confirmed",updatedAt:"2026-12-16T08:00:00Z"};
  const row = (routeState, powerAmplifier=2) => signalPowerRows({connection:{phase:"connected"},signalPowers:[
    {source:6,powerAmplifier,routeState,reading},
  ]})[5];
  assert.equal(row("active").watts, "2.80");
  assert.equal(row("active").history, false);
  assert.equal(row("last-known").watts, "2.80");
  assert.equal(row("last-known").history, true);
  assert.match(row("last-known").status, /历史路由/);
  assert.equal(row("unknown",null).watts, "—");
  assert.equal(row("unknown",null).volts, "—");
  assert.equal(row("unknown",null).amps, "—");
  assert.equal(row("unknown",null).powerAmplifier, null);
});

test("功放电压电流按 milli 单位转换，已确认的真实零值可以显示", () => {
  const updatedAt = "2026-12-16T08:00:00Z";
  const [reading, zero] = powerAmplifierRows({connection:{phase:"connected"}, powerAmplifiers:[
    {address:1,voltageMV:28000,currentMA:2100,electricalPowerW:58.8,rfPowerDBM:45.2,outputEnabled:true,queryState:"confirmed",updatedAt},
    {address:2,voltageMV:28000,currentMA:0,electricalPowerW:0,outputEnabled:false,queryState:"confirmed",updatedAt},
  ]});
  assert.equal(reading.watts, "58.80");
  assert.equal(reading.volts, "28.00");
  assert.equal(reading.amps, "2.10");
  assert.equal(reading.status, "已确认");
  assert.equal(reading.enabled, "开启");
  assert.equal(reading.history, false);
  assert.equal(zero.watts, "0.00");
  assert.equal(zero.amps, "0.00");
  assert.equal(zero.enabled, "关闭");
});

test("待确认、查询错误、离线和无采样时间均保留功率但明确标为历史", () => {
  const sample = {address:1,voltageMV:28000,currentMA:2100,electricalPowerW:58.8,outputEnabled:true,
    queryState:"confirmed",updatedAt:"2026-12-16T08:00:00Z"};
  const row = (queryState, phase="connected", updatedAt=sample.updatedAt) => powerAmplifierRows({
    connection:{phase},powerAmplifiers:[{...sample,queryState,updatedAt,queryError:"查询超时"}],
  })[0];
  for (const reading of [row("pending"),row("error"),row("stale"),row("confirmed","disconnected"),row("confirmed","connected","")]) {
    assert.equal(reading.watts, "58.80");
    assert.equal(reading.history, true);
    assert.match(reading.status, /历史/);
    assert.equal(reading.enabled, "历史开启");
  }
  assert.match(row("pending").status, /待确认/);
  assert.match(row("error").status, /错误/);
  assert.match(row("confirmed","disconnected").status, /离线/);
  assert.equal(row("error").detail, "查询超时");
});

test("连接表单只取可见字段，拆分 MQTT 地址且不回显已保存的秘密或内部设置", () => {
  const before = structuredClone(baseSettings);
  const form = connectionFormValues({...baseSettings,tcp:{...baseSettings.tcp,token:"saved-secret"},mqtt:{...baseSettings.mqtt,password:"saved-password"}});
  assert.deepEqual(form.tcp, {enabled:true,host:"127.0.0.1",port:9000,token:""});
  assert.deepEqual(form.mqtt, {enabled:true,host:"broker.example",port:8883,username:"",password:""});
  const next = connectionSettings({tcp:{...form.tcp,port:"9001",tls:true,maxClients:64},
    mqtt:{...form.mqtt,port:"1883",clientId:"should-not-submit",keepAliveSeconds:300,topicPrefix:"hidden"}});
  assert.deepEqual(Object.keys(next.tcp), ["enabled","host","port","token"]);
  assert.deepEqual(Object.keys(next.mqtt), ["enabled","host","port","username","password"]);
  assert.equal(next.tcp.port, 9001);
  assert.equal(next.mqtt.port, 1883);
  assert.equal(next.tcp.token, "");
  assert.equal(next.mqtt.password, "");
  assert.deepEqual(baseSettings, before);
  assert.equal(connectionSettingsError(next,baseSettings), "");
});

test("MQTT 地址解析默认端口并统一 IPv6 括号，不要求用户填写协议前缀", () => {
  const plain = connectionFormValues({...baseSettings,mqtt:{...baseSettings.mqtt,brokerUrl:"mqtt://[::1]"}});
  assert.equal(plain.mqtt.host, "::1");
  assert.equal(plain.mqtt.port, 1883);
  assert.equal(connectionFormValues({...baseSettings,mqtt:{brokerUrl:"mqtts://broker.example"}}).mqtt.port, 8883);
  const next = connectionSettings({...plain,tcp:{...plain.tcp,host:" [2001:db8::1] "}});
  assert.equal(next.tcp.host, "2001:db8::1");
  assert.equal(connectionSettingsError(next,baseSettings), "");
});

test("同一 Broker 和账号的空密码保留，更换地址、端口或账号时提示不沿用旧密码", () => {
  const values = connectionFormValues(baseSettings).mqtt;
  assert.equal(mqttCredentialsChanged(baseSettings,values), false);
  assert.match(mqttPasswordHint(baseSettings,values).placeholder, /留空保持/);
  for (const changed of [{...values,host:"new-broker.example"},{...values,port:1883},{...values,username:"new-account"}]) {
    assert.equal(mqttCredentialsChanged(baseSettings,changed), true);
    assert.match(mqttPasswordHint(baseSettings,changed).note, /不使用原密码/);
  }
  assert.equal(mqttCredentialsChanged(baseSettings,{...values,host:"BROKER.EXAMPLE"}), false);
  assert.match(mqttPasswordHint({...baseSettings,mqtt:{...baseSettings.mqtt,hasPassword:false}},values).placeholder, /可留空/);
});

test("连接设置校验地址、端口和 TCP 口令，错误不回显嵌入 IP 字段的秘密", () => {
  const initial = connectionFormValues(baseSettings);
  assert.equal(connectionSettingsError(initial,baseSettings), "");
  const change = (fn) => {const settings=structuredClone(initial);fn(settings);return connectionSettingsError(settings,baseSettings);};
  assert.match(connectionSettingsError(initial,{tcp:{hasToken:false}}), /连接口令/);
  assert.match(change(s=>s.tcp.token="short"), /16/);
  assert.match(change(s=>s.tcp.port=70000), /端口/);
  assert.match(change(s=>s.mqtt.port=0), /端口/);
  assert.match(change(s=>s.tcp.host="server:9000"), /IP/);
  assert.match(change(s=>s.mqtt.host=""), /Broker/);
  const error=change(s=>s.mqtt.host="mqtt://user:secret-value@broker.example");
  assert.match(error, /不带协议/);
  assert.ok(!error.includes("secret-value"));
});

test("收发筛选按字面量匹配中文含义、编号和报文，来源与异常筛选可组合", () => {
  const logs=[
    {source:"tcp",level:"INFO",meaning:"请求启动",requestId:"[abc]",payload:"{}"},
    {source:"mqtt",level:"WARN",meaning:"控制心跳超时",requestId:"def",payload:"关闭"},
    {source:"device",level:"ERROR",meaning:"设备关闭未确认",payload:"7E 15"},
  ];
  assert.deepEqual(filteredLogs(logs,{search:"[abc]"}),[logs[0]]);
  assert.deepEqual(filteredLogs(logs,{source:"mqtt",errors:true,search:"心跳"}),[logs[1]]);
  assert.deepEqual(filteredLogs(logs,{errors:true}),logs.slice(1));
  assert.deepEqual(filteredLogs(logs,{search:".*"}),[]);
});
