# DR500 TCP / MQTT 对接协议

状态：已实现，协议版本 1，2026-12-18。本文描述当前程序行为；架构背景见[设计说明](external-interfaces-design.md)。

## 1. 接入与运行

本程序作为原生 TCP 客户端，主动连接设置中的上级 IP / 端口；上级监听并接受连接，随后通过同一条连接发送命令、接收结果和自动状态上报。MQTT 使用 MQTT 5.0 客户端连接外部 Broker。两套接口独立启用，共用设备连接、控制权、任务记录和输出引擎。程序不内置 Broker，不提供 HTTP / WebSocket 对外控制接口。

操作台顶部提供“运维台”“接口设置”。首次运行两套对外接口均关闭。在“接口设置”填写参数后点击“保存并应用”；有输出或关闭未确认时须先完成关闭。保存会使已有控制会话失效，上级应重新建立会话。

关闭操作台窗口会隐藏到托盘，服务和定时关闭继续运行。点击托盘图标打开运维台；菜单提供打开操作台、打开运维台、接口设置、关闭当前输出、退出程序。退出仍受输出确认保护。后台运行依赖当前进程，不包含系统服务安装或开机启动。

### 当前界面配置

“接口设置”只填写连接信息。下列字段由本地 `SaveConnectionSettings` 保存，不是 TCP / MQTT 的远程协议方法。

| 字段 | 默认值与范围 |
|---|---|
| `tcp.enabled` | `false` |
| `tcp.host` / `tcp.port` | 上级服务器 IP 或主机名 / 监听端口；默认 `127.0.0.1` / `9000`，端口 1–65535 |
| `tcp.token` | 连接口令，双方约定同一个值；启用 TCP 时至少 16 字节；上级在 `session.open.params.token` 中发送 |
| `mqtt.enabled` | `false` |
| `mqtt.host` / `mqtt.port` | Broker IP 或主机名 / 端口，默认端口 `1883`；程序生成 `mqtt://主机:端口` |
| `mqtt.username` / `mqtt.password` | 按 Broker 配置 |

设备标识由程序生成；MQTT Client ID 自动随机生成并保存，后续使用已保存值，均无需在连接页填写。主题前缀 `dr500/v1`、Broker Keep Alive 30 秒等在后台管理。当前简化设置页不提供 TLS、证书、Client ID、主题前缀、心跳周期或轮询参数输入；保存普通 TCP 和 `mqtt://` 连接。

地址字段支持 IPv4、IPv6 和普通 DNS 主机名，只填地址本身，不填协议头、端口或路径。新生成的 MQTT Client ID 形如 `dr500-<32位随机十六进制>`，与设备标识独立；已有 Client ID 不会因每次保存重新生成。

应用心跳默认每 2 秒一次、6 秒超时，设备轮询默认 5 秒；上级应使用 hello 或 `session.open` 实际返回的心跳配置。连接口令是 TCP 应用会话的共享 Token，与 MQTT Broker 登录的账号、密码不同，也不是 MQTT Client ID。

内部 `interfaces.json` 及 `state.settings` 仍保留原 `InterfaceSettings` 结构，例如 `mqtt.brokerUrl` / `clientId` / `topicPrefix` / `keepAliveSeconds`、公共心跳参数和旧兼容字段。它们是持久化及状态格式，不能照搬为当前简化页面必须填写的项目。新表单由 `host` / `port` 自动组装 Broker URL，并保持设备身份稳定。

新版内部 `tcp.mode` 为 `client`。读取旧文件时，若原配置没有此标记或仍为其他模式，程序会停用原 TCP 启用状态，保留原地址、端口和口令供修改；不会直接把旧监听 IP 当作上报目标拨号。请在新页面确认上级目标后重新启用并保存。

配置与任务保存在 `os.UserConfigDir()/DR500/`，macOS 通常为 `~/Library/Application Support/DR500/`：

| 文件 | 内容 |
|---|---|
| `interfaces.json` | 接口配置，包含 TCP Token、MQTT 密码等明文配置值 |
| `interface-tasks.json` | 当前任务、可能开启的目标、请求摘要及历史执行结果 |

POSIX 系统中新建配置目录权限为 `0700`，通过临时文件写入并替换的 JSON 文件权限为 `0600`。Windows 使用用户配置目录及系统继承的 ACL。凭据不回显到状态响应或通信日志；配置不是系统凭据库，也未作应用层加密。TCP 口令留空保留原值；MQTT 的 Broker 地址、端口、账号均不变时，密码留空保留原值，改变其中任一项而未填写新密码时不继承旧密码。只读 `hasToken` / `hasPassword` 表示是否已有凭据。

## 2. JSON 消息

### 请求

```json
{
  "version": 1,
  "type": "request",
  "id": "query-0001",
  "clientId": "platform-01",
  "sessionId": "DR500签发的会话编号",
  "method": "state.get",
  "expiresAt": "2026-12-16T10:00:05.000Z",
  "params": {}
}
```

| 字段 | 类型与约定 |
|---|---|
| `version` | 整数，固定 `1` |
| `type` | 字符串，固定 `request` |
| `id` | 非空字符串，最长 128 字节；请求与应答关联标识，建议 UUID |
| `clientId` | 1–64 个 ASCII 字母、数字、下划线或连字符；业务客户端身份，区分大小写 |
| `sessionId` | `session.open` 时省略；其余方法必须使用当前有效会话 |
| `method` | 第 5 节的方法名 |
| `expiresAt` | RFC 3339 时间，建议统一 UTC；心跳、启动、关闭及设备连接操作必须提交有效的未来时间 |
| `params` | 方法参数对象；无参数时使用 `{}` |

示例时间仅示意格式，实际请求须实时生成。TCP 仅对 `session.heartbeat`、`output.start`、`output.stop`、`device.connect`、`device.disconnect` 检查有效期；MQTT 还会在业务分发前拒绝已经过期的非零 `expiresAt`。为保持两种传输一致，建议所有请求均填写短有效期。心跳有效期有额外限制，见第 4 节。

### 应答与事件

