# 甜源创新无人系统地面站（tygcs）

[English](README.en.md)

给 PX4 飞控用的一个小地面站。Go 写的单个程序，网页界面打包在程序里，不用安装，也不用联网。Windows 上双击 exe，会用 Edge 打开一个没有地址栏的窗口；关掉窗口，程序就退出。

名字里的 ty 取自"甜源"，GCS 是 Ground Control Station（地面站）。

## 能做什么

- 连接：USB 串口、数传串口（微空科技 CP210x 地面端会自动选 921600 + MAVLink1）、UDP。可以同时开多条链路，多架飞机按 sysid 区分。
- 飞行页（固定大小的磁贴，拉窗口只重新排列）：
  - 姿态仪（仿波音 PFD）
  - 水平轨迹俯视图：红线是 EKF 估计位置，绿线是只用光流和测距积分出来的位置
  - 航向罗盘：EKF、罗盘倾斜补偿后的航向、陀螺积分航向三根箭头
  - 电池：电压表、电流表（2 s 平滑，另显示瞬时值）、已用 mAh
  - 电机：4 个仿 EICAS 小表，显示输出比例和转速（转速要开双向 DShot）
- 警告灯板：EKF 状态和检验比、GPS 定位和卫星数、飞控时间、日志服务器连接状态。所有页面都显示；不在飞行页时，右下角有一个小姿态仪。
- 声音提醒：低电压（按单节电压，3 s 平均）会"滴滴"并语音播报；另外播报解锁、上锁、模式切换、飞控断开。语音用浏览器自带的中文语音。
- 调参页：按环分组（角速度环、角度环、位置/速度环、手感、滤波、电池、图传 OSD）。写入前检查飞机未解锁，旧值备份到 `tygcs_data/param_backups/`，写入后读回核对，每次修改记到 `param_changes.log`。
- 全部参数、MAVLink 原始数据（每种消息的频率和字段）、nsh 控制台、消息列表。
- 遥测日志：每条链路录成 `.tlog`（格式和 QGC 相同，QGC、MAVExplorer、pymavlink 都能打开），放在 `tygcs_data/tlogs/`。
- 自动上传：能连上日志服务器时，每分钟把还没传过的 tlog、参数备份、修改记录传上去。连不上就先存在本机，连上后补传。关窗口时会先收尾日志，再传一次（最多等 30 s）。

不做的事：除了写参数、重启（都要求未解锁）和请求数据流频率之外，不向飞机发送任何控制指令。`fleet.go` 里给以后的编队控制留了接口，目前是空的。

## 下载和运行

- Windows：双击 `甜源创新地面站.exe`。第一次运行如果提示"已保护你的电脑"，点"更多信息 → 仍要运行"。
- Linux：`chmod +x tygcs-linux && ./tygcs-linux`。用户要在 `dialout` 组里才能打开串口。
- 飞控 USB 选 115200。

启动参数：

| 参数 | 默认 | 说明 |
|---|---|---|
| `-listen` | `127.0.0.1:8765` | 网页监听地址，默认只有本机能打开 |
| `-nobrowser` | false | 不自动打开窗口 |
| `-upload` | true | 是否自动上传日志 |
| `-sync` | 编译时注入 | 日志服务器地址，逗号分隔，按顺序试 |

## 服务端模式

同一个程序加 `-server` 就成了下载页和日志服务器，不带地面站功能，不碰串口：

```
tygcs -server -listen 0.0.0.0:8767 -dist ./dist -store ./uploads -logpass 123456
```

- `/` 下载页（列出 `-dist` 目录里的文件、大小、SHA-256）
- `/logs` 按电脑名列出上传的日志，要密码（HTTP Basic，用户名随意）
- `/api/upload` 接收上传，要口令（编译时注入，见 `token.go`）

注意：口令和密码都是明文走内网，只能挡住误操作，不是正式的安全措施。不要把服务端直接开到公网上。

## 编译

需要 Go 1.22 以上。

日志服务器地址和上传口令不在源码里，编译时注入。直接 `go build` 编出来的版本不会上传日志。要上传，在源码目录放一个 `build.local`（不进仓库）：

```
TOKEN=自己定一个口令
SYNC=http://你的服务器:8767
```

然后运行 `./build.sh`，Windows 版和 Linux 版会输出到 `dist/`。服务端也要用同一个口令编译，否则会拒收上传。也可以不用脚本：

```
go build -o tygcs .                                                     # 本机
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o dist/甜源创新地面站.exe .
GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o dist/tygcs-linux .
```

依赖：[gomavlib](https://github.com/bluenviron/gomavlib)（MAVLink）、[go.bug.st/serial](https://github.com/bugst/go-serial)（串口）。

## 已知问题

- 只在一架 PX4 1.17（MicoAir H743 V2）上测过。别的飞控和固件版本没试过。
- 光流轨迹没有做倾角补偿和陀螺零偏修正，只能看个大概。
- 电机输出比例按 DShot 值 109–1999 换算，用 PWM 电调时不准。
- Windows 上关窗口时的日志收尾和自动上传还没实测。
- 日志不会自动清理。USB 连接时每小时大约 100 MB。

## 接口（给脚本用）

- `GET /api/state`、`GET /api/stream`（SSE，20 Hz）
- `GET /api/v/{sys}/params`、`POST /api/v/{sys}/param {name,value}`
- `POST /api/v/{sys}/shell {cmd,wait}`、`POST /api/v/{sys}/reboot`
- `GET /api/inspector?detail=sys/comp/msgid`、`POST /api/v/{sys}/track/reset`

甜源创新 · tyinno.com
