# Tianyuan Unmanned Systems Ground Station (tygcs)

[中文](README.md)

A small ground control station for PX4. It is a single Go program with the web UI built in. There is nothing to install and it does not need the internet. On Windows, double-click the exe: it opens an Edge window without an address bar, and the program exits when you close that window.

"ty" comes from Tianyuan (甜源), and GCS stands for Ground Control Station.

The user interface is in Chinese.

## Features

- Links: USB serial, telemetry radio serial (a MicoAir CP210x ground unit selects 921600 baud and MAVLink 1 automatically), and UDP. Several links can be open at once; vehicles are told apart by system ID.
- Flight page (fixed-size tiles; resizing the window only rearranges them):
  - Attitude display in the style of a Boeing PFD
  - Top-down track: red is the EKF position, green is a position integrated from optical flow and the range finder only
  - Heading dial with three arrows: EKF, tilt-compensated compass, gyro integration
  - Battery: voltage gauge, current gauge (2 s smoothing, instantaneous value shown below), mAh used
  - Motors: four small EICAS-style gauges with output ratio and RPM (RPM needs bidirectional DShot)
- Annunciator strip on every page: EKF status and test ratios, GPS fix and satellite count, flight controller time, log server connection. On pages other than the flight page, a small attitude display stays in the lower right corner.
- Sound alerts: low battery (per-cell voltage, 3 s average) beeps and speaks; arming, disarming, mode changes and link loss are announced. Speech uses the browser's built-in Chinese voice.
- Tuning page grouped by loop (rate, attitude, position/velocity, stick feel, filters, battery, OSD). Before writing, it checks that the vehicle is disarmed and saves the old value to `tygcs_data/param_backups/`. After writing, it reads the value back. Every change is appended to `param_changes.log`.
- Full parameter list, MAVLink inspector (rate and fields of each message), nsh console, message list.
- Telemetry logs: each link is recorded to a `.tlog` file (same format as QGC; QGC, MAVExplorer and pymavlink can open it) in `tygcs_data/tlogs/`.
- Automatic upload: when the log server can be reached, files not yet uploaded (tlogs, parameter backups, change log) are sent once a minute. Without a connection they stay on the local disk and are sent later. When the window is closed, the current tlog is finished and one more upload is tried (up to 30 s).

What it does not do: apart from writing parameters, rebooting (both only when disarmed) and requesting message rates, it sends no commands to the vehicle. `fleet.go` has an empty interface reserved for formation control later.

## Download and run

- Windows: double-click `甜源创新地面站.exe`. If SmartScreen shows "Windows protected your PC", choose "More info → Run anyway".
- Linux: `chmod +x tygcs-linux && ./tygcs-linux`. The user must be in the `dialout` group to open serial ports.
- Use 115200 baud for the flight controller USB port.

Command line options:

| Option | Default | Meaning |
|---|---|---|
| `-listen` | `127.0.0.1:8765` | Web UI address; by default only this computer can open it |
| `-nobrowser` | false | Do not open a window |
| `-upload` | true | Upload logs automatically |
| `-sync` | set at build time | Log server addresses, comma separated, tried in order |

## Server mode

The same program with `-server` becomes a download page and log server. It has no ground station functions and does not touch serial ports:

```
tygcs -server -listen 0.0.0.0:8767 -dist ./dist -store ./uploads -logpass 123456
```

- `/` download page (files in the `-dist` folder with size and SHA-256)
- `/logs` uploaded logs grouped by computer name; needs a password (HTTP Basic, any user name)
- `/api/upload` receives uploads; needs the token injected at build time (see `token.go`)

Note: the token and the password travel in clear text on the local network. They only stop mistakes; they are not real security. Do not expose the server directly to the internet.

## Build

Go 1.22 or newer.

The log server address and the upload token are not in the source; they are injected at build time. A plain `go build` produces a version that uploads nothing. To enable uploads, put a `build.local` file (not tracked by git) in the source folder:

```
TOKEN=your-token
SYNC=http://your-server:8767
```

Then run `./build.sh`; the Windows and Linux builds go to `dist/`. Build the server with the same token, otherwise it rejects uploads. Without the script:

```
go build -o tygcs .                                                     # this computer
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o dist/甜源创新地面站.exe .
GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o dist/tygcs-linux .
```

Dependencies: [gomavlib](https://github.com/bluenviron/gomavlib) (MAVLink) and [go.bug.st/serial](https://github.com/bugst/go-serial) (serial ports).

## Known issues

- Tested on one PX4 1.17 vehicle (MicoAir H743 V2) only. Other flight controllers and firmware versions have not been tried.
- The optical flow track has no tilt compensation and no gyro bias correction. Treat it as a rough check.
- The motor output ratio assumes DShot values 109–1999. It is wrong for PWM ESCs.
- On Windows, finishing the log and uploading when the window is closed has not been tested yet.
- Logs are never deleted automatically. Over USB they grow by about 100 MB per hour.

## API (for scripts)

- `GET /api/state`, `GET /api/stream` (SSE, 20 Hz)
- `GET /api/v/{sys}/params`, `POST /api/v/{sys}/param {name,value}`
- `POST /api/v/{sys}/shell {cmd,wait}`, `POST /api/v/{sys}/reboot`
- `GET /api/inspector?detail=sys/comp/msgid`, `POST /api/v/{sys}/track/reset`

Tianyuan Innovation · tyinno.com