| 字段 | 含义 |
|---|---|
| `version` / `type` | `1`；`response`、`accepted`、`result` 或 `event` |
| `id` / `method` | 对应请求的编号、方法；主动事件可省略 |
| `code` / `message` | 结果代码、中文说明 |
| `operationId` | 一次已受理异步操作的编号 |
| `runId` | 输出任务编号；同一任务的启动和关闭可有不同 `operationId` |
| `instanceId` / `seq` | 业务状态事件的进程实例与递增游标；重启会更换实例 |
| `time` | DR500 中间层时间，存在时为 RFC 3339 |
| `event` | 当前主要为 `state.changed`、`log` |
| `data` | 方法结果、完整状态或单条日志，取决于方法与事件 |

除 `version`、`type` 外，顶层字段允许省略；省略的 `seq` 按 0 处理。日志使用 `data.id` 的独立游标，不能与业务 `seq` 混用。

## 3. TCP 传输

上级作为 TCP 服务端监听，DR500 主动连接上级 IP / 端口。默认目标为 `127.0.0.1:9000`；跨机器时填写上级服务器实际 IP。该连接与下位设备默认 `192.168.100.109:8082` 的连接是两条独立链路。

接通后，DR500 先发送 `event=service.hello`，再发送完整 `state.changed` 快照，随后自动上报状态变化；上级无需发送 `events.subscribe` 才能收到状态。hello 的 `data` 包含：`deviceId`、`instanceId`、`role="client"`、`protocolVersion=1`、`authenticationMethod="session.open"`、`heartbeatMethod="session.heartbeat"`、`heartbeatIntervalSeconds`、`heartbeatTimeoutSeconds`，不包含连接口令。

```json
{"version":1,"type":"event","event":"service.hello","instanceId":"当前进程实例","data":{"deviceId":"dr500-device-01","instanceId":"当前进程实例","role":"client","protocolVersion":1,"authenticationMethod":"session.open","heartbeatMethod":"session.heartbeat","heartbeatIntervalSeconds":2,"heartbeatTimeoutSeconds":6}}
```

虽然 TCP 由 DR500 主动建立，业务请求仍由上级发送：上级接收 hello / 状态后，在这条连接上发送一次 `session.open` 并提交约定 Token，再按周期发送原 `session.heartbeat`。不增加另一套 TCP 登录消息或心跳格式。初始 hello / 状态不是认证成功或取得控制权的证明。

每条双向消息均使用：

```text
[4 字节无符号大端整数 N][恰好 N 字节的 UTF-8 JSON]
```

`N` 不包含长度头，必须在 1–262144 字节之间。**不能直接发送裸 JSON，也不能按换行拆包**；上级的发送、接收都必须处理四字节长度头、半包及连续多包。非法长度或无法解析的 JSON 会使连接关闭。慢上级造成业务发送队列溢出时会断开并使对应会话失效。持续发送其他请求不能代替有效应用心跳续期。

每个 TCP 连接绑定一个上级业务 `clientId`。同一连接重复 `session.open` 且身份相同时返回原会话，不代替应用心跳；新连接应重新认证。Token 仅由上级的 `session.open.params.token` 提交，不放在 hello、普通状态或每次心跳中。

掉线时先使旧连接的会话失效，再重连；首次立即拨号，后续失败按 1、2、4、8、16、30 秒退避，连通后重置。每次重连使用新连接身份，重新发送 hello 与快照，不恢复旧 owner，也不重放 ON。上级必须持续读同一条连接，将主动事件与按 `id` 关联的查询、accepted / result 分开处理。

## 4. 会话、应用心跳与控制权

建议接入顺序：

1. TCP 上级先监听并接受 DR500 的连接；或连接 Broker 并订阅本客户端应答主题。
2. 发送 `session.open`；TCP 参数为 `{"token":"已配置的访问凭据"}`，MQTT 可为 `{}`。
3. 保存响应 `data.sessionId`、`data.instanceId`、`data.heartbeatIntervalSeconds`、`data.heartbeatTimeoutSeconds`。
4. 按返回周期发送 `session.heartbeat`，独立于普通查询和输出请求。
5. 只读客户端可查询、预览、订阅；需要启动或管理设备连接时先 `control.acquire`。

有效心跳例子：

```json
{
  "version": 1,
  "type": "request",
  "id": "hb-0001",
  "clientId": "platform-01",
  "sessionId": "当前会话编号",
  "method": "session.heartbeat",
  "expiresAt": "2026-12-16T10:00:04.000Z",
  "params": {"seq": 1}
}
```

`params.seq` 是有符号 64 位整数，每个新会话可从 0 或 1 开始，后续严格递增。`expiresAt` 必须晚于 DR500 当前时间，且剩余有效期不超过配置的心跳超时。重复或倒序序号、过期或超长有效期均返回 `EXPIRED`，不续期。只有有效应用心跳会将会话期限延长至 DR500 当前时间加超时时间；普通业务请求、重复建会话、TCP Keepalive、MQTT Keep Alive 均不续期。

心跳应答为 `type=response`、`method=session.heartbeat`、`code=OK`、`message=heartbeat.ack`、`data={"seq":1}`。它不是新的 `method=heartbeat.ack` 消息。客户端和服务端时间应保持一致。

同一业务 `clientId` 同时只能有一个有效会话，跨 TCP / MQTT 也不允许重复占用。会话绑定当前传输连接；失效后旧 `sessionId` 无法用于控制或查询。TCP 重连、程序重启、中间层 MQTT Broker 连接重建或心跳超时后，应重新 `session.open`。单纯上级 MQTT 客户端断开由应用心跳超时检测，不以 Broker 在线代替上级在线。

同一时刻只有一个远程控制者：

- `control.acquire` 取得控制权；其他客户端仍可查看。
- 启动新输出和设备连接管理要求有效控制权；已有输出或未确认关闭目标会阻止新启动。
- `control.release` 在输出未完成时返回 `BUSY`，需先关闭并确认。
- 任意有效认证会话都可调用 `output.stop`，无需成为当前 owner。本地操作台、运维台与托盘也可关闭。
- 观察端断线不影响输出；当前远程 owner 断线或心跳超时会取消后续启动并调度 OFF。
- 本地任务不依赖远程会话或窗口中的 JavaScript 心跳，隐藏窗口不使本地任务失联。

## 5. 方法与参数

下表除 `session.open` 外均要求有效会话。返回值均位于外层 `data`；异步输出例外见第 7 节。

