package main

import (
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gomavlib/v3"
	"github.com/bluenviron/gomavlib/v3/pkg/dialects/common"
	"github.com/bluenviron/gomavlib/v3/pkg/message"
)

const gcsSysID = 255

// Link 是一条物理连接（一个串口或一个 UDP 端口）。一条链路上可以有多架飞机（数传组网时）。
type Link struct {
	ID     int    `json:"id"`
	Kind   string `json:"kind"`
	Desc   string `json:"desc"`
	Status string `json:"status"`
	Rx     uint64 `json:"rx"`
	node   *gomavlib.Node
	ch     *gomavlib.Channel
	closed bool
	rec    *tlogRec // 遥测日志
	req    LinkReq  // 打开时的参数（刷固件后按原样重连）
}

type Manager struct {
	mu       sync.Mutex
	links    map[int]*Link
	nextID   int
	vehicles map[uint8]*Vehicle
}

func NewManager() *Manager {
	return &Manager{links: map[int]*Link{}, vehicles: map[uint8]*Vehicle{}, nextID: 1}
}

type LinkReq struct {
	Kind   string `json:"kind"` // serial | udp
	Device string `json:"device"`
	Baud   int    `json:"baud"`
	Addr   string `json:"addr"` // udp 监听地址，例如 0.0.0.0:14550
	V1     bool   `json:"v1"`
}

func (m *Manager) AddLink(r LinkReq) (*Link, error) {
	var ep gomavlib.EndpointConf
	l := &Link{Kind: r.Kind, req: r}
	switch r.Kind {
	case "serial":
		if r.Device == "" {
			return nil, fmt.Errorf("没有选择串口")
		}
		if r.Baud == 0 {
			r.Baud = 115200
		}
		ep = gomavlib.EndpointSerial{Device: r.Device, Baud: r.Baud}
		l.Desc = fmt.Sprintf("%s @ %d", r.Device, r.Baud)
	case "udp":
		if r.Addr == "" {
			r.Addr = "0.0.0.0:14550"
		}
		ep = gomavlib.EndpointUDPServer{Address: r.Addr}
		l.Desc = "UDP " + r.Addr
	default:
		return nil, fmt.Errorf("未知连接类型 %q", r.Kind)
	}
	ver := gomavlib.V2
	if r.V1 {
		ver = gomavlib.V1
		l.Desc += " (MAVLink1)"
	}
	m.mu.Lock()
	for _, x := range m.links {
		if x.Desc == l.Desc {
			m.mu.Unlock()
			return nil, fmt.Errorf("这个连接已经打开了")
		}
	}
	m.mu.Unlock()

	node := &gomavlib.Node{
		Endpoints:              []gomavlib.EndpointConf{ep},
		Dialect:                common.Dialect,
		OutVersion:             ver,
		OutSystemID:            gcsSysID,
		OutComponentID:         190, // MAV_COMP_ID_MISSIONPLANNER，PX4 按地面站对待
		HeartbeatPeriod:        time.Second,
		HeartbeatSystemType:    int(common.MAV_TYPE_GCS),
		HeartbeatAutopilotType: int(common.MAV_AUTOPILOT_INVALID),
		ReadTimeout:            5 * time.Second,
		IdleTimeout:            365 * 24 * time.Hour,
	}
	if err := node.Initialize(); err != nil {
		return nil, fmt.Errorf("打开失败: %v", err)
	}
	l.node = node
	l.rec = newTlogRec(l.Desc)
	l.Status = "等待心跳"
	m.mu.Lock()
	l.ID = m.nextID
	m.nextID++
	m.links[l.ID] = l
	m.mu.Unlock()
	go m.runLink(l)
	return l, nil
}

