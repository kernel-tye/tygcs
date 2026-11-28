package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gomavlib/v3/pkg/dialect"
	"github.com/bluenviron/gomavlib/v3/pkg/dialects/common"
	"github.com/bluenviron/gomavlib/v3/pkg/frame"
)

// 遥测日志（.tlog，和 QGC 同格式）：每帧 = 8 字节大端 Unix 微秒时间戳 + 原始 MAVLink 帧。
// pymavlink / QGC / MAVExplorer 都能直接打开。
// 录制中的文件叫 *.tlog.part，录完（断开、程序退出、每 30 分钟）改名为 *.tlog，再由 sync.go 上传。

const tlogRotate = 30 * time.Minute

var tlogDialect = func() *dialect.ReadWriter {
	rw, err := dialect.NewReadWriter(common.Dialect)
	if err != nil {
		log.Fatal(err)
	}
	return rw
}()

func tlogDir() string { return filepath.Join(dataDir(), "tlogs") }

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

type tlogRec struct {
	mu    sync.Mutex
	desc  string
	f     *os.File
	bw    *bufio.Writer
	fw    *frame.Writer
	buf   bytes.Buffer
	path  string
	start time.Time
	n     int64
}

func newTlogRec(desc string) *tlogRec {
	t := &tlogRec{desc: desc}
	t.fw = &frame.Writer{ByteWriter: &t.buf, DialectRW: tlogDialect}
	if err := t.fw.Initialize(); err != nil {
		log.Printf("tlog: %v", err)
		return nil
	}
	return t
}

func (t *tlogRec) openLocked() error {
	if err := os.MkdirAll(tlogDir(), 0o755); err != nil {
		return err
	}
	name := strings.Trim(unsafeName.ReplaceAllString(t.desc, "_"), "_")
	t.start = time.Now()
	t.path = filepath.Join(tlogDir(), t.start.Format("20060102_150405")+"_"+name+".tlog.part")
	f, err := os.Create(t.path)
	if err != nil {
		return err
	}
	t.f, t.bw, t.n = f, bufio.NewWriterSize(f, 64<<10), 0
	return nil
}

// closeLocked 收尾：刷盘并把 .part 改名为 .tlog；空文件直接删掉。
func (t *tlogRec) closeLocked() {
	if t.f == nil {
		return
	}
	_ = t.bw.Flush()
	_ = t.f.Close()
	if t.n == 0 {
		_ = os.Remove(t.path)
	} else {
		_ = os.Rename(t.path, strings.TrimSuffix(t.path, ".part"))
	}
	t.f, t.bw = nil, nil
}

// write 必须在 handleFrame 之后调用：frame.Writer 会把帧里的消息替换成编码后的原始数据。
func (t *tlogRec) write(fr frame.Frame) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	defer func() { _ = recover() }() // 录日志出错不能影响地面站本身
	if t.f != nil && time.Since(t.start) > tlogRotate {
		t.closeLocked()
	}
	if t.f == nil {
		if err := t.openLocked(); err != nil {
			log.Printf("tlog 打不开: %v", err)
			return
		}
	}
	t.buf.Reset()
	if err := t.fw.Write(fr); err != nil {
		return
	}
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], uint64(time.Now().UnixMicro()))
	_, _ = t.bw.Write(ts[:])
	_, _ = t.bw.Write(t.buf.Bytes())
	t.n++
	if t.n%500 == 0 {
		_ = t.bw.Flush()
	}
}

func (t *tlogRec) Close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.closeLocked()
	t.mu.Unlock()
}

// recoverPartTlogs：上次程序被直接关掉留下的 .part，开机时改名，数据保留。
func recoverPartTlogs() {
	ms, _ := filepath.Glob(filepath.Join(tlogDir(), "*.tlog.part"))
	for _, p := range ms {
		if st, err := os.Stat(p); err == nil && st.Size() == 0 {
			_ = os.Remove(p)
			continue
		}
		if err := os.Rename(p, strings.TrimSuffix(p, ".part")); err == nil {
			fmt.Println("恢复上次未收尾的遥测日志:", filepath.Base(p))
		}
	}
}