| 方法 | `params` | 控制权与返回 |
|---|---|---|
| `session.open` | TCP：`{"token":"…"}`；MQTT：`{}` | 返回会话编号、实例编号、心跳周期与超时；MQTT 身份隔离依赖 Broker ACL 和主题 |
| `session.heartbeat` | `{"seq":1}` | 按第 4 节续期，返回相同 `seq` |
| `control.acquire` | `{}` | 返回客户端会话对象；最终控制者以 `state.owner` / `clients[].controls` 为准 |
| `control.release` | `{}` | 要求当前 owner 且输出已关闭 |
| `capabilities.get` | `{}` | `protocolVersion`、`deviceId`、`defenseModes`、`waveforms`、`maxFrameBytes`、心跳参数、`durationSeconds={min:10,max:120}`、`deduplicationRecords=4096`；`powerAmplifiers.addresses` 列出 4 个物理功放，`signalSources` 列出 6 个信号源，另含各测量单位 |
| `state.get` | `{}` | 返回完整业务状态，含顶层 `instanceId` / `seq` |
| `device.connect` | `{"host":"192.168.100.109","port":8082}` | 要求 owner 及未来 `expiresAt`；提交设备连接操作，实际阶段通过状态查询 |
| `device.disconnect` | `{}` | 要求 owner、未来 `expiresAt` 及输出已确认关闭 |
| `device.version.get` | `{}` | 提交版本查询；设备结果看 `device.connection.deviceVersion` / `versionPending` / `versionError` |
| `output.preview` | 完整 `OutputRequest` | 只校验和生成 `OutputPlan`，不发送设备命令，也不要求 owner |
| `output.start` | 完整 `OutputRequest` | 要求 owner、空闲、设备已连接及未来 `expiresAt`；持久化后受理 |
| `output.stop` | `{}` | 任意有效会话、未来 `expiresAt`；取消启动并关闭可能开启的目标 |
| `operation.get` | `{"id":"原请求编号"}` **或** `{"operationId":"操作编号"}` | 只查询当前 `clientId` 的记录；返回嵌套的原 `accepted` 或 `result`；不是 `requestId` 参数 |
| `events.subscribe` | `{"includeLogs":false}` | 先返回带游标的状态快照，再推送后续事件；TCP / MQTT 均支持，TCP 的自动状态上报不依赖此调用 |
| `events.unsubscribe` | `{}` | 取消该会话订阅；不取消 TCP 连接本身的自动状态上报，也不取消 MQTT 原生主题订阅 |
| `events.get` | `{"instanceId":"当前实例","after":123}` | 返回游标之后的业务事件数组，每页最多 10 条，同时受 256 KiB 总帧限制 |
| `logs.get` | `{"after":0,"source":"tcp"}` | 返回通信日志数组；`source` 可省略，按记录来源精确匹配；没有时间或结果筛选参数 |

所有查询与预览均不自动取得控制权。对外业务接口不提供修改接口配置或任意下发设备原始报文的方法。

`capabilities.get.data.powerAmplifiers` 的结构为：

```json
{
  "addresses":[1,2,3,4],
  "signalSources":[1,2,3,4,5,6],
  "voltageUnit":"mV",
  "currentUnit":"mA",
  "electricalPowerUnit":"W",
  "rfPowerUnit":"dBm"
}
```

## 6. 输出请求与实例

`output.preview` 与 `output.start` 使用完全相同的 `params`。字段是本次完整配置，不继承操作台草稿或上一次窄带选择。整数频率单位为 MHz，频偏单位为 kHz。

| `OutputRequest` 字段 | 类型与使用条件 |
|---|---|
| `kind` | `defense`、`waveform` 或 `narrow` |
| `name` | 防御模式：`aimed` / `barrage` / `sweep` / `comb`；其他类型省略或空字符串 |
| `waveform` | 旧波形十进制代码：49 单音、50 双音、51 GFSK、40 梳状谱、52 噪声调频；防御或仅窄带时省略或 0 |
| `durationSeconds` | 必填整数 10–120 |
| `narrowChannels` | **必填数组**，仅接受 `[]`（不开窄带）或 `[1]`（开启 PA1）。`kind="narrow"` 时必须填 `[1]` |
| `source` | 特殊波形/梳状防御可填 0 自动选择、5 Signal05、6 Signal06；普通固定防御省略或 0 |
| `centerMHz` | 定频瞄准中心，或单音 / 双音 / GFSK 中心频率 |
| `offsetKHz` | 双音频偏，整数 0–20000；单音 / GFSK 使用 0 |
| `noise` | 仅旧噪声调频使用；1–4 个 `{address,startMHz,stopMHz}`，地址 1–4 不重复，各段带宽至少 20 MHz 且位于对应源的噪声配置范围，截止频率可等于该源上界 |
| `frequenciesText` | 梳状谱 / 梳状防御的 1–5 个整数中心频点；逗号、中文逗号、分号或空白分隔 |
| `bandwidthsText` | 每个梳状频点一个带宽协议值，数量须匹配；仅允许 `1`、`2`、`8`、`16` |

无关字段建议省略。`bandwidth` 不是对外 `OutputRequest` 字段，梳状输出使用 `bandwidthsText`。

### 四种防御模式

以下均为 `params` 示例，使用 `output.preview` 可检查实际计划。改用 `output.start` 时才会执行设备控制。

定频瞄准防御，明确打开窄带 PA1：

```json
{"kind":"defense","name":"aimed","centerMHz":995,"durationSeconds":10,"narrowChannels":[1]}
```

宽带拦阻防御，不开窄带：

```json
{"kind":"defense","name":"barrage","durationSeconds":10,"narrowChannels":[]}
```

扫频防御，明确打开窄带 PA1：

```json
{"kind":"defense","name":"sweep","durationSeconds":10,"narrowChannels":[1]}
```

梳状防御，自动选信号源并打开窄带 PA1：

```json
{"kind":"defense","name":"comb","source":0,"frequenciesText":"500,515","bandwidthsText":"2,2","durationSeconds":10,"narrowChannels":[1]}
```

宽带拦阻与扫频使用固定参数，不接受 `noise` 或 `source` 覆盖：

| 源 | 噪声可配置范围 MHz | 固定起止 MHz |
|---|---|---|
| Signal01 | 70–1000 | 860–915 |
| Signal02 | 1000–2000 | 1550–1650 |
| Signal03 | 2000–4000 | 2400–2485 |
| Signal04 | 4000–8000 | 5725–5850 |

当前扫频防御与宽带拦阻使用相同的固定频段和设备控制流程，没有额外扫速、步进或驻留参数。

