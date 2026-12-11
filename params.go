package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/bluenviron/gomavlib/v3/pkg/dialects/common"
)

// PX4 的整数参数按字节原样塞进 float 字段传输（bytewise），这里做转换。
func decodeParam(raw float32, t common.MAV_PARAM_TYPE) float64 {
	switch t {
	case common.MAV_PARAM_TYPE_INT32, common.MAV_PARAM_TYPE_UINT32,
		common.MAV_PARAM_TYPE_INT16, common.MAV_PARAM_TYPE_UINT16,
		common.MAV_PARAM_TYPE_INT8, common.MAV_PARAM_TYPE_UINT8:
		return float64(int32(math.Float32bits(raw)))
	}
	return float64(raw)
}

func encodeParam(v float64, t common.MAV_PARAM_TYPE) float32 {
	switch t {
	case common.MAV_PARAM_TYPE_INT32, common.MAV_PARAM_TYPE_UINT32,
		common.MAV_PARAM_TYPE_INT16, common.MAV_PARAM_TYPE_UINT16,
		common.MAV_PARAM_TYPE_INT8, common.MAV_PARAM_TYPE_UINT8:
		return math.Float32frombits(uint32(int32(math.Round(v))))
	}
	return float32(v)
}

func (v *Vehicle) onParamValue(m *common.MessageParamValue) {
	p := Param{Name: m.ParamId, Value: decodeParam(m.ParamValue, m.ParamType), Type: int(m.ParamType), Index: int(m.ParamIndex)}
	v.mu.Lock()
	cp := p
	v.params[p.Name] = &cp
	if m.ParamIndex != math.MaxUint16 {
		v.paramByIndex[p.Index] = p.Name
	}
	if m.ParamCount > 0 && m.ParamCount != math.MaxUint16 {
		v.paramCount = int(m.ParamCount)
	}
	v.lastParamRx = time.Now()
	ws := v.paramWaiters[p.Name]
	delete(v.paramWaiters, p.Name)
	v.mu.Unlock()
	for _, w := range ws {
		select {
		case w <- p:
		default:
		}
	}
}

// FetchParams 读取全部参数。数传会丢包，所以列表读完后按序号补读缺的。
func (v *Vehicle) FetchParams() {
	v.mu.Lock()
	if v.paramFetching {
		v.mu.Unlock()
		return
	}
	v.paramFetching = true
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		v.paramFetching = false
		v.mu.Unlock()
	}()

	_ = v.send(&common.MessageParamRequestList{TargetSystem: v.Sys, TargetComponent: 1})
	// 等到 3 秒没有新参数为止（最长 120 秒）
	start := time.Now()
	v.mu.Lock()
	v.lastParamRx = time.Now()
	v.mu.Unlock()
	for time.Since(start) < 120*time.Second {
		time.Sleep(300 * time.Millisecond)
		v.mu.Lock()
		idle := time.Since(v.lastParamRx)
		done := v.paramCount > 0 && len(v.paramByIndex) >= v.paramCount
		v.mu.Unlock()
		if done || idle > 3*time.Second {
			break
		}
	}
	for round := 0; round < 5; round++ {
		v.mu.Lock()
		var missing []int
		for i := 0; i < v.paramCount; i++ {
			if _, ok := v.paramByIndex[i]; !ok {
				missing = append(missing, i)
			}
		}
		v.mu.Unlock()
		if len(missing) == 0 {
			break
		}
		for _, i := range missing {
			_ = v.send(&common.MessageParamRequestRead{TargetSystem: v.Sys, TargetComponent: 1, ParamIndex: int16(i)})
			time.Sleep(25 * time.Millisecond)
		}
		time.Sleep(1500 * time.Millisecond)
	}
	v.mu.Lock()
	got, total := len(v.paramByIndex), v.paramCount
	v.mu.Unlock()
	v.addText(6, fmt.Sprintf("参数读取完成 %d/%d", got, total))
}

// ReadParam 单独读一个参数（会刷新缓存）。
func (v *Vehicle) ReadParam(name string, timeout time.Duration) (Param, error) {
	for try := 0; try < 3; try++ {
		w := make(chan Param, 1)
		v.mu.Lock()
		v.paramWaiters[name] = append(v.paramWaiters[name], w)
		v.mu.Unlock()
		_ = v.send(&common.MessageParamRequestRead{TargetSystem: v.Sys, TargetComponent: 1, ParamId: name, ParamIndex: -1})
		select {
		case p := <-w:
			return p, nil
		case <-time.After(timeout):
		}
	}
	return Param{}, fmt.Errorf("读取 %s 超时", name)
}

type SetResult struct {
	Name     string  `json:"name"`
	Old      float64 `json:"old"`
	Want     float64 `json:"want"`
	Readback float64 `json:"readback"`
	OK       bool    `json:"ok"`
	Backup   string  `json:"backup"`
	Msg      string  `json:"msg"`
}

// SetParam：未解锁才允许；先读当前值并备份到文件，再写入，最后读回核对。
func (v *Vehicle) SetParam(name string, want float64) (SetResult, error) {
	return v.setParam(name, want, true)
}

