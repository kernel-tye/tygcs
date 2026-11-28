package main

// 多机（编队）预留接口。
//
// 现在已经具备的：
//   - 可以同时打开多条链路（多个串口 / UDP），所有飞机按 sysid 存在 Manager.vehicles 里；
//   - 每架飞机记住自己最后出现在哪条链路，发给它的消息只走那条链路；
//   - /api/v/{sys}/... 的所有接口都按 sysid 区分。
//
// 以后做编队要补的（这里先留好位置，当前不发送任何控制指令）：
//   - FleetController：每个周期拿到所有飞机的状态，算出每架的目标，再由 Vehicle 发送 SET_POSITION_TARGET_LOCAL_NED；
//   - 多机必须有不同的 MAV_SYS_ID，同一条数传链路上 sysid 冲突会混在一起；
//   - 时间同步（TIMESYNC）和公共坐标原点，光流各机各自的原点不一致，需要外部定位或手动对齐。

import (
	"net/http"
	"sync"
	"time"
)

// FleetState 是给编队算法的一架飞机的精简状态（本地 NED 坐标系，单位 m、m/s、rad）。
type FleetState struct {
	Sys    uint8      `json:"sys"`
	Armed  bool       `json:"armed"`
	Mode   string     `json:"mode"`
	Pos    [3]float64 `json:"pos"`
	Vel    [3]float64 `json:"vel"`
	Yaw    float64    `json:"yaw"`
	PosAge float64    `json:"posAge"`
	HBAge  float64    `json:"hbAge"`
}

// FleetController 是编队算法要实现的接口。返回值目前只记录、不发送。
type FleetController interface {
	Name() string
	Step(now time.Time, fleet []FleetState) map[uint8]FleetTarget
}

type FleetTarget struct {
	Pos [3]float64 `json:"pos"`
	Yaw float64    `json:"yaw"`
}

func (m *Manager) Fleet() []FleetState {
	m.mu.Lock()
	vs := make([]*Vehicle, 0, len(m.vehicles))
	for _, v := range m.vehicles {
		vs = append(vs, v)
	}
	m.mu.Unlock()
	out := make([]FleetState, 0, len(vs))
	for _, v := range vs {
		v.mu.Lock()
		out = append(out, FleetState{Sys: v.Sys, Armed: v.BaseMode&128 != 0, Mode: px4ModeName(v.CustomMode),
			Pos: [3]float64{v.X, v.Y, v.Z}, Vel: [3]float64{v.VX, v.VY, v.VZ}, Yaw: v.Yaw,
			PosAge: age(v.posT), HBAge: age(v.lastHB)})
		v.mu.Unlock()
	}
	return out
}

var (
	fleetMu      sync.Mutex
	fleetTargets = map[uint8]FleetTarget{}
)

// RunFleet 以固定频率调用编队算法（目前没有接入任何算法，也不会被调用）。
func (m *Manager) RunFleet(c FleetController, hz float64) {
	tk := time.NewTicker(time.Duration(float64(time.Second) / hz))
	for now := range tk.C {
		t := c.Step(now, m.Fleet())
		fleetMu.Lock()
		fleetTargets = t
		fleetMu.Unlock()
	}
}

func registerFleetAPI(mux *http.ServeMux, m *Manager) {
	mux.HandleFunc("GET /api/fleet", func(w http.ResponseWriter, r *http.Request) {
		fleetMu.Lock()
		t := fleetTargets
		fleetMu.Unlock()
		writeJSON(w, 200, map[string]any{"vehicles": m.Fleet(), "targets": t})
	})
}