定频瞄准也开启这四路，只将 `centerMHz` 所属的一路改为总带宽 80 MHz。一般取中心 ±40 MHz；靠近该源边界时整体平移，保持在本源噪声配置范围内。例如 995 MHz 对应 Signal01，设置为 920–1000 MHz，其他三路保持固定值。中心必须在 70–8000 MHz，80 MHz 总带宽规则不变。窄带 PA1 按 `narrowChannels` 单独选择。

定频瞄准的共享分界点归下一信号源：1000 MHz → Signal02，2000 MHz → Signal03，4000 MHz → Signal04。中心归属区间为 `[70,1000)`、`[1000,2000)`、`[2000,4000)`、`[4000,8000]`；各源实际生成的噪声频段仍可截止于其上界。

### 五种旧波形与仅窄带

单音，6500 MHz 自动选择 Signal05，不开窄带：

```json
{"kind":"waveform","waveform":49,"source":0,"centerMHz":6500,"durationSeconds":10,"narrowChannels":[]}
```

双音，500 MHz、1000 kHz 频偏、打开窄带 PA1：

```json
{"kind":"waveform","waveform":50,"source":6,"centerMHz":500,"offsetKHz":1000,"durationSeconds":10,"narrowChannels":[1]}
```

GFSK：

```json
{"kind":"waveform","waveform":51,"source":0,"centerMHz":2450,"durationSeconds":10,"narrowChannels":[]}
```

梳状谱：

```json
{"kind":"waveform","waveform":40,"source":6,"frequenciesText":"500,515","bandwidthsText":"2,2","durationSeconds":10,"narrowChannels":[]}
```

旧噪声调频的频段由本次请求选择和配置：

```json
{"kind":"waveform","waveform":52,"noise":[{"address":1,"startMHz":860,"stopMHz":915},{"address":3,"startMHz":2400,"stopMHz":2485}],"durationSeconds":10,"narrowChannels":[1]}
```

噪声配置允许使用对应上界作为截止频率。例如 Signal01 的 980–1000 MHz 正好为 20 MHz，以下请求有效：

```json
{"kind":"waveform","waveform":52,"noise":[{"address":1,"startMHz":980,"stopMHz":1000}],"durationSeconds":10,"narrowChannels":[]}
```

仅开启窄带 PA1，覆盖 2400–2500 MHz、5150–5250 MHz、5720–5860 MHz。

```json
{"kind":"narrow","durationSeconds":10,"narrowChannels":[1]}
```

单音、双音、GFSK、梳状谱及梳状防御共用以下范围。GUI 选择按钮与预览轴显示整千端点；Signal06 各段采用左闭右开提示，Signal05 的最后一段包含 8000 MHz。整数频点及公共 JSON 的 `device.special.bands[].highMHz` 仍使用各段最后一个合法整数：

| 信号源 / 功放路由 | 按钮与预览轴展示 MHz | 合法整数频点 MHz / JSON `highMHz` |
|---|---|---|
| Signal06 / PA1 | 70–1000，即 `[70,1000)` | 70–999 / `999` |
| Signal06 / PA2 | 1000–2000，即 `[1000,2000)` | 1000–1999 / `1999` |
| Signal06 / PA3 | 2000–4000，即 `[2000,4000)` | 2000–3999 / `3999` |
| Signal06 / PA4 | 4000–6000，即 `[4000,6000)` | 4000–5999 / `5999` |
| Signal05 | 6000–8000，即 `[6000,8000]` | 6000–8000 / `8000` |

特殊源的分界点 1000 / 2000 / 4000 MHz 分别归 Signal06 的下一路 PA2 / PA3 / PA4；6000 MHz 自动选择 Signal05，显式指定 `source=6` 时拒绝 6000 MHz。多频中心仍必须位于同一个硬件功放分段，自动选择不得跨 6000 MHz 边界。上级始终填写实际输出频率，Signal05 的 5000 MHz 变频换算由程序处理。

整千展示范围与协议整数上界有上述对应关系；Signal01–04 噪声配置可截止于整千上界的规则独立适用。20 MHz 最小带宽仅用于噪声调频，梳状带宽档位与跨度仍按下一段规则执行。

梳状带宽协议值与单侧带宽关系：`1 → ±2.5 MHz`、`2 → ±5 MHz`、`8 → ±20 MHz`、`16 → ±40 MHz`。`8`、`16` 仅允许单频点；多频点使用 `1` 或 `2`，频段不重叠且全部覆盖总跨度不超过 40 MHz。梳状防御与旧梳状谱使用相同校验。

`output.preview.data` 为 `OutputPlan`：`label`、`waveform`、`durationSeconds`、`narrowChannels`、计算后的 `noise`、特殊波形 `special`（或 `null`）、关闭目标 `targets={legacy:[],narrow:[],special:[]}`。上级应使用此结果核对目标，不自行构造底层帧。

## 7. 受理、设备确认与恢复

新输出先持久化请求摘要、`operationId`、`runId` 和所有可能开启的目标，再异步执行开启流程并返回 `accepted`。上级不得假定先收到 `accepted` 才会开启设备，也不得依赖 `accepted` / `result` 的到达顺序；按 `id` / `operationId` / `runId` 关联处理。示例：

```json
{"version":1,"type":"accepted","id":"start-001","method":"output.start","code":"OK","message":"已受理，等待设备确认","operationId":"操作编号","runId":"任务编号","time":"2026-12-16T10:00:00Z"}
```

设备确认后的示例：

```json
{"version":1,"type":"result","id":"start-001","method":"output.start","code":"OK","message":"设备已确认启动","operationId":"操作编号","runId":"任务编号","time":"2026-12-16T10:00:01Z","data":{"status":"confirmed","runId":"任务编号"}}
```

`accepted`、TCP 写入成功、MQTT PUBACK 都不等于设备 ACK。启动结果中的 `data.status` 为 `confirmed`、`unconfirmed` 或 `cancelled`；部分失败或设备拒绝可能表现为 `DEVICE_UNCONFIRMED` 并附具体中文原因，应继续读取各路状态。启动 `result=OK` 只确认启动阶段，不能代替之后的定时或手动关闭确认。

关闭会取消尚未执行的启动步骤，向已开启或可能开启的目标发送 OFF，并等待设备确认；仅写入成功不报告关闭完成。关闭进行中再次请求可能返回 `response` / `IN_PROGRESS` 与现有 `operationId`；当前没有输出时直接返回 `response` / `OK`。这两种情况不会为新请求再产生独立的 `accepted` / `result` 流，后续通过状态观察。

