# 信号控制系统 Web 版

## 使用

- 访问 `http://192.168.100.101/` 直接打开地图。所有网页和 HTTP 接口均无需登录。任何能访问该地址的客户端均可读取定位和日志、修改设置和控制设备，请仅在可信局域网使用。
- 每次打开默认使用高德卫星图，由浏览器直接取图。右上角可切换高德道路、Google 卫星或 Google 道路。选择板卡取图时，浏览器使用原系统 8081 端口的瓦片代理，板卡需要可用的外网和 DNS。没有离线底图。
- 点击“操作台”可在地图上展开控制面板。窄屏从下方展开。放大、还原和收起都保留当前页的配置。收起或关闭网页不会停止板卡上的任务。需要停止输出时，请使用面板的关闭按钮并等待设备确认。
- SSH、TCP 和 MQTT 各自保留原有的认证设置。服务默认不主动连接下位设备。上次任务未确认关闭时，沿用原程序的恢复流程。

## 设置衰减值

在“操作台”的六路功率读数右侧点击“设置衰减值”。滑块和输入框只修改草稿，每次点击只提交对应通道。数值越大，信号越弱。设备未连接时可以先编辑，连接后需手动提交。输出配置锁定或远程客户端持有控制权时暂停操作。

| 通道 | 范围 | 使用方式 |
| --- | --- | --- |
| Signal01～04 功放 ATT | 0～10 整数档 | 点击“读取”获得设备值，点击“保存”写入。收到通道和档位匹配的应答才显示“已保存”。超时后请重新读取。 |
| Signal05 数字源 | 10～40 dB，最多三位小数 | “上次下发”显示本机向该 IP 和端口成功发送的最近一次衰减值。记录在服务重启后保留，重连时不会自动重发。首次使用显示“暂无下发记录”。 |
| Signal06 数字源 | 手动范围同 Signal05 | 选择波形和 Signal06 频段后显示“自动预设”。运行期间按当前任务显示。手动下发后，本次连接沿用手动值。点击“恢复自动”或断开连接可清除手动设置，下次启动时写入预设。 |

数字源协议未定义衰减读回。下发记录只说明报文已发送，自动预设只说明启动时计划使用的值。灰色参考值不会作为手动输入提交。自动预设可以低于手动范围的下限。Signal05 的记录保存在板卡状态目录的 `signal05-attenuation.json` 中，通过 `device.attenuation[4].lastSentDB` 返回。没有记录时省略该字段。

Web 接口 `POST /api/attenuation` 接收 JSON。字段 `source` 为通道号 1～6，`action` 为 `read`、`write` 或 `auto`。只有写入时需要数值字段 `value`。通过 `GET /api/state` 的 `device.attenuation` 查看六路状态，按 Signal01～06 顺序排列。各浏览器共享设备状态。

Signal01 写入 5 档对应 `7E 15 01 24 00 03 01 01 05 BC 7F`。应答 `7E 15 01 24 00 02 01 05 BE 7F` 表示通道 1 已保存 5 档。设备文档第 4.1.8 节读取示例的应答校验字节为 `C6`，按工程现有校验算法应为 `BF`。仍使用原有校验规则，联调时以实机报文核对。

## 定位状态

服务使用 `/dev/serial/by-id/usb-1a86_USB_Serial-if00-port0` 以 115200 8N1 只读接收 NMEA 数据，多个浏览器共享同一个读取进程。模块重新插入后服务会自动重连。地图使用参考工程 `uav_defender_web` 的 Leaflet 1.9.4、在线瓦片地址和高德坐标转换逻辑。面板与 API 始终显示 WGS-84 坐标，高德图层只转换标记位置。

| status | 含义 |
| --- | --- |
| fixed | 有效定位，读取 fix.latitude、fix.longitude，可选 altitudeM、hdop 和 quality |
| searching | 收到报文但没有有效定位，检查 antenna 和 satellitesUsed |
| no_data | 串口已打开，尚未收到或超过 4 秒未收到有效报文 |
| disconnected | 无法打开串口或串口已断开 |

失锁、串口断开或坐标超过 4 秒未更新时，`fix` 为 `null`。告警 `ANTENNA OPEN` 表示模块报告天线开路，请检查天线及馈线。等待定位时显示区域概览。首次定位会自动居中，手动拖动或缩放后可用定位按钮回到设备位置。

## 构建与部署

从仓库的 `wails` 目录执行。使用模块指定的 Go 版本。桌面版保持原来的构建方式。

```sh
go test ./...
go test -tags server ./...
node --test tests/*.test.mjs
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags server -trimpath -ldflags='-s -w' -o bin/dr500-web .
scp bin/dr500-web deploy/dr500-web.service root@192.168.100.101:/tmp/
```

在板卡上执行以下命令。更新前确认设备已停止输出、没有待确认任务，并在操作台断开下位设备。替换板卡时需要核对服务文件内的监听 IP 和串口链接。

```sh
set -eu
install -d -m 0755 /opt/dr500
install -m 0755 /tmp/dr500-web /opt/dr500/dr500-web.new
mv /opt/dr500/dr500-web.new /opt/dr500/dr500-web
install -m 0644 /tmp/dr500-web.service /etc/systemd/system/dr500-web.service
systemctl daemon-reload
systemctl enable dr500-web.service
systemctl restart dr500-web.service
systemctl status dr500-web.service --no-pager
curl -fsS http://192.168.100.101/api/position
```

服务用 systemd 动态用户运行，配置和任务记录保存在 `/var/lib/dr500`。排障时可用 `journalctl -u dr500-web -n 50` 查看最近日志。不要在服务运行时另开程序读取同一串口。