func (m *Manager) RemoveLink(id int) {
	m.mu.Lock()
	l := m.links[id]
	delete(m.links, id)
	for _, v := range m.vehicles {
		if v.link == l {
			v.mu.Lock()
			v.link = nil
			v.mu.Unlock()
		}
	}
	m.mu.Unlock()
	if l != nil {
		l.closed = true
		l.rec.Close() // 先收尾日志
		KickSync()
		// 串口被拔掉后，Windows 上关闭串口可能一直等下去（用户反馈“串口断开就关不掉了”）。
		// 放到后台关，最多等 3 秒，网页请求立即返回。
		done := make(chan struct{})
		go func() { l.node.Close(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			log.Printf("关闭 %s 超时，放到后台继续", l.Desc)
		}
	}
}

func (m *Manager) runLink(l *Link) {
	for evt := range l.node.Events() {
		switch e := evt.(type) {
		case *gomavlib.EventChannelOpen:
			m.mu.Lock()
			l.ch = e.Channel
			l.Status = "已打开"
			m.mu.Unlock()
		case *gomavlib.EventChannelClose:
			m.mu.Lock()
			l.Status = "断开，正在重连"
			m.mu.Unlock()
		case *gomavlib.EventFrame:
			m.mu.Lock()
			l.Rx++
			l.ch = e.Channel
			m.mu.Unlock()
			m.handleFrame(l, e)
			if e.SystemID() != gcsSysID {
				l.rec.write(e.Frame) // 必须在 handleFrame 之后，见 tlog.go
			}
		}
	}
}

func (m *Manager) Vehicle(sys uint8) *Vehicle {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.vehicles[sys]
}

func (m *Manager) handleFrame(l *Link, e *gomavlib.EventFrame) {
	sys, comp := e.SystemID(), e.ComponentID()
	if sys == gcsSysID || sys == 0 {
		return
	}
	msg := e.Message()
	insp.Add(sys, comp, msg)
	// 只把飞控（组件 1）当作飞机。光流模块等其他组件的文字消息挂到同一 sysid 下。
	if comp != 1 {
		if st, ok := msg.(*common.MessageStatustext); ok {
			if v := m.Vehicle(sys); v != nil {
				v.addText(int(st.Severity), fmt.Sprintf("[comp %d] %s", comp, st.Text))
			}
		}
		return
	}
	m.mu.Lock()
	v := m.vehicles[sys]
	if v == nil {
		if _, ok := msg.(*common.MessageHeartbeat); !ok {
			m.mu.Unlock()
			return
		}
		v = newVehicle(sys)
		m.vehicles[sys] = v
		log.Printf("发现飞机 sysid=%d (%s)", sys, l.Desc)
		defer func() { go v.onDiscovered() }()
	}
	v.mu.Lock()
	v.link = l
	v.ch = e.Channel
	v.mu.Unlock()
	l.Status = "已连接"
	m.mu.Unlock()
	v.handle(msg)
}

// ---------------- 飞机状态 ----------------

type Param struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Type  int     `json:"type"`
	Index int     `json:"index"`
}

type TextMsg struct {
	T        string `json:"t"`
	Severity int    `json:"sev"`
	Text     string `json:"text"`
}

type Vehicle struct {
	mu   sync.Mutex
	Sys  uint8
	link *Link
	ch   *gomavlib.Channel

	lastHB       time.Time
	MavType      int
	BaseMode     uint8
	CustomMode   uint32
	SystemStatus int

	Roll, Pitch, Yaw             float64
	RollRate, PitchRate, YawRate float64
	attT                         time.Time

	GroundSpeed, Heading, Climb, Throttle, AltAMSL float64
	X, Y, Z, VX, VY, VZ                            float64
	posT                                           time.Time

	BatV, BatA float64
	BatAraw    float64 // 飞控发来的瞬时值（单次 ADC 采样，会撞上电调 PWM 乱跳）
	batAT      time.Time
	BatPct     int
	BatMah     float64 // BATTERY_STATUS.current_consumed，-1 无效
	CellsV     []float64

	EstFlags                        uint32
	EstVel, EstPos, EstHagl, EstMag float64
	estT                            time.Time

	DistM float64
	distT time.Time
	FlowQ int
	flowT time.Time

	// 光流轨迹（flowtrack.go）
	FlowX, FlowY, FlowVN, FlowVE float64
	FlowValid                    bool
	flowLastUs                   uint64
	TrackEpoch                   int
	cntFlow, cntPos, cntMag      int

	// 电机（电机表）
	EscRpm    [8]int32
	escT      time.Time
	EscOnline uint8
	EscCount  int
	EscErr    [8]uint32
	Servo     [8]int

	// GPS 与时间（警告灯板）
	GpsFix, GpsSats int
	gpsT            time.Time
	UnixUs          uint64
	unixT           time.Time

	// 航向对比（heading.go）
	MagHdg, MagField, ImuYaw float64
	magT                     time.Time
	imuYawInit               bool
	imuLastMs                uint32
	Load                     float64
	sensHealth, sensPresent  uint32

	msgRate  float64
	msgCount int
	rateT    time.Time

	// 单机控制（ctl.go）要用的
	posN, attN   int     // 当前 1 秒窗口里收到的条数
	PosHz, AttHz float64 // 上一个窗口的实际频率
	ThrSp        float64 // ATTITUDE_TARGET 的油门设定（0–1），降落收油时从这里起步
	thrT         time.Time
	LandedState  int // EXTENDED_SYS_STATE：1 地面、2 空中、3 起飞中、4 降落中，0 未知
	landedT      time.Time
	GroundZ      float64 // 解锁那一刻的 z（NED，向下为正），当作地面高度
	groundSet    bool

	texts []TextMsg

	params        map[string]*Param
	paramByIndex  map[int]string
	paramCount    int
	paramWaiters  map[string][]chan Param
	paramFetching bool
	lastParamRx   time.Time

	shellOut     strings.Builder
	shellMu      sync.Mutex
	cmdAckWaiter chan *common.MessageCommandAck
}

