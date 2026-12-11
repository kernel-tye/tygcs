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

- Single-vehicle control page: build a flight program from Blockly blocks (take off, hover, move, turn, land). The program runs in the Go backend; the web page only edits and displays it. Before running, a dry run checks the safety radius, altitude and speed. During the run it sends Offboard setpoints at 20 Hz, with velocity only in the horizontal direction. It aborts and switches to Position mode when position or attitude data stop, the vehicle leaves the safety circle, goes too high or too low, flies too fast, or the battery is low. A position or heading jump caused by an EKF reset or instance switch does not abort the run: the targets are shifted by the same amount, and only a fourth jump in one run aborts it. Any stick input from the RC transmitter hands control back to the pilot, and the program does not take it back. Each run is recorded in `tygcs_data/runs/`. On a real vehicle the ground station never arms; arm with the RC transmitter.
- Firmware page:
  - Flash firmware with the PX4 bootloader protocol, either the built-in image or a chosen `.px4` file. Needs a direct USB connection and a disarmed vehicle. All parameters are saved first, the flash is checked by CRC, and the link reconnects afterwards. A board ID mismatch is refused; for MicoAir H743 V2 hardware with a V3 bootloader, the page explains the case and asks for confirmation first.
  - Parameter backup: read all parameters again and save them; files can be downloaded.
  - Sync reference parameters: compare with the built-in parameters of a reference vehicle, list the differences, and write the ticked ones. Motor-related values (`CA_*`, PWM, DShot, hover thrust), per-vehicle calibration (`CAL_*`, level, voltage divider, RC channels) and identity (`MAV_SYS_ID` and similar) are never synced. A full backup is saved before writing, and every value is read back.
  - The built-in firmware and reference parameters are `fw/firmware.px4` and `fw/ref_params.json`. They are embedded at build time and are not in the repository (see `fw/README.md`).
- Automatic update: at start-up (before the window opens) and every 10 minutes while running, it asks the log server for a new version. A new version must carry an ed25519 signature (the public key is injected at build time; the private key stays on the publisher's computer), otherwise it is not installed. At start-up a new version is installed and started at once. While running, the annunciator only shows that a new version is ready, and it restarts when clicked. It will not restart while a vehicle is armed, a control program is running, or firmware flashing or parameter sync is in progress.

Apart from single-vehicle control, writing parameters, rebooting and flashing firmware (the last three only when disarmed), and requesting message rates, it sends no other commands to the vehicle. `fleet.go` has an empty interface reserved for formation control later.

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

Then run `./build.sh`; the Windows and Linux builds go to `dist/`. If an update signing key exists (default `~/.config/tygcs/update_ed25519`, created with `go run ./cmd/tysign -gen PATH`), the two builds in `dist/` get the build time and public key, a `.sig` file is written next to each, and these builds update themselves. Copy `dist/*` together with the `.sig` files to the server's dist directory to publish a new version. Build the server with the same token, otherwise it rejects uploads. Without the script:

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