远程 owner 失联时自动关闭；若设备也离线，保留 `unconfirmed` 和目标，设备重连后优先补 OFF，确认完成前禁止新 ON。后台每约 3 秒检查恢复条件，在设备已连接且没有关闭操作进行时重试；连续关闭或持久化失败累计到 3 次后停止该轮自动重试，仍可本地再次关闭。原设备连接世代变化会重置该计数并优先关闭；人工再次关闭也会开始新一轮。间隔还受单次设备关闭/应答耗时影响。

程序重启后会使旧会话失效，读取未完成任务并尝试连接记录中的原设备，优先 OFF；**不恢复 ON 或续跑旧启动流程**。新启动意图落盘失败不发送 ON；关闭时即使记录失败仍尝试 OFF，但会保留存储错误及未确认状态。

### 去重边界

持久化去重只覆盖受理后的 `output.start` / `output.stop`，键为 `clientId + id`，TCP / MQTT 共用。相同编号、方法与业务参数返回原 `accepted` 或 `result`；相同编号换业务内容返回 `ID_CONFLICT`。`sessionId`、传输来源和有效期不属于业务摘要；但查询原记录前仍须建立有效的当前会话，MQTT 的过期消息检查和 `output.stop` 的有效期检查也可能先拒绝请求。

记录目标上限为 4096；超出时淘汰最旧的已完成记录，未完成 `accepted` 不参与此裁剪，因此未完成记录过多时总数可超过 4096。已淘汰编号不再具有历史去重保障；不是永久幂等存储。校验失败、空闲停止、`IN_PROGRESS` 和其他方法不承诺创建持久化去重记录。对丢失的异步结果可先用 `operation.get` 查询，同一 `clientId` 在新会话中仍可查询保留记录。

## 8. 状态、订阅、事件与日志

`state.get.data`、订阅初始快照与 `state.changed.data` 都为 `InterfaceState`：

| 字段 | 含义 |
|---|---|
| `instanceId` / `seq` | 当前进程实例与业务事件游标 |
| `settings` | 配置快照，Token / 密码已去除，保留是否已配置的标志 |
| `tcp` / `mqtt` | `phase,address,message,connectedAt,lastReceivedAt,lastSentAt,clientCount`；MQTT 收发时间主要反映业务请求、应答和心跳，不因每次状态推送刷新 |
| `clients` / `owner` | 认证会话数组与唯一控制者或 `null`；字段为 `transport,clientId,sessionId,connectedAt,lastHeartbeatAt,expiresAt,controls` |
| `run` | 最近输出任务或 `null`；`id,phase,source,clientId,sessionId,request,plan,error,startedAt,updatedAt,deviceHost,devicePort` |
| `device` | 设备 `Snapshot`，见下表 |
| `deviceFeedbackAt` | 最近设备反馈时间；不是每一路参数的独立测量时间 |
| `logs` | 对外状态消息中为空数组，历史日志用 `logs.get` 分页取得 |
| `storageError` | 配置或任务存储错误；错误未消除前可能禁止新启动 |

任务阶段主要为 `starting`、`running`、`stopping`、`stopped`、`unconfirmed`。`run.request` 是提交配置，`run.plan` 是实际执行计划；均不能代替设备反馈。

| `device` 字段 | 对接时的解释 |
|---|---|
| `revision` / `outputLocked` | 设备状态修订号；有输出、启动或未确认关闭目标时保持锁定 |
| `connection` | `phase,status,host,port,deviceStatus,deviceVersion,versionPending,versionError` |
| `legacy[]` | Signal01–04：`address,lowMHz,highMHz,band,startMHz,stopMHz,enabled,enableConfirmed,enableResult,enableError,autoStopAt,closing,frequencyResult,frequencyQueryRevision,status,tone` |
| `narrow[]` | 仅 PA1（`address=1`），字段为 `address,enabled,confirmed,pending,closing,autoStopAt,status,tone` |
| `powerAmplifiers[]` | 固定 4 个物理功放，`id=wideband-1..4`、`kind=wideband`、`address=1..4`；每项为实际 PA 的读回快照，见下节 |
| `signalPowers[]` | 固定 6 个数字信号源视图，包含 Signal01–06 到物理 PA 的路由及对应读回；不是 6 路独立功率测量，见下节 |
| `special` | `bands,status,tone,paStatus,paTone,lastSource,activeSource,activePA,activeOutputs,pendingStarts,pendingStops,unconfirmed`；活动项包含 `source,powerAmplifier,durationSeconds,autoStopAt` |
| `heartbeat` | 下位设备心跳的 `auto,intervalSeconds,logFrames,status`，独立于上级应用心跳 |
| `recentStops` / `lastResponse` / `lastResponseTone` | 最近关闭目标与设备应答说明 |
| `statusMessage` | 设备控制器状态说明 |
| `logRevision,hideHeartbeatLogs,showLogFrames,logLevels,logs` | 设备日志/显示配置；对外状态中的设备 `logs` 为空数组 |

TCP / MQTT 接口阶段为 `disabled`、`connecting`、`connected`、`reconnecting`、`error`。TCP `connected` 表示已连接上级，MQTT `connected` 表示已连接 Broker；两者均不能代替应用认证、控制权或下位设备在线状态。设备连接阶段另行读取 `device.connection.phase`。

显示输出时须结合确认标志、待确认数组、连接阶段及最近反馈。频段配置、设备 ACK、状态读回分别有各自含义；程序没有提供的测量量不能从 `enabled` 或计划参数推断。运维台展示请求与计划、确认依据、客户端心跳、设备应答和设备原始报文。

### 四物理功放与六信号源功率视图

`device.powerAmplifiers` 固定包含 4 个物理功放，唯一身份为 `wideband-1` 至 `wideband-4`，`kind` 为 `wideband`，`address` 为 1–4。`device.signalPowers` 另行提供 Signal01–Signal06 六个数字信号源的功率视图。窄带 PA1 单独控制开关，不计入功率视图。

普通 Signal01–04 分别固定对应物理 PA1–PA4；Signal05 也固定对应 PA4，和 Signal04 共享 PA4 实际读数；Signal06 按设备已经确认开启的活动输出路由关联 PA1–PA4，从未确认时不猜测。信号源编号 5 / 6 不是物理功放地址。