func newVehicle(sys uint8) *Vehicle {
	return &Vehicle{Sys: sys, params: map[string]*Param{}, paramByIndex: map[int]string{},
		paramWaiters: map[string][]chan Param{}, rateT: time.Now()}
}

func (v *Vehicle) addText(sev int, s string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.texts = append(v.texts, TextMsg{T: time.Now().Format("15:04:05"), Severity: sev, Text: s})
	if len(v.texts) > 200 {
		v.texts = v.texts[len(v.texts)-200:]
	}
}

func (v *Vehicle) Armed() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.BaseMode&uint8(common.MAV_MODE_FLAG_SAFETY_ARMED) != 0
}

func (v *Vehicle) send(msg message.Message) error {
	v.mu.Lock()
	l, ch := v.link, v.ch
	v.mu.Unlock()
	if l == nil || l.closed || ch == nil {
		return fmt.Errorf("飞机 %d 没有可用连接", v.Sys)
	}
	return l.node.WriteMessageTo(ch, msg)
}

func (v *Vehicle) onDiscovered() {
	v.addText(6, "已连接，开始读取参数")
	go v.ensureStreams()
	v.FetchParams()
}

func f64(x float32) float64 { return float64(x) }

func (v *Vehicle) handle(msg message.Message) {
	now := time.Now()
	v.mu.Lock()
	v.msgCount++
	if dt := now.Sub(v.rateT).Seconds(); dt >= 1 {
		v.msgRate = float64(v.msgCount) / dt
		v.PosHz, v.AttHz = float64(v.posN)/dt, float64(v.attN)/dt
		v.msgCount, v.posN, v.attN = 0, 0, 0
		v.rateT = now
	}
	v.mu.Unlock()

	switch m := msg.(type) {
	case *common.MessageHeartbeat:
		v.mu.Lock()
		v.lastHB = now
		v.MavType = int(m.Type)
		wasArmed := v.BaseMode&uint8(common.MAV_MODE_FLAG_SAFETY_ARMED) != 0
		v.BaseMode = uint8(m.BaseMode)
		if !wasArmed && v.BaseMode&uint8(common.MAV_MODE_FLAG_SAFETY_ARMED) != 0 {
			v.resetTrackLocked() // 每次解锁重新开始画轨迹
			if !v.posT.IsZero() && now.Sub(v.posT) < time.Second {
				v.GroundZ, v.groundSet = v.Z, true
			}
		}
		v.CustomMode = m.CustomMode
		v.SystemStatus = int(m.SystemStatus)
		v.mu.Unlock()
	case *common.MessageAttitude:
		v.mu.Lock()
		v.Roll, v.Pitch, v.Yaw = f64(m.Roll), f64(m.Pitch), f64(m.Yaw)
		v.RollRate, v.PitchRate, v.YawRate = f64(m.Rollspeed), f64(m.Pitchspeed), f64(m.Yawspeed)
		v.attT = now
		v.attN++
		v.integrateImuYaw(m.TimeBootMs)
		v.mu.Unlock()
	case *common.MessageVfrHud:
		v.mu.Lock()
		v.GroundSpeed, v.Heading, v.Climb = f64(m.Groundspeed), float64(m.Heading), f64(m.Climb)
		v.Throttle, v.AltAMSL = float64(m.Throttle), f64(m.Alt)
		v.mu.Unlock()
	case *common.MessageLocalPositionNed:
		v.mu.Lock()
		v.X, v.Y, v.Z = f64(m.X), f64(m.Y), f64(m.Z)
		v.VX, v.VY, v.VZ = f64(m.Vx), f64(m.Vy), f64(m.Vz)
		if v.posT.IsZero() {
			v.FlowX, v.FlowY = v.X, v.Y
		}
		v.posT = now
		v.cntPos++
		v.posN++
		v.mu.Unlock()
	case *common.MessageSysStatus:
		v.mu.Lock()
		if m.VoltageBattery != math.MaxUint16 {
			v.BatV = float64(m.VoltageBattery) / 1000
		}
		if m.CurrentBattery >= 0 {
			// 一阶低通，时间常数 2 s。PX4 的 current_a 没滤波，悬停时 0.3–20 A 乱跳（见 CLAUDE.md 2026-11-28）。
			raw := float64(m.CurrentBattery) / 100
			v.BatAraw = raw
			if v.batAT.IsZero() || now.Sub(v.batAT) > 3*time.Second {
				v.BatA = raw
			} else {
				a := now.Sub(v.batAT).Seconds() / 2.0
				if a > 1 {
					a = 1
				}
				v.BatA += a * (raw - v.BatA)
			}
			v.batAT = now
		}
		v.BatPct = int(m.BatteryRemaining)
		v.Load = float64(m.Load) / 10
		v.sensHealth = uint32(m.OnboardControlSensorsHealth)
		v.sensPresent = uint32(m.OnboardControlSensorsPresent)
		v.mu.Unlock()
	case *common.MessageBatteryStatus:
		v.mu.Lock()
		var cells []float64
		for _, c := range m.Voltages {
			if c != math.MaxUint16 && c != 0 {
				cells = append(cells, float64(c)/1000)
			}
		}
		v.CellsV = cells
		v.BatMah = float64(m.CurrentConsumed)
		v.mu.Unlock()
	case *common.MessageEstimatorStatus:
		v.mu.Lock()
		v.EstFlags = uint32(m.Flags)
		v.EstVel, v.EstPos, v.EstHagl, v.EstMag = f64(m.VelRatio), f64(m.PosHorizRatio), f64(m.HaglRatio), f64(m.MagRatio)
		v.estT = now
		v.mu.Unlock()
	case *common.MessageDistanceSensor:
		if m.Orientation == common.MAV_SENSOR_ROTATION_PITCH_270 {
			v.mu.Lock()
			v.DistM = float64(m.CurrentDistance) / 100
			v.distT = now
			v.mu.Unlock()
		}
	case *common.MessageOpticalFlowRad:
		v.mu.Lock()
		v.onFlowRad(m, now)
		v.cntFlow++
		v.mu.Unlock()
	case *common.MessageEscStatus:
		v.mu.Lock()
		for i := 0; i < 4 && int(m.Index)+i < 8; i++ {
			v.EscRpm[int(m.Index)+i] = m.Rpm[i]
		}
		v.escT = now
		v.mu.Unlock()
	case *common.MessageEscInfo:
		v.mu.Lock()
		v.EscOnline, v.EscCount = m.Info, int(m.Count)
		for i := 0; i < 4 && int(m.Index)+i < 8; i++ {
			v.EscErr[int(m.Index)+i] = m.ErrorCount[i]
		}
		v.mu.Unlock()
	case *common.MessageServoOutputRaw:
		if m.Port == 0 {
			v.mu.Lock()
			v.Servo = [8]int{int(m.Servo1Raw), int(m.Servo2Raw), int(m.Servo3Raw), int(m.Servo4Raw),
				int(m.Servo5Raw), int(m.Servo6Raw), int(m.Servo7Raw), int(m.Servo8Raw)}
			v.mu.Unlock()
		}
	case *common.MessageGpsRawInt:
		v.mu.Lock()
		v.GpsFix, v.GpsSats, v.gpsT = int(m.FixType), int(m.SatellitesVisible), now
		if m.SatellitesVisible == 255 {
			v.GpsSats = -1
		}
		v.mu.Unlock()
	case *common.MessageSystemTime:
		v.mu.Lock()
		v.UnixUs, v.unixT = m.TimeUnixUsec, now
		v.mu.Unlock()
	case *common.MessageHighresImu:
		v.mu.Lock()
		v.onHighresIMU(m, now)
		v.mu.Unlock()
	case *common.MessageAttitudeTarget:
		v.ThrSp, v.thrT = float64(m.Thrust), now
	case *common.MessageExtendedSysState:
		v.mu.Lock()
		v.LandedState, v.landedT = int(m.LandedState), now
		v.mu.Unlock()
	case *common.MessageStatustext:
		v.addText(int(m.Severity), m.Text)
	case *common.MessageParamValue:
		v.onParamValue(m)
	case *common.MessageSerialControl:
		if m.Count > 0 {
			v.shellMu.Lock()
			v.shellOut.Write(m.Data[:m.Count])
			v.shellMu.Unlock()
		}
	case *common.MessageCommandAck:
		v.mu.Lock()
		w := v.cmdAckWaiter
		v.mu.Unlock()
		if w != nil {
			select {
			case w <- m:
			default:
			}
		}
	}
}

