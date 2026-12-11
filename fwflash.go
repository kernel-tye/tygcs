package main

// 「固件」页：用 PX4 bootloader 协议刷固件（照 PX4 Tools/px_uploader.py 写的）。
//
// 流程：飞机未解锁 → 先存一份全部参数 → 发 MAVLink 重启到 bootloader → 断开链路、让出串口 →
// 在串口列表里找 bootloader（MicoAir 的 bootloader 是 3162:004b，应用是 1b8c:0036；也会试新出现的口）→
// 同步 → 读板子 ID、flash 大小 → 擦除 → 分块写入 → 用 CRC 校验 → 重启 → 等飞控回来，按原参数重连。
// 参数存在 SD 卡上，刷固件不会丢。

import (
	"bytes"
	"compress/zlib"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gomavlib/v3/pkg/dialects/common"
	"go.bug.st/serial"
)

//go:embed fw
var fwFS embed.FS

// 本固件允许刷的板子 ID。MicoAir H743 V2 是 1179；2026-12 买的新板硬件是 V2，但出厂 bootloader 报 1299（V3），
// 当时用 px_uploader --force 刷的 V2 固件，传感器、SD 卡都正常。1299 要在网页上再确认一次。
var fwBoardOK = map[uint32]string{1179: "", 1299: "bootloader 报的是 MicoAir H743 V3（1299）。我们那块新板就是这样：硬件是 V2、bootloader 是 V3，刷 V2 固件正常。如果你的板子真是 V3 硬件，刷完会缺传感器，需要换回 V3 固件。"}

type FwImage struct {
	BoardID   uint32 `json:"board_id"`
	ImageSize int    `json:"image_size"`
	MaxSize   int    `json:"image_maxsize"`
	BuildTime int64  `json:"build_time"`
	GitHash   string `json:"git_hash"`
	Summary   string `json:"summary"`
	Desc      string `json:"description"`
	Image     string `json:"image"`
	Name      string `json:"-"`
	bin       []byte
}

func (f *FwImage) Info() map[string]any {
	return map[string]any{"name": f.Name, "board_id": f.BoardID, "size": f.ImageSize, "max": f.MaxSize,
		"build_time": time.Unix(f.BuildTime, 0).UTC().Format("2006-01-02 15:04:05 UTC"), "build_unix": f.BuildTime,
		"git": f.GitHash, "summary": f.Summary}
}

func parsePx4(name string, b []byte) (*FwImage, error) {
	var f FwImage
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("不是 .px4 固件文件: %v", err)
	}
	z, err := base64.StdEncoding.DecodeString(f.Image)
	if err != nil {
		return nil, fmt.Errorf("固件 image 字段解码失败: %v", err)
	}
	r, err := zlib.NewReader(bytes.NewReader(z))
	if err != nil {
		return nil, fmt.Errorf("固件解压失败: %v", err)
	}
	bin, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("固件解压失败: %v", err)
	}
	for len(bin)%4 != 0 {
		bin = append(bin, 0xff)
	}
	if f.ImageSize > 0 && len(bin) < f.ImageSize {
		return nil, fmt.Errorf("固件大小不对（%d < %d）", len(bin), f.ImageSize)
	}
	f.bin, f.Name, f.Image = bin, name, ""
	return &f, nil
}

func builtinFw() *FwImage {
	b, err := fwFS.ReadFile("fw/firmware.px4")
	if err != nil {
		return nil
	}
	f, err := parsePx4("内置固件", b)
	if err != nil {
		log.Printf("内置固件解析失败: %v", err)
		return nil
	}
	return f
}

// bootloader 用的 CRC：标准 CRC32 表，但初值 0、不取反（px_uploader.py 的 __crc32）。
// Go 的 crc32.Update(c) = ^raw(^c)，所以 raw(s) = ^Update(^s)。
func blCRC(img []byte, flashSize int) uint32 {
	s := ^crc32.Update(^uint32(0), crc32.IEEETable, img)
	pad := []byte{0xff, 0xff, 0xff, 0xff}
	for i := len(img); i < flashSize; i += 4 {
		s = ^crc32.Update(^s, crc32.IEEETable, pad)
	}
	return s
}