| 每路字段 | JSON 类型 | 含义与单位 |
|---|---|---|
| `id` | 字符串 | 物理功放唯一身份：`wideband-1..4` |
| `kind` | 字符串 | 当前为 `wideband` |
| `address` | 整数 | 物理功放地址 1–4 |
| `voltageMV` | 整数或 `null` | 设备读回电压，mV；页面换算为 V |
| `currentMA` | 整数或 `null` | 设备读回电流，mA；页面换算为 A |
| `electricalPowerW` | 数字或 `null` | 根据本路读回的电压与电流计算的电功率，W |
| `rfPowerDBM` | 数字或 `null` | 设备独立上报的 RF 功率，dBm，不用于电功率计算 |
| `outputEnabled` | 布尔或 `null` | 设备状态读回中的输出状态；未知时不填 `false` |
| `temperatureC` | 整数或 `null` | 温度，摄氏度 |
| `faultFlags` / `faultText` | 整数或 `null` / 字符串 | 原始故障位与中文说明 |
| `heartbeatCount` | 整数或 `null` | 设备读回的计数字段 |
| `updatedAt` | 字符串 | 中间层成功接收、解析并匹配当前连接待处理查询应答的本地时间，RFC 3339，可带纳秒；不是设备采样时间，从未读回时为空字符串 |
| `queryState` | 字符串 | `pending` 查询中、`confirmed` 本次查询已确认、`error` 查询错误、`stale` 旧数据或未知 |
| `queryError` | 字符串 | 查询错误说明，无错误时可为空 |
| `source` | 字符串 | 有效设备读回为 `actual`，尚无读回时为空；是否仍可用于当前状态判断还须结合 `queryState` / `updatedAt` |

计算公式为：

```text
voltageV = voltageMV / 1000
currentA = currentMA / 1000
electricalPowerW = voltageMV × currentMA / 1,000,000
```

例如 28000 mV、1800 mA 对应 28 V、1.8 A、50.4 W。此值表示电功率，不能写成 RF 输出功率，也不与 `rfPowerDBM` 混用。

四个物理 PA 初始数值为 `null`、`queryState=stale`、`queryError=尚未查询`，不会用 0 冒充尚未测得的数据。开、关流程开始及设备断线会将读数标记为 `stale`；进入 `pending`、`error` 或 `stale` 时保留最后有效读数及其 `updatedAt`。已有旧读数不代表刚查询成功，客户端须同步显示查询状态和时间。输出已关闭也不意味着电功率为 0，例如 28 V、100 mA 的待机读回仍是 2.8 W。

同一个物理 PA 还有其他待处理查询时，有效读数及 `updatedAt` 可以已刷新而 `queryState` 仍为 `pending`；全部待处理查询消费完后才转为 `confirmed`。

`faultFlags` 的已知位为 `0x01` 过温、`0x02` 驻波关断、`0x04` 通信超时，其他位在 `faultText` 中标为未知故障位；无故障时 `faultText` 为“无”。

两个视图均随 `state.get.data.device`、`state.changed.data.device`、MQTT `/state` 及会话事件推送上报，不增加单独的功率控制方法。开、关确认后会优先查询四个物理 PA，后台也按配置轮询；特殊源原有自动状态查询保留。功放查询应答是状态读回，不作为开启成功条件，输出是否已确认仍以对应设备开启/关闭 ACK 为准。

以下为 `data.device.powerAmplifiers` 的完整四项示例，一个 PA 已读回、其他尚无数据：

```json
[
  {"id":"wideband-1","kind":"wideband","address":1,"voltageMV":28000,"currentMA":1800,"electricalPowerW":50.4,"rfPowerDBM":36.5,"outputEnabled":true,"temperatureC":42,"faultFlags":0,"faultText":"无","heartbeatCount":23,"updatedAt":"2026-12-16T10:00:01.123456789Z","queryState":"confirmed","queryError":"","source":"actual"},
  {"id":"wideband-2","kind":"wideband","address":2,"voltageMV":null,"currentMA":null,"electricalPowerW":null,"rfPowerDBM":null,"outputEnabled":null,"temperatureC":null,"faultFlags":null,"faultText":"","heartbeatCount":null,"updatedAt":"","queryState":"stale","queryError":"尚未查询","source":""},
  {"id":"wideband-3","kind":"wideband","address":3,"voltageMV":null,"currentMA":null,"electricalPowerW":null,"rfPowerDBM":null,"outputEnabled":null,"temperatureC":null,"faultFlags":null,"faultText":"","heartbeatCount":null,"updatedAt":"","queryState":"stale","queryError":"尚未查询","source":""},
  {"id":"wideband-4","kind":"wideband","address":4,"voltageMV":null,"currentMA":null,"electricalPowerW":null,"rfPowerDBM":null,"outputEnabled":null,"temperatureC":null,"faultFlags":null,"faultText":"","heartbeatCount":null,"updatedAt":"","queryState":"stale","queryError":"尚未查询","source":""}
]
```

`data.device.signalPowers` 固定为六项，每项字段为：

| 字段 | 类型 | 含义 |
|---|---|---|
| `source` | 整数 | 数字信号源编号 1–6 |
| `name` | 字符串 | `Signal01` 至 `Signal06` |
| `powerAmplifier` | 整数或 `null` | 关联物理 PA 地址 1–4；路由未知时为 `null` |
| `routeState` | 字符串 | `fixed` 固定映射、`active` 已确认的当前活动路由、`last-known` 上次确认的历史路由、`unknown` 从未确认 |
| `reading` | 功放快照对象或 `null` | 对应物理 PA 的当前快照副本，字段同上；未知路由时为 `null` |

| 信号源 | PA 路由与状态 |
|---|---|
| Signal01 / Signal02 / Signal03 / Signal04 | 分别为 PA1 / PA2 / PA3 / PA4，`routeState=fixed` |
| Signal05 | PA4，`routeState=fixed`，与 Signal04 共享物理 PA4 读数 |
| Signal06 | 已确认开启时为相应 PA、`active`；关闭确认、断线或输出失去确认后保留上次已确认 PA、`last-known`；从未确认时为 `unknown`、PA 与 reading 均为 `null` |

`reading` 是关联 PA 的快照副本，不是该信号源的独立采样。Signal04 / Signal05 可共享 PA4，Signal06 也可复用某个 PA，因此**不能把六项 `signalPowers[].reading.electricalPowerW` 相加当作总功率**。需要总功率时应按 `powerAmplifiers` 四个物理 PA 去重计算，并保留各 PA 的未知/过期状态。