// PX4 的 custom_mode 解码。
func px4ModeName(cm uint32) string {
	main := (cm >> 16) & 0xff
	sub := (cm >> 24) & 0xff
	switch main {
	case 1:
		return "手动 MANUAL"
	case 2:
		return "定高 ALTCTL"
	case 3:
		switch sub {
		case 1:
			return "绕圈 ORBIT"
		case 2:
			return "慢速定点 POSSLOW"
		}
		return "定点 POSCTL"
	case 4:
		switch sub {
		case 1:
			return "AUTO 就绪"
		case 2:
			return "起飞 TAKEOFF"
		case 3:
			return "悬停 HOLD"
		case 4:
			return "任务 MISSION"
		case 5:
			return "返航 RTL"
		case 6:
			return "降落 LAND"
		case 8:
			return "跟随 FOLLOW"
		case 9:
			return "精准降落"
		}
		return fmt.Sprintf("AUTO(%d)", sub)
	case 5:
		return "特技 ACRO"
	case 6:
		return "外部控制 OFFBOARD"
	case 7:
		return "自稳 STABILIZED"
	}
	return fmt.Sprintf("模式 %d/%d", main, sub)
}

var estFlagNames = []string{"姿态", "水平速度", "垂直速度", "水平相对位置", "水平绝对位置", "垂直绝对位置", "垂直相对位置", "定点模式(无位置)", "预测相对位置", "预测绝对位置", "GPS 跳变", "加计异常"}

