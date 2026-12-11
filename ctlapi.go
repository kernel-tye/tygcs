package main

// 单机控制的网页接口。
// 控制权：同一时间只有一个网页窗口（X-Client 头里的随机 id）能起飞、运行、暂停、改设置、仿真解锁；
// 停止和降落任何窗口都能按。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

func progDir() string { return filepath.Join(dataDir(), "programs") }

var progNameRe = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]`)

func cleanProgName(n string) (string, error) {
	n = strings.TrimSpace(progNameRe.ReplaceAllString(n, "_"))
	n = strings.Trim(n, ". ")
	if n == "" || len(n) > 80 {
		return "", fmt.Errorf("程序名为空或太长")
	}
	return n, nil
}

func (c *Controller) requireOwner(r *http.Request) error {
	id := r.Header.Get("X-Client")
	c.mu.Lock()
	defer c.mu.Unlock()
	if id == "" || c.owner != id {
		return fmt.Errorf("这个窗口没有控制权：先点“取得控制权”")
	}
	return nil
}

func registerCtlAPI(mux *http.ServeMux, m *Manager) {
	c := theCtl
	vehOf := func(w http.ResponseWriter, sys int) *Vehicle {
		v := m.Vehicle(uint8(sys))
		if v == nil {
			errJSON(w, 404, fmt.Errorf("没有 sysid=%d 的飞机", sys))
		}
		return v
	}
	decode := func(w http.ResponseWriter, r *http.Request, x any) bool {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(x); err != nil {
			errJSON(w, 400, err)
			return false
		}
		return true
	}
	ok := func(w http.ResponseWriter) { writeJSON(w, 200, map[string]any{"ok": true}) }

	mux.HandleFunc("POST /api/ctl/lock", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Force bool `json:"force"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		id := r.Header.Get("X-Client")
		if id == "" {
			errJSON(w, 400, fmt.Errorf("缺少 X-Client"))
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.owner != "" && c.owner != id && !req.Force {
			errJSON(w, 409, fmt.Errorf("控制权在另一个窗口（%s）", c.ownerAddr))
			return
		}
		c.owner, c.ownerAddr = id, r.RemoteAddr
		c.event(nil, "info", "控制权交给 %s", r.RemoteAddr)
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/ctl/unlock", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		if c.owner == r.Header.Get("X-Client") {
			c.owner, c.ownerAddr = "", ""
		}
		c.mu.Unlock()
		ok(w)
	})

	mux.HandleFunc("POST /api/ctl/config", func(w http.ResponseWriter, r *http.Request) {
		if err := c.requireOwner(r); err != nil {
			errJSON(w, 403, err)
			return
		}
		var cf CtlConfig
		if !decode(w, r, &cf) {
			return
		}
		if err := cf.check(); err != nil {
			errJSON(w, 400, err)
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.s != nil {
			errJSON(w, 409, fmt.Errorf("执行中不能改设置"))
			return
		}
		c.cfg = cf
		b, _ := json.MarshalIndent(cf, "", "  ")
		_ = os.WriteFile(filepath.Join(dataDir(), "ctl_config.json"), b, 0o644)
		c.event(nil, "info", "设置已改：半径 %.1f m，高度 %.1f–%.1f m，速度 %.1f m/s，起飞 %.2f m，电压 %.2f/%.2f V", cf.BoxR, cf.MinAlt, cf.MaxAlt, cf.VMax, cf.TakeoffAlt, cf.CellStart, cf.CellAbort)
		ok(w)
	})

	mux.HandleFunc("POST /api/ctl/sim", func(w http.ResponseWriter, r *http.Request) {
		if err := c.requireOwner(r); err != nil {
			errJSON(w, 403, err)
			return
		}
		var req struct {
			On bool `json:"on"`
		}
		if !decode(w, r, &req) {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.s != nil {
			errJSON(w, 409, fmt.Errorf("执行中不能切换"))
			return
		}
		c.sim = req.On
		c.event(nil, "info", "仿真模式%s（只对 UDP 连接生效）", map[bool]string{true: "打开", false: "关闭"}[req.On])
		ok(w)
	})

	// 仿真解锁/上锁：只在仿真模式、UDP 连接时允许。真机一律用遥控器解锁。
	mux.HandleFunc("POST /api/ctl/arm", func(w http.ResponseWriter, r *http.Request) {
		if err := c.requireOwner(r); err != nil {
			errJSON(w, 403, err)
			return
		}
		var req struct {
			Sys int  `json:"sys"`
			Arm bool `json:"arm"`
		}
		if !decode(w, r, &req) {
			return
		}
		v := vehOf(w, req.Sys)
		if v == nil {
			return
		}
		st := v.ctlRead()
		c.mu.Lock()
		sim := c.sim
		c.mu.Unlock()
		if !sim || st.linkKind != "udp" {
			errJSON(w, 403, fmt.Errorf("只有仿真模式下的 UDP 连接才能由地面站解锁；真机请用遥控器"))
			return
		}
		if req.Arm && modeMain(st.mode) == pxMainOffboard {
			// 仿真里上一次结束后可能停在 Offboard，没有设定点时 PX4 不让解锁：先切 Hold
			_ = v.sendMode(pxMainAuto, pxSubLoiter)
			time.Sleep(400 * time.Millisecond)
		}
		if err := v.sendArm(req.Arm); err != nil {
			errJSON(w, 400, err)
			return
		}
		ok(w)
	})

	// 控制页打开时调用：把位置、姿态提到 20 Hz（数传 Normal 模式默认太慢，检查表会不通过）
	mux.HandleFunc("POST /api/ctl/prepare", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Sys int `json:"sys"`
		}
		if !decode(w, r, &req) {
			return
		}
		if v := vehOf(w, req.Sys); v != nil {
			v.requestRate(32, 20)
			v.requestRate(30, 20)
			v.requestRate(245, 5)
			ok(w)
		}
	})

	mux.HandleFunc("POST /api/ctl/plan", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Sys   int    `json:"sys"`
			Steps []Step `json:"steps"`
		}
		if !decode(w, r, &req) {
			return
		}
		c.mu.Lock()
		cfg := c.cfg
		c.mu.Unlock()
		flat, err := flatten(req.Steps)
		if err != nil {
			writeJSON(w, 200, Plan{Errors: []PlanErr{{Idx: -1, Msg: err.Error()}}})
			return
		}
		// 有飞机就从它现在的位置、航向算（在地面就按起飞高度）；没有就从 (0,0) 朝北算
		n0, e0, alt0, h0, rel := 0.0, 0.0, cfg.TakeoffAlt, 0.0, true
		if v := m.Vehicle(uint8(req.Sys)); v != nil {
			st := v.ctlRead()
			if a := age(st.posT); a >= 0 && a < 2 {
				gz, _ := st.ground()
				n0, e0, h0, rel = st.x, st.y, st.yaw, false
				if alt := gz - st.z; alt > 0.15 && st.landed != 1 {
					alt0 = alt
				}
			}
		}
		c.mu.Lock()
		if s := c.s; s != nil && s.v.Sys == uint8(req.Sys) {
			n0, e0 = s.origN, s.origE // 执行中：盒子画在真正的起点
		}
		c.mu.Unlock()
		p := makePlan(flat, n0, e0, alt0, h0, n0, e0, cfg)
		writeJSON(w, 200, map[string]any{"plan": p, "relative": rel, "boxR": cfg.BoxR, "origin": []float64{n0, e0}})
	})

	mux.HandleFunc("POST /api/ctl/takeoff", func(w http.ResponseWriter, r *http.Request) {
		if err := c.requireOwner(r); err != nil {
			errJSON(w, 403, err)
			return
		}
		var req struct {
			Sys int `json:"sys"`
		}
		if !decode(w, r, &req) {
			return
		}
		if v := vehOf(w, req.Sys); v != nil {
			if err := c.Start(v, "takeoff", nil, "", nil); err != nil {
				errJSON(w, 400, err)
				return
			}
			ok(w)
		}
	})
	mux.HandleFunc("POST /api/ctl/run", func(w http.ResponseWriter, r *http.Request) {
		if err := c.requireOwner(r); err != nil {
			errJSON(w, 403, err)
			return
		}
		var req struct {
			Sys       int             `json:"sys"`
			Steps     []Step          `json:"steps"`
			Name      string          `json:"name"`
			Workspace json.RawMessage `json:"workspace"`
		}
		if !decode(w, r, &req) {
			return
		}
		if v := vehOf(w, req.Sys); v != nil {
			if err := c.Start(v, "run", req.Steps, req.Name, req.Workspace); err != nil {
				errJSON(w, 400, err)
				return
			}
			ok(w)
		}
	})
	mux.HandleFunc("POST /api/ctl/pause", func(w http.ResponseWriter, r *http.Request) {
		if err := c.requireOwner(r); err != nil {
			errJSON(w, 403, err)
			return
		}
		var req struct {
			Pause bool `json:"pause"`
		}
		if !decode(w, r, &req) {
			return
		}
		if err := c.Pause(req.Pause); err != nil {
			errJSON(w, 400, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("POST /api/ctl/stop", func(w http.ResponseWriter, r *http.Request) {
		if !c.Stop("点了停止（" + r.RemoteAddr + "）") {
			errJSON(w, 400, fmt.Errorf("没有在执行"))
			return
		}
		ok(w)
	})
	mux.HandleFunc("POST /api/ctl/land", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Sys int `json:"sys"`
		}
		if !decode(w, r, &req) {
			return
		}
		if v := vehOf(w, req.Sys); v != nil {
			if err := c.Land(v); err != nil {
				errJSON(w, 400, err)
				return
			}
			ok(w)
		}
	})

	// 程序文件
	mux.HandleFunc("GET /api/ctl/programs", func(w http.ResponseWriter, r *http.Request) {
		ms, _ := filepath.Glob(filepath.Join(progDir(), "*.json"))
		type item struct {
			Name string `json:"name"`
			T    string `json:"t"`
		}
		out := []item{}
		for _, p := range ms {
			fi, err := os.Stat(p)
			if err != nil {
				continue
			}
			out = append(out, item{strings.TrimSuffix(filepath.Base(p), ".json"), fi.ModTime().Format("2006-01-02 15:04")})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].T > out[j].T })
		writeJSON(w, 200, out)
	})
	mux.HandleFunc("GET /api/ctl/programs/{name}", func(w http.ResponseWriter, r *http.Request) {
		n, err := cleanProgName(r.PathValue("name"))
		if err != nil {
			errJSON(w, 400, err)
			return
		}
		b, err := os.ReadFile(filepath.Join(progDir(), n+".json"))
		if err != nil {
			errJSON(w, 404, fmt.Errorf("没有这个程序"))
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("POST /api/ctl/programs", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name      string          `json:"name"`
			Workspace json.RawMessage `json:"workspace"`
		}
		if !decode(w, r, &req) {
			return
		}
		n, err := cleanProgName(req.Name)
		if err != nil {
			errJSON(w, 400, err)
			return
		}
		if !json.Valid(req.Workspace) {
			errJSON(w, 400, fmt.Errorf("程序内容不是合法 JSON"))
			return
		}
		_ = os.MkdirAll(progDir(), 0o755)
		b, _ := json.Marshal(map[string]any{"name": n, "saved": time.Now().Format(time.RFC3339), "workspace": req.Workspace})
		if err := os.WriteFile(filepath.Join(progDir(), n+".json"), b, 0o644); err != nil {
			errJSON(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "name": n})
	})
}