// setParam：backup=false 时不单独写备份文件（批量同步前已经整份存过）。
func (v *Vehicle) setParam(name string, want float64, backup bool) (SetResult, error) {
	r := SetResult{Name: name, Want: want}
	if v.Armed() {
		return r, fmt.Errorf("飞机已解锁，拒绝改参数")
	}
	cur, err := v.ReadParam(name, 1500*time.Millisecond)
	if err != nil {
		return r, err
	}
	r.Old = cur.Value
	t := common.MAV_PARAM_TYPE(cur.Type)

	if backup {
		stamp := time.Now().Format("20060102_150405")
		bk := filepath.Join(dataDir(), "param_backups", fmt.Sprintf("sys%d_%s_%s.json", v.Sys, name, stamp))
		b, _ := json.MarshalIndent(map[string]any{"sysid": v.Sys, "name": name, "old": cur.Value, "type": cur.Type, "want": want, "time": time.Now().Format(time.RFC3339)}, "", "  ")
		if err := os.WriteFile(bk, b, 0o644); err != nil {
			return r, fmt.Errorf("备份失败，未修改: %v", err)
		}
		r.Backup = bk
	}

	for try := 0; try < 3; try++ {
		w := make(chan Param, 1)
		v.mu.Lock()
		v.paramWaiters[name] = append(v.paramWaiters[name], w)
		v.mu.Unlock()
		if err := v.send(&common.MessageParamSet{TargetSystem: v.Sys, TargetComponent: 1, ParamId: name,
			ParamValue: encodeParam(want, t), ParamType: t}); err != nil {
			return r, err
		}
		select {
		case p := <-w:
			r.Readback = p.Value
			r.OK = math.Abs(p.Value-want) <= 1e-6*math.Max(1, math.Abs(want))
			if r.OK {
				r.Msg = "已写入并读回一致。PX4 约 2 秒内自动保存，重启前请等几秒。"
			} else {
				r.Msg = "读回值和目标不一致（可能超出范围被飞控拒绝）"
			}
			appendLog(v.Sys, r)
			return r, nil
		case <-time.After(1500 * time.Millisecond):
		}
	}
	return r, fmt.Errorf("写入 %s 后没收到确认", name)
}

func appendLog(sys uint8, r SetResult) {
	f, err := os.OpenFile(filepath.Join(dataDir(), "param_changes.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s sys%d %s %v -> %v readback %v ok=%v\n", time.Now().Format(time.RFC3339), sys, r.Name, r.Old, r.Want, r.Readback, r.OK)
}

func (v *Vehicle) ParamList() []Param {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make([]Param, 0, len(v.params))
	for _, p := range v.params {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// SaveSnapshot 把全部参数存一份 JSON（格式和以前 px4_params_*.json 一致）。
func (v *Vehicle) SaveSnapshot() (string, error) {
	ps := v.ParamList()
	m := map[string]any{}
	for _, p := range ps {
		m[p.Name] = map[string]any{"value": p.Value, "type": p.Type}
	}
	b, _ := json.MarshalIndent(map[string]any{"sysid": v.Sys, "time": time.Now().Format(time.RFC3339), "params": m}, "", "  ")
	fn := filepath.Join(dataDir(), "param_backups", fmt.Sprintf("sys%d_all_%s.json", v.Sys, time.Now().Format("20060102_150405")))
	return fn, os.WriteFile(fn, b, 0o644)
}

// ---------------- MAVLink 控制台（nsh） ----------------

func (v *Vehicle) Shell(cmd string, wait time.Duration) (string, error) {
	v.shellMu.Lock()
	v.shellOut.Reset()
	v.shellMu.Unlock()
	data := []byte(cmd + "\n")
	for i := 0; i < len(data); i += 70 {
		end := i + 70
		if end > len(data) {
			end = len(data)
		}
		var buf [70]uint8
		n := copy(buf[:], data[i:end])
		if err := v.send(&common.MessageSerialControl{Device: common.SERIAL_CONTROL_DEV_SHELL,
			Flags: common.SERIAL_CONTROL_FLAG_RESPOND | common.SERIAL_CONTROL_FLAG_EXCLUSIVE, Count: uint8(n), Data: buf,
			TargetSystem: v.Sys, TargetComponent: 1}); err != nil {
			return "", err
		}
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		_ = v.send(&common.MessageSerialControl{Device: common.SERIAL_CONTROL_DEV_SHELL,
			Flags: common.SERIAL_CONTROL_FLAG_RESPOND | common.SERIAL_CONTROL_FLAG_EXCLUSIVE, TargetSystem: v.Sys, TargetComponent: 1})
	}
	v.shellMu.Lock()
	defer v.shellMu.Unlock()
	return v.shellOut.String(), nil
}

// Reboot 只在未解锁时允许。
func (v *Vehicle) Reboot() error {
	if v.Armed() {
		return fmt.Errorf("飞机已解锁，拒绝重启")
	}
	return v.send(&common.MessageCommandLong{TargetSystem: v.Sys, TargetComponent: 1,
		Command: common.MAV_CMD_PREFLIGHT_REBOOT_SHUTDOWN, Param1: 1})
}