func age(t time.Time) float64 {
	if t.IsZero() {
		return -1
	}
	return math.Round(time.Since(t).Seconds()*10) / 10
}

// Snapshot 给网页的一帧数据。
func (v *Vehicle) Snapshot() map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	var flags []string
	for i, n := range estFlagNames {
		if v.EstFlags&(1<<i) != 0 {
			flags = append(flags, n)
		}
	}
	linkDesc := ""
	if v.link != nil {
		linkDesc = v.link.Desc
	}
	nTexts := len(v.texts)
	from := nTexts - 30
	if from < 0 {
		from = 0
	}
	cells := 0
	if p, ok := v.params["BAT1_N_CELLS"]; ok {
		cells = int(p.Value)
	}
	return map[string]any{
		"sys": v.Sys, "link": linkDesc, "hbAge": age(v.lastHB), "mavType": v.MavType,
		"armed": v.BaseMode&uint8(common.MAV_MODE_FLAG_SAFETY_ARMED) != 0,
		"mode":  px4ModeName(v.CustomMode), "sysStatus": v.SystemStatus,
		"roll": v.Roll, "pitch": v.Pitch, "yaw": v.Yaw,
		"rollRate": v.RollRate, "pitchRate": v.PitchRate, "yawRate": v.YawRate, "attAge": age(v.attT),
		"gs": v.GroundSpeed, "hdg": v.Heading, "climb": v.Climb, "thr": v.Throttle, "altAmsl": v.AltAMSL,
		"x": v.X, "y": v.Y, "z": v.Z, "vx": v.VX, "vy": v.VY, "vz": v.VZ, "posAge": age(v.posT),
		"batV": v.BatV, "batA": v.BatA, "batAraw": v.BatAraw, "batPct": v.BatPct, "cells": cells, "batMah": v.BatMah, "batCap": paramOr(v.params, "BAT1_CAPACITY", -1), "cellsV": v.CellsV,
		"estFlags": flags, "estVel": v.EstVel, "estPos": v.EstPos, "estHagl": v.EstHagl, "estMag": v.EstMag, "estAge": age(v.estT),
		"dist": v.DistM, "distAge": age(v.distT), "flowQ": v.FlowQ, "flowAge": age(v.flowT),
		"flowX": v.FlowX, "flowY": v.FlowY, "flowVN": v.FlowVN, "flowVE": v.FlowVE, "flowValid": v.FlowValid, "trackEpoch": v.TrackEpoch,
		"escRpm": v.EscRpm, "escAge": age(v.escT), "escOnline": v.EscOnline, "escCount": v.EscCount, "escErr": v.EscErr,
		"servo": v.Servo, "motors": v.motorLayoutLocked(),
		"gpsFix": v.GpsFix, "gpsSats": v.GpsSats, "gpsAge": age(v.gpsT),
		"unixMs": float64(v.UnixUs) / 1000, "unixAge": age(v.unixT),
		"magHdg": v.MagHdg, "magField": v.MagField, "magAge": age(v.magT), "imuYaw": v.ImuYaw,
		"load": v.Load, "rate": math.Round(v.msgRate),
		"paramCount": v.paramCount, "paramGot": len(v.paramByIndex), "paramFetching": v.paramFetching,
		"texts": v.texts[from:], "textTotal": nTexts,
		"posHz": math.Round(v.PosHz), "attHz": math.Round(v.AttHz), "landed": v.LandedState, "landedAge": age(v.landedT),
	}
}

