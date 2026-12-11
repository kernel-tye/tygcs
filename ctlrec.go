package main

// 单机控制的实验记录：每次起飞或运行程序存一个目录 tygcs_data/runs/<日期_时间>_sys<N>/
//   run.json     程序、设置、全部参数快照、起飞前检查结果、事件（每步开始、中止原因……）、怎么结束的
//   samples.csv  每 50 ms 一行：发出去的设定点和当时收到的飞机状态（算 τ、看跟踪误差用）
// 录制中叫 samples.csv.part / run.json.part，结束时改名，日志同步只传改完名的文件。
// 飞控 ULog 的文件名对不上时，用 run.json 里的 UTC 开始时间去找。

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"
)

type runRec struct {
	dir    string
	f      *os.File
	w      *bufio.Writer
	meta   map[string]any
	events []CtlEvent
	n      int
}

func runsDir() string { return filepath.Join(dataDir(), "runs") }

func newRunRec(s *ctlSession, cfg CtlConfig, v *Vehicle) *runRec {
	r := &runRec{}
	name := fmt.Sprintf("%s_sys%d_%s", s.start.Format("20060102_150405"), v.Sys, s.kind)
	r.dir = filepath.Join(runsDir(), name)
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		v.addText(4, "实验记录目录建不了："+err.Error())
		return r
	}
	f, err := os.Create(filepath.Join(r.dir, "samples.csv.part"))
	if err == nil {
		r.f, r.w = f, bufio.NewWriterSize(f, 64<<10)
		fmt.Fprintln(r.w, "t,unix_ms,phase,step,cmd_vn,cmd_ve,cmd_z,cmd_yaw,mode,armed,x,y,z,vx,vy,vz,yaw,pos_age,att_age,pos_t_ms,alt,bat_v,dist,dist_age,thr_sp,thr_out,landed")
	}
	ps := map[string]float64{}
	for _, p := range v.ParamList() {
		ps[p.Name] = p.Value
	}
	st := v.ctlRead()
	v.mu.Lock()
	link := ""
	if v.link != nil {
		link = v.link.Desc
	}
	v.mu.Unlock()
	r.meta = map[string]any{
		"sysid": v.Sys, "kind": s.kind, "link": link, "sim": s.sim,
		"start_local": s.start.Format(time.RFC3339Nano), "start_utc": s.start.UTC().Format(time.RFC3339Nano),
		"program_name": s.progName, "program_steps": s.steps, "program_workspace": s.progWS,
		"config": cfg, "origin": map[string]float64{"n": s.origN, "e": s.origE}, "ground_z": s.groundZ, "ground_src": s.groundSrc,
		"heading0_deg": s.h * 180 / math.Pi, "checklist": ctlChecklist(st, s.sim, cfg, true), "params": ps,
		"note": "samples.csv: t 为相对开始的秒数；cmd_* 是发给飞控的设定点（水平为北/东速度 m/s，z 为 NED 高度设定 m，向下为正）；x..vz 为当时最新的 LOCAL_POSITION_NED；pos_t_ms 为这帧位置到达本机的时间（unix ms），同一帧会重复出现。",
	}
	return r
}

func (r *runRec) sample(s *ctlSession, st vstate, vn, ve, z, yaw float64) {
	if r == nil || r.w == nil {
		return
	}
	now := time.Now()
	r.n++
	ph := s.phase
	if s.ending {
		ph = "ending"
	}
	fmt.Fprintf(r.w, "%.3f,%d,%s,%d,%.3f,%.3f,%.3f,%.4f,%s,%t,%.3f,%.3f,%.3f,%.3f,%.3f,%.3f,%.4f,%.3f,%.3f,%d,%.3f,%.2f,%.3f,%.3f,%.3f,%.3f,%d\n",
		now.Sub(s.start).Seconds(), now.UnixMilli(), ph, s.i+1, vn, ve, z, yaw, csvSafe(px4ModeName(st.mode)), st.armed,
		st.x, st.y, st.z, st.vx, st.vy, st.vz, st.yaw, age(st.posT), age(st.attT), st.posT.UnixMilli(), s.groundZ-st.z, st.batV,
		st.dist, st.distAge, st.thrSp, s.thrOut, st.landed)
}

func csvSafe(s string) string {
	b := []rune(s)
	for i, c := range b {
		if c == ',' || c == '\n' {
			b[i] = ' '
		}
	}
	return string(b)
}

func (r *runRec) event(ev CtlEvent) {
	if r != nil {
		r.events = append(r.events, ev)
	}
}

func (r *runRec) close(s *ctlSession) {
	if r == nil || r.dir == "" {
		return
	}
	if r.w != nil {
		_ = r.w.Flush()
		_ = r.f.Close()
		_ = os.Rename(filepath.Join(r.dir, "samples.csv.part"), filepath.Join(r.dir, "samples.csv"))
	}
	r.meta["end_local"] = time.Now().Format(time.RFC3339Nano)
	r.meta["end_kind"] = s.endKind // done 正常完成 | abort 中止 | takeover 被接管 | lost 上锁
	r.meta["end_reason"] = s.endReason
	r.meta["steps_done"] = s.i
	r.meta["samples"] = r.n
	r.meta["events"] = r.events
	b, _ := json.MarshalIndent(safe(r.meta), "", " ")
	_ = os.WriteFile(filepath.Join(r.dir, "run.json"), b, 0o644)
}