// ---------------- 刷写任务 ----------------

type FwJob struct {
	mu      sync.Mutex
	Running bool     `json:"running"`
	Phase   string   `json:"phase"`
	Pct     float64  `json:"pct"`
	Log     []string `json:"log"`
	Err     string   `json:"err"`
	Done    bool     `json:"done"`
	Start   time.Time
}

var fwJob FwJob

func (j *FwJob) logf(f string, a ...any) {
	s := fmt.Sprintf(f, a...)
	log.Printf("[固件] %s", s)
	j.mu.Lock()
	j.Log = append(j.Log, time.Now().Format("15:04:05 ")+s)
	j.mu.Unlock()
}
func (j *FwJob) set(phase string, pct float64) {
	j.mu.Lock()
	j.Phase, j.Pct = phase, pct
	j.mu.Unlock()
}
func (j *FwJob) Snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	return map[string]any{"running": j.Running, "phase": j.Phase, "pct": j.Pct, "log": append([]string(nil), j.Log...), "err": j.Err, "done": j.Done}
}

// 网页上选的固件（内置或上传的）
var (
	fwUpMu sync.Mutex
	fwUp   *FwImage
)

type FlashReq struct {
	Sys    int    `json:"sys"`    // 0 = 飞控已在 bootloader，直接找
	Source string `json:"source"` // builtin | upload
	Force  bool   `json:"force"`  // 板子 ID 要再确认的情况
}

func (m *Manager) StartFlash(r FlashReq) error {
	var fw *FwImage
	switch r.Source {
	case "builtin":
		fw = builtinFw()
		if fw == nil {
			return fmt.Errorf("这个版本的地面站没有内置固件")
		}
	case "upload":
		fwUpMu.Lock()
		fw = fwUp
		fwUpMu.Unlock()
		if fw == nil {
			return fmt.Errorf("还没有选固件文件")
		}
	default:
		return fmt.Errorf("固件来源不对")
	}
	var v *Vehicle
	var req LinkReq
	if r.Sys > 0 {
		v = m.Vehicle(uint8(r.Sys))
		if v == nil {
			return fmt.Errorf("没有 sysid=%d 的飞机", r.Sys)
		}
		if v.Armed() {
			return fmt.Errorf("飞机已解锁，拒绝刷固件")
		}
		v.mu.Lock()
		l := v.link
		v.mu.Unlock()
		if l == nil || l.Kind != "serial" {
			return fmt.Errorf("刷固件要用 USB 线直连飞控（现在不是串口连接）")
		}
		if !isFcUSB(l.req.Device) {
			return fmt.Errorf("%s 看起来不是飞控 USB 口（数传不能刷固件），请用 USB 线直连", l.req.Device)
		}
		req = l.req
	}
	fwJob.mu.Lock()
	if fwJob.Running {
		fwJob.mu.Unlock()
		return fmt.Errorf("正在刷写")
	}
	fwJob.Running, fwJob.Done, fwJob.Err, fwJob.Log, fwJob.Pct, fwJob.Phase, fwJob.Start = true, false, "", nil, 0, "准备", time.Now()
	fwJob.mu.Unlock()
	go func() {
		err := m.flash(v, req, fw, r.Force)
		fwJob.mu.Lock()
		fwJob.Running, fwJob.Done = false, true
		if err != nil {
			fwJob.Err = err.Error()
		}
		fwJob.mu.Unlock()
		if err != nil {
			fwJob.logf("失败：%v", err)
		}
	}()
	return nil
}

func isFcUSB(dev string) bool {
	for _, p := range listPorts() {
		if p.Name == dev {
			return p.VID == "1b8c" || p.VID == "26ac" || p.VID == "3162"
		}
	}
	return false
}