func (m *Manager) Snapshot() map[string]any {
	m.mu.Lock()
	links := make([]Link, 0, len(m.links))
	for _, l := range m.links {
		links = append(links, Link{ID: l.ID, Kind: l.Kind, Desc: l.Desc, Status: l.Status, Rx: l.Rx})
	}
	vs := make([]*Vehicle, 0, len(m.vehicles))
	for _, v := range m.vehicles {
		vs = append(vs, v)
	}
	m.mu.Unlock()
	sort.Slice(links, func(i, j int) bool { return links[i].ID < links[j].ID })
	sort.Slice(vs, func(i, j int) bool { return vs[i].Sys < vs[j].Sys })
	out := make([]map[string]any, 0, len(vs))
	for _, v := range vs {
		out = append(out, v.Snapshot())
	}
	return map[string]any{"links": links, "vehicles": out, "sync": syncSt.Snapshot(), "ctl": theCtl.Snapshot(vs), "update": updSt.Snapshot()}
}

func paramOr(ps map[string]*Param, name string, def float64) float64 {
	if p, ok := ps[name]; ok {
		return p.Value
	}
	return def
}

func (m *Manager) CloseAllTlogs() {
	m.mu.Lock()
	ls := make([]*Link, 0, len(m.links))
	for _, l := range m.links {
		ls = append(ls, l)
	}
	m.mu.Unlock()
	for _, l := range ls {
		l.rec.Close()
	}
}

// motorLayoutLocked：每个电机接在哪个输出口（PWM_MAIN_FUNCn = 101+k 表示电机 k+1），以及几何位置和转向
// （CA_ROTORk_PX 向前、PY 向右，KM>0 逆时针）。调用方持锁。
func (v *Vehicle) motorLayoutLocked() []map[string]any {
	var out []map[string]any
	for k := 0; k < 8; k++ {
		px, ok := v.params[fmt.Sprintf("CA_ROTOR%d_PX", k)]
		if !ok {
			break
		}
		if cnt, ok := v.params["CA_ROTOR_COUNT"]; ok && k >= int(cnt.Value) {
			break
		}
		ch := -1
		for j := 1; j <= 8; j++ {
			if f, ok := v.params[fmt.Sprintf("PWM_MAIN_FUNC%d", j)]; ok && int(f.Value) == 101+k {
				ch = j - 1
			}
		}
		out = append(out, map[string]any{"n": k + 1, "ch": ch, "px": px.Value,
			"py": paramOr(v.params, fmt.Sprintf("CA_ROTOR%d_PY", k), 0), "km": paramOr(v.params, fmt.Sprintf("CA_ROTOR%d_KM", k), 0)})
	}
	return out
}