Signal06 的 `last-known` 必须标为历史路由。即使其 `reading` 因当前 PA 的其他查询刚刷新，也不代表 Signal06 正在输出。`fixed` 同样仅说明固定接线映射，不证明信号源已经开启；开启状态仍读取设备的相关控制确认字段。

以下为 `signalPowers` 中 Signal05 与初始 Signal06 两项的 JSON 摘录；完整数组始终包含上述六个源：

```json
[
  {"source":5,"name":"Signal05","powerAmplifier":4,"routeState":"fixed","reading":{"id":"wideband-4","kind":"wideband","address":4,"voltageMV":28000,"currentMA":4000,"electricalPowerW":112,"rfPowerDBM":30,"outputEnabled":true,"temperatureC":30,"faultFlags":0,"faultText":"无","heartbeatCount":14,"updatedAt":"2026-12-16T10:00:01.123456789Z","queryState":"confirmed","queryError":"","source":"actual"}},
  {"source":6,"name":"Signal06","powerAmplifier":null,"routeState":"unknown","reading":null}
]
```

### 订阅与补取

TCP 连通后自动获取并推送状态，跳过自动通道中的日志事件；需要接口日志时调用 `logs.get`，或显式 `events.subscribe` 且 `includeLogs=true`。自动状态使用 `instanceId` / `seq` 去重，并在重连时重新同步。

显式 `events.subscribe` 在同一有序业务队列中先放入 `response` 快照，再登记后续推送；响应带 `instanceId` / `seq`，之后状态事件的 `seq` 连续递增。`includeLogs=true` 还会推送 `event=log`，其游标是 `data.id`。TCP 直接在同一连接接收，可能与自动状态形成重复；MQTT 会话推送进入本客户端 `/response` 主题。

程序内存保留最近 512 条业务事件；`events.get` 用 `after` 表示最后已处理的序号，每页最多 10 条，并受总帧大小限制，下一页使用本页最后一条 `seq`。实例变化、游标过旧或单条事件过大时返回 `RESYNC_REQUIRED`，应重新获取快照。事件与日志缓冲均不跨程序重启保存。

MQTT 原生状态主题可以替代会话级订阅：先订阅状态与应答并等待 SUBACK，缓存同步期间的业务状态，调用 `state.get`，然后只应用同 `instanceId` 且 `seq` 大于快照游标的消息。重复消息丢弃；发现缺口可 `events.get` 补取，不能补取时重新取快照。若同时使用原生主题和 `events.subscribe`，同一状态会重复到达，应按上述游标去重。

业务发送队列有界，跟不上时 TCP 可能断开，MQTT 可能重连并重新同步；旧会话不会因此继续有效。实时日志允许丢弃，不能作为唯一执行确认渠道。

### 日志

接口日志最多保留最近 1000 条，单条 `payload` 最多约 16 KiB；`logs.get` 每页最多 50 条并按约 64 KiB 内容预算分页。下一页使用最后一条 `id`，不是业务 `seq`。常见来源为 `tcp`、`mqtt`、`local`、`service`、`device`；只支持 `after` 与精确 `source`，不支持时间或结果条件。过旧日志已被覆盖时没有历史存储可补，程序重启后日志游标重新开始。

每条接口日志为 `id,time,source,direction,clientId,requestId,runId,level,meaning,payload`，其中 `payload` 是字符串，可能为 JSON 或普通文本。设备新增日志也会映射为 `source=device` 的记录，包含方向、原始报文和中文含义，可通过 `logs.get`、实时日志与运维台查看；现有设备日志页面仍保留。设备报文没有可靠的业务请求关联时不会猜测 `requestId`，空关联字段表示未关联。

## 9. MQTT 5.0

本版固定使用 MQTT 5.0。页面只填写 Broker IP / 端口 / 账号 / 密码；MQTT Client ID 自动随机生成并保存，无需上级手填。以下 `B` 表示后台 `{topicPrefix}/{deviceId}`，通常形如 `dr500/v1/dr500-xxxx`；`clientId` 是上级业务请求身份，不是自动生成的 Broker Client ID。`deviceId` 可从状态中的 `settings.deviceId` 或 availability 消息识别。

| Topic | 方向 | QoS | Retain | 内容 |
|---|---|---|---|---|
| `B/clients/{clientId}/request` | 上级 → 程序 | 上级使用 1，程序订阅 1 | 必须 false | 除应用心跳外的请求 JSON |
| `B/clients/{clientId}/response` | 程序 → 上级 | 1 | false | response / accepted / result；调用 `events.subscribe` 后也包含该会话的 event 推送 |
| `B/clients/{clientId}/heartbeat` | 上级 → 程序 | 0 | 必须 false | 仅 `method=session.heartbeat` |
| `B/clients/{clientId}/heartbeat_ack` | 程序 → 上级 | 0 | false | 应用心跳 response |
| `B/state` | 程序 → 上级 | 1 | true | 最新完整 `event=state.changed`；连接初始化时发布快照 |
| `B/events` | 程序 → 上级 | 1 | false | 其他业务事件映射；当前状态主要发布到 `/state`，不可只订阅本主题等待状态 |
| `B/logs` | 程序 → 上级 | 0 | false | `event=log` 的实时接口日志 |
| `B/availability` | 程序 → 上级 | 1 | true | 中间层与 Broker 的在线状态 |

程序订阅 `B/clients/+/request` 与 `B/clients/+/heartbeat`。JSON `clientId` 必须与主题中的身份段完全相同；嵌套多余层级、别的设备主题或心跳方法与主题不匹配不会作为正常请求执行。Broker 应按每个上级身份配置对应命名空间的发布/订阅 ACL，程序不能从 JSON 推断发布者的 Broker 身份。

控制请求、查询请求和心跳的 retained 消息均被拒绝为 `RETAINED_REQUEST`，不会执行。也会拒绝过期 JSON 或到达时 MQTT Message Expiry 已为 0 的消息。上级可设置短 Message Expiry，仍需填写业务 `expiresAt`。程序不使用 MQTT Response Topic / Correlation Data 另行路由；按固定主题及 JSON `id` 关联。