func (m *Manager) flash(v *Vehicle, req LinkReq, fw *FwImage, force bool) (err error) {
	err = m.flashInner(v, req, fw, force)
	if err != nil && req.Device != "" {
		// 失败时（包括要确认板子 ID）飞控多半已经重启回原固件，或者还停在 bootloader；能连就连回去
		m.reconnect(req, 15*time.Second)
	}
	return err
}

// 等应用固件的串口出现（不是 bootloader 的 3162），按原参数重连。
func (m *Manager) reconnect(req LinkReq, wait time.Duration) bool {
	dl := time.Now().Add(wait)
	for time.Now().Before(dl) {
		time.Sleep(time.Second)
		for _, p := range listPorts() {
			if p.Name == req.Device && p.VID != "3162" {
				time.Sleep(1500 * time.Millisecond)
				if l, err := m.AddLink(req); err == nil {
					fwJob.logf("已重新连接 %s", req.Device)
					go func() { // 飞机对象还在，不会触发“新发现飞机”的自动读参数，这里补读
						time.Sleep(3 * time.Second)
						m.mu.Lock()
						var vs []*Vehicle
						for _, v := range m.vehicles {
							if v.link == l {
								vs = append(vs, v)
							}
						}
						m.mu.Unlock()
						for _, v := range vs {
							v.FetchParams()
						}
					}()
					return true
				}
			}
		}
	}
	fwJob.logf("%.0f 秒内没等到 %s，请手动连接", wait.Seconds(), req.Device)
	return false
}

func (m *Manager) flashInner(v *Vehicle, req LinkReq, fw *FwImage, force bool) error {
	j := &fwJob
	j.logf("固件：%s，板子 ID %d，%d 字节，编译时间 %s", fw.Name, fw.BoardID, fw.ImageSize, time.Unix(fw.BuildTime, 0).UTC().Format("2006-01-02 15:04 UTC"))
	before := map[string]bool{}
	for _, p := range listPorts() {
		before[p.Name] = true
	}
	if v != nil {
		j.set("备份参数", 2)
		v.mu.Lock()
		got, total := len(v.paramByIndex), v.paramCount
		v.mu.Unlock()
		if total == 0 || got < total {
			j.logf("先从飞控读取全部参数（%d/%d）", got, total)
			v.FetchParams()
			v.mu.Lock()
			got, total = len(v.paramByIndex), v.paramCount
			v.mu.Unlock()
		}
		if total > 0 && got >= total {
			if fn, err := v.SaveSnapshot(); err == nil {
				j.logf("刷之前已存全部参数（%d 项）：%s", got, filepath.Base(fn))
			} else {
				j.logf("参数存档失败（%v），继续；参数在 SD 卡上，刷固件不会丢", err)
			}
		} else {
			j.logf("参数没读全（%d/%d），没存档，继续；参数在 SD 卡上，刷固件不会丢", got, total)
		}
		j.set("重启到 bootloader", 4)
		_ = v.send(&common.MessageCommandLong{TargetSystem: v.Sys, TargetComponent: 1,
			Command: common.MAV_CMD_PREFLIGHT_REBOOT_SHUTDOWN, Param1: 3})
		j.logf("已请求飞控重启到 bootloader，断开 %s", req.Device)
		time.Sleep(300 * time.Millisecond)
		m.mu.Lock()
		var lid int
		for id, l := range m.links {
			if l.req.Device == req.Device && l.Kind == "serial" {
				lid = id
			}
		}
		m.mu.Unlock()
		if lid > 0 {
			m.RemoveLink(lid)
		}
		time.Sleep(700 * time.Millisecond)
	}

	j.set("寻找 bootloader", 6)
	bl, dev, err := findBootloader(before, req.Device, 20*time.Second)
	if err != nil {
		return err
	}
	defer bl.p.Close()
	j.logf("在 %s 找到 bootloader：协议版本 %d，板子 ID %d，flash %d 字节", dev, bl.rev, bl.board, bl.flash)
	if bl.board != fw.BoardID {
		why, ok := fwBoardOK[bl.board]
		if !ok || why == "" || fw.BoardID != 1179 { // 只放行“V2 固件刷到报 V3 的板子”这一种
			_ = bl.reboot()
			return fmt.Errorf("固件是给板子 ID %d 的，这块板子是 %d，不能刷（已让飞控重启回原固件）", fw.BoardID, bl.board)
		}
		if !force {
			_ = bl.reboot()
			return fmt.Errorf("NEED_FORCE:%s", why)
		}
		j.logf("板子 ID %d 和固件 %d 不同，已确认继续：%s", bl.board, fw.BoardID, why)
	}
	if len(fw.bin) > int(bl.flash) {
		_ = bl.reboot()
		return fmt.Errorf("固件 %d 字节，比板子 flash %d 大", len(fw.bin), bl.flash)
	}

	j.set("擦除（约 10–20 秒）", 10)
	t0 := time.Now()
	if err := bl.erase(func(s float64) { j.set("擦除（约 10–20 秒）", 10+math_min(s/15, 1)*15) }); err != nil {
		return fmt.Errorf("擦除失败: %v（飞控停在 bootloader，可以再点一次刷写）", err)
	}
	j.logf("擦除完成，用时 %.1f s", time.Since(t0).Seconds())

	t0 = time.Now()
	n := len(fw.bin)
	for off := 0; off < n; off += blProgMax {
		end := off + blProgMax
		if end > n {
			end = n
		}
		if err := bl.prog(fw.bin[off:end]); err != nil {
			return fmt.Errorf("写入第 %d 字节处失败: %v（飞控停在 bootloader，可以再点一次刷写）", off, err)
		}
		if (off/blProgMax)%40 == 0 {
			j.set("写入", 25+70*float64(end)/float64(n))
		}
	}
	j.logf("写入完成，用时 %.1f s", time.Since(t0).Seconds())

	j.set("校验", 96)
	if bl.rev >= 3 {
		want := blCRC(fw.bin, int(bl.flash))
		got, err := bl.crc()
		if err != nil {
			return fmt.Errorf("读 CRC 失败: %v", err)
		}
		if got != want {
			return fmt.Errorf("CRC 不一致：飞控 %08x，应为 %08x（飞控停在 bootloader，可以再点一次刷写）", got, want)
		}
		j.logf("CRC 校验通过 %08x", got)
	} else {
		j.logf("bootloader 协议版本 %d 不支持 CRC 校验，跳过", bl.rev)
	}
	j.set("重启", 98)
	if err := bl.reboot(); err != nil {
		j.logf("重启命令没收到确认（%v），一般不影响", err)
	}
	bl.p.Close()
	j.logf("刷写完成，飞控重启中")

	if req.Device != "" {
		j.set("等飞控回来", 99)
		m.reconnect(req, 25*time.Second)
	}
	j.set("完成", 100)
	return nil
}

func math_min(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

// ---------------- bootloader 协议 ----------------

const (
	blInsync   = 0x12
	blEOC      = 0x20
	blOK       = 0x10
	blFailed   = 0x11
	blInvalid  = 0x13
	blGetSync  = 0x21
	blGetDev   = 0x22
	blErase    = 0x23
	blProgM    = 0x27
	blGetCRC   = 0x29
	blReboot   = 0x30
	blProgMax  = 252
	blInfoRev  = 1
	blInfoID   = 2
	blInfoSize = 4
)

type blPort struct {
	p                 serial.Port
	rev, board, flash uint32
}

func (b *blPort) recv(n int, to time.Duration) ([]byte, error) {
	out := make([]byte, 0, n)
	buf := make([]byte, n)
	dl := time.Now().Add(to)
	for len(out) < n {
		if time.Now().After(dl) {
			return out, fmt.Errorf("等待回复超时")
		}
		_ = b.p.SetReadTimeout(50 * time.Millisecond)
		k, err := b.p.Read(buf[:n-len(out)])
		if err != nil {
			return out, err
		}
		out = append(out, buf[:k]...)
	}
	return out, nil
}

func (b *blPort) getSync(to time.Duration) error {
	r, err := b.recv(2, to)
	if err != nil {
		return err
	}
	if r[0] != blInsync {
		return fmt.Errorf("回复 %02x，不是 INSYNC", r[0])
	}
	switch r[1] {
	case blOK:
		return nil
	case blInvalid:
		return fmt.Errorf("bootloader 报 INVALID")
	case blFailed:
		return fmt.Errorf("bootloader 报 FAILED")
	}
	return fmt.Errorf("回复 %02x，不是 OK", r[1])
}

func (b *blPort) sync() error {
	_ = b.p.ResetInputBuffer()
	if _, err := b.p.Write([]byte{blGetSync, blEOC}); err != nil {
		return err
	}
	return b.getSync(500 * time.Millisecond)
}

func (b *blPort) info(param byte) (uint32, error) {
	if _, err := b.p.Write([]byte{blGetDev, param, blEOC}); err != nil {
		return 0, err
	}
	r, err := b.recv(4, time.Second)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(r), b.getSync(time.Second)
}

func (b *blPort) erase(prog func(float64)) error {
	if _, err := b.p.Write([]byte{blErase, blEOC}); err != nil {
		return err
	}
	t0 := time.Now()
	for time.Since(t0) < 30*time.Second {
		prog(time.Since(t0).Seconds())
		if err := b.getSync(500 * time.Millisecond); err == nil {
			return nil
		} else if !strings.Contains(err.Error(), "超时") {
			return err
		}
	}
	return fmt.Errorf("30 秒没擦完")
}

func (b *blPort) prog(d []byte) error {
	msg := append([]byte{blProgM, byte(len(d))}, d...)
	msg = append(msg, blEOC)
	if _, err := b.p.Write(msg); err != nil {
		return err
	}
	return b.getSync(2 * time.Second)
}

func (b *blPort) crc() (uint32, error) {
	if _, err := b.p.Write([]byte{blGetCRC, blEOC}); err != nil {
		return 0, err
	}
	r, err := b.recv(4, 5*time.Second)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(r), b.getSync(time.Second)
}

func (b *blPort) reboot() error {
	if _, err := b.p.Write([]byte{blReboot, blEOC}); err != nil {
		return err
	}
	if b.rev >= 3 {
		return b.getSync(time.Second)
	}
	return nil
}

func openBL(dev string) (*blPort, error) {
	p, err := serial.Open(dev, &serial.Mode{BaudRate: 115200})
	if err != nil {
		return nil, err
	}
	b := &blPort{p: p}
	ok := false
	for i := 0; i < 4 && !ok; i++ {
		ok = b.sync() == nil
	}
	if !ok {
		p.Close()
		return nil, fmt.Errorf("没有 bootloader 回应")
	}
	if b.rev, err = b.info(blInfoRev); err == nil {
		if b.board, err = b.info(blInfoID); err == nil {
			b.flash, err = b.info(blInfoSize)
		}
	}
	if err != nil {
		p.Close()
		return nil, fmt.Errorf("读板子信息失败: %v", err)
	}
	if b.rev < 2 || b.rev > 5 {
		fwJob.logf("bootloader 协议版本 %d 不在 2–5，照常尝试", b.rev)
	}
	return b, nil
}

// 找 bootloader：优先 3162 开头的口，其次重启前没有的新口，最后原来的口。
func findBootloader(before map[string]bool, prev string, wait time.Duration) (*blPort, string, error) {
	dl := time.Now().Add(wait)
	tried := map[string]time.Time{}
	for time.Now().Before(dl) {
		var cand []string
		for _, p := range listPorts() {
			if p.VID == "3162" || p.VID == "1b8c" || p.VID == "26ac" || !before[p.Name] || p.Name == prev {
				cand = append(cand, p.Name)
			}
		}
		for _, d := range cand {
			if t, ok := tried[d]; ok && time.Since(t) < 700*time.Millisecond {
				continue
			}
			tried[d] = time.Now()
			if b, err := openBL(d); err == nil {
				return b, d, nil
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return nil, "", fmt.Errorf("%.0f 秒内没找到 bootloader。拔掉 USB 再插上，然后马上点“刷写”（bootloader 只停留几秒）", wait.Seconds())
}