中间层每次连接都强制 `Clean Start=true`、`Session Expiry Interval=0`，不恢复积压控制会话或本地离线启动队列。首次连接立即尝试；后续退避窗口依次为 1–2、2–4、4–8、8–16 秒，之后保持 15–30 秒随机退避。连接成功重新订阅并发布完整状态；旧连接世代的结果不会发往新会话。

`availability` 在线值形如 `{"online":true,"deviceId":"…","time":"…"}`，离线遗嘱形如 `{"online":false,"deviceId":"…"}`，离线遗嘱没有延迟。它只代表中间层 Broker 连接。retained 状态可能是过去快照，应结合 availability、实例、时间与设备状态，不能据此恢复 ON。

上级自己的 Broker 连接、MQTT PUBACK、Broker Keep Alive 和中间层 `/availability` 都不能替代第 4 节的应用心跳。中间层失去 Broker 连接会使该 Broker 世代的会话失效并关闭远程 owner 的输出；Broker 在线但上级消失时由应用心跳超时触发关闭。

## 10. 结果代码

| `code` | 处理方式 |
|---|---|
| `OK` | 查询成功、已受理或设备确认，须结合 `type` 判断 |
| `INVALID_ARGUMENT` | 字段、模式、频段或心跳参数无效，按 `message` 修改 |
| `UNAUTHENTICATED` | TCP Token 错误或 MQTT 主题与 JSON 身份不一致 |
| `CLIENT_IN_USE` | 身份已被其他有效会话占用，或 TCP 连接已绑定不同身份 |
| `SESSION_EXPIRED` | 会话失效或最终校验时已经过期；重新建会话 |
| `NOT_OWNER` | 尚未取得控制权，或当前由其他会话控制 |
| `EXPIRED` | 请求已过期，或心跳序号/有效期不满足规则 |
| `BUSY` | 当前输出、关闭未确认、接口配置切换等；先查询状态 |
| `DEVICE_OFFLINE` / `DEVICE_ERROR` | 设备未连接，或连接/版本操作失败 |
| `DEVICE_UNCONFIRMED` | 开启或关闭未获得所需确认；保留关闭目标并查看各路状态 |
| `CANCELLED` | 启动被关闭流程接管；继续确认关闭状态 |
| `IN_PROGRESS` | 已有关闭操作进行中，观察现有任务 |
| `ID_CONFLICT` | 当前 `clientId` 的编号已对应不同业务内容 |
| `STORAGE_ERROR` | 意图/结果记录无法保存，未确认状态不会当作已完成 |
| `INTERNAL_ERROR` | 服务内部编码异常，保留请求编号并排查服务日志 |
| `NOT_FOUND` | 当前客户端未找到所查询操作记录 |
| `RESYNC_REQUIRED` | 事件游标或消息大小无法续接，重新获取快照 |
| `RETAINED_REQUEST` | MQTT 保留请求被拒绝 |
| `NOT_SUPPORTED` | 未实现的方法 |
| `SHUTTING_DOWN` / `UNAVAILABLE` | 服务正在退出或尚未就绪 |

## 11. Python 上级 TCP Server 只读片段

以下由上级执行 `listen / accept`，等待 DR500 主动连接；接通后在同一条连接上建立认证会话、发原应用心跳和查询状态。等待应答时会接收并忽略 hello / 自动状态等异步帧。示例不取得控制权，也不连接或控制下位设备。先在 DR500 设置页填上级 IP / 端口及双方约定 Token，上级将相同 Token 放入 `DR500_TCP_TOKEN` 环境变量。下面仅为代码示例，不会由本程序自动运行。

```python
import json
import os
import socket
import struct
import time
import uuid
from datetime import datetime, timedelta, timezone

MAX_FRAME = 256 * 1024
client_id = "readonly-demo"
session_id = ""
validity_seconds = 4

def recv_exact(conn, size):
    data = bytearray()
    while len(data) < size:
        chunk = conn.recv(size - len(data))
        if not chunk:
            raise ConnectionError("中间层已断开连接")
        data.extend(chunk)
    return bytes(data)

def rpc(conn, method, params):
    request_id = uuid.uuid4().hex
    expires = datetime.now(timezone.utc) + timedelta(seconds=validity_seconds)
    request = {
        "version": 1, "type": "request", "id": request_id,
        "clientId": client_id, "sessionId": session_id, "method": method,
        "expiresAt": expires.isoformat().replace("+00:00", "Z"), "params": params,
    }
    body = json.dumps(request, ensure_ascii=False).encode("utf-8")
    if not 0 < len(body) <= MAX_FRAME:
        raise ValueError("请求长度无效")
    # 必须包含四字节长度头，不能直接 sendall(body)。
    conn.sendall(struct.pack(">I", len(body)) + body)
    while True:
        size = struct.unpack(">I", recv_exact(conn, 4))[0]
        if not 0 < size <= MAX_FRAME:
            raise ValueError("消息长度无效")
        reply = json.loads(recv_exact(conn, size).decode("utf-8"))
        if reply.get("type") == "event":
            continue  # service.hello、state.changed 等自动上报。
        if reply.get("id") == request_id and reply.get("type") == "response":
            if reply.get("code") != "OK":
                raise RuntimeError(f"{reply.get('code')}: {reply.get('message')}")
            return reply

listen_ip = os.environ.get("DR500_LISTEN_IP", "127.0.0.1")
listen_port = int(os.environ.get("DR500_LISTEN_PORT", "9000"))
with socket.create_server((listen_ip, listen_port)) as server:
    print(f"等待 DR500 连接 {listen_ip}:{listen_port}")
    conn, peer_address = server.accept()
    with conn:
        conn.settimeout(3)
        opened = rpc(conn, "session.open", {"token": os.environ["DR500_TCP_TOKEN"]})["data"]
        session_id = opened["sessionId"]
        interval = opened["heartbeatIntervalSeconds"]
        validity_seconds = min(4, opened["heartbeatTimeoutSeconds"] / 2)
        for seq in range(1, 4):
            rpc(conn, "session.heartbeat", {"seq": seq})
            state = rpc(conn, "state.get", {})["data"]
            print(json.dumps({"device": state["device"]["connection"], "powerAmplifiers": state["device"]["powerAmplifiers"], "signalPowers": state["device"]["signalPowers"], "run": state["run"]}, ensure_ascii=False))
            if seq < 3:
                time.sleep(interval)
```

持续运行的上级应独立调度心跳和接收循环，并按 `id` 分派应答/异步结果、按游标处理事件；上面片段只演示默认配置下的三次只读往返。
