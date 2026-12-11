package main

// 单机控制的执行层。
//
// 网页只负责拼积木和显示；程序在这里（Go 后端）执行，网页关掉、卡住都不影响安全规则。
// 每 50 ms（20 Hz）一次：读飞机状态 → 安全检查 → 算出设定点 → 用 SET_POSITION_TARGET_LOCAL_NED 发给飞控 → 记录。
//
// 设定点的发法：水平方向只发速度（北、东），高度发位置（z，NED 向下为正），再加偏航角。
// 水平不发位置，是因为 EKF 切换或重置时位置会跳（旧日志里跳过约 13 m），发位置的话飞控会全速去追；
// 发速度时 tygcs 自己的位置修正有限幅（Kp=0.7/s，最多 0.5 m/s）；检测到跳变就把目标跟着平移（见 tick），连续超过 3 次才中止。
//
// 中止（我们自己发现问题）= 继续发零速度，同时请求切位置模式 POSCTL，切成功就停止发送。
// 被接管（模式被遥控或飞控切走）= 直接停止发送，不抢回来，也不自动重新进 Offboard。
// 起飞：飞机必须先用遥控器解锁（真机上地面站不解锁）；高度设定点高于当前位置时，PX4 在 Offboard 下自己走平滑起飞。

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/bluenviron/gomavlib/v3/pkg/dialects/common"
)

type CtlConfig struct {
	BoxR       float64 `json:"boxR"`       // 安全半径：以起点为圆心的水平距离 m
	MaxAlt     float64 `json:"maxAlt"`     // 最高（相对地面）m
	MinAlt     float64 `json:"minAlt"`     // 程序里的最低高度 m
	VMax       float64 `json:"vMax"`       // 最大水平速度 m/s
	TakeoffAlt float64 `json:"takeoffAlt"` // 一键起飞高度 m
	CellAbort  float64 `json:"cellAbort"`  // 单节电压低于这个值持续 3 s 就中止 V
	CellStart  float64 `json:"cellStart"`  // 单节电压低于这个值不让开始 V
}

func defaultCtlConfig() CtlConfig {
	return CtlConfig{BoxR: 4, MaxAlt: 2.0, MinAlt: 0.3, VMax: 1.0, TakeoffAlt: 0.6, CellAbort: 3.3, CellStart: 3.5}
}

func (c CtlConfig) check() error {
	in := func(x, lo, hi float64, name string) error {
		if !(x >= lo && x <= hi) {
			return fmt.Errorf("%s = %v 不在 %v–%v", name, x, lo, hi)
		}
		return nil
	}
	for _, e := range []error{
		in(c.BoxR, 0.5, 50, "安全半径"), in(c.MaxAlt, 0.5, 10, "最高高度"), in(c.MinAlt, 0.1, c.MaxAlt-0.2, "最低高度"),
		in(c.VMax, 0.1, 3, "最大速度"), in(c.TakeoffAlt, math.Max(0.3, c.MinAlt), c.MaxAlt, "起飞高度"),
		in(c.CellAbort, 2.5, 4.2, "中止电压"), in(c.CellStart, c.CellAbort, 4.3, "开始电压"),
	} {
		if e != nil {
			return e
		}
	}
	return nil
}

// 安全阈值（固定，不放进设置）
const (
	ctlHz          = 20
	ctlKp          = 0.7  // 位置修正 1/s（仿真里 1.0 时方框每条边冲过头约 0.5 m：飞机速度响应约 1 s 滞后，Kp 大了阻尼不够）
	ctlHoldVMax    = 0.5  // 位置修正最多给的速度 m/s
	ctlPosStale    = 0.5  // 位置数据超过这么久没更新就中止 s
	ctlAttStale    = 0.5  // 姿态数据
	ctlHBStale     = 3.0  // 心跳（1 Hz，数传上见过 0.4 Hz，所以放宽；主要靠位置、姿态的 0.5 s）
	ctlJumpM       = 0.5  // 两帧位置之间超出预测这么多就算跳变 m
	ctlYawJumpDeg  = 15.0 // 航向跳变 °
	ctlMaxReanchor = 3    // 一次会话最多跟着 EKF 跳变平移几次，再多就中止
	ctlOverspeed   = 0.7  // 实际水平速度超过最大速度这么多就中止 m/s
	ctlArriveM     = 0.25 // move 到位判定 m
	ctlSettleMax   = 5.0  // move 引导点到终点后最多等这么久 s
	ctlOffboardTO  = 3.0  // 请求 Offboard 后等这么久没进就放弃 s
	ctlPosctlTO    = 3.0  // 中止时请求 POSCTL 最多等这么久 s
	ctlTakeoffTO   = 15.0 // 起飞超时 s
	ctlPrestreamS  = 0.5  // 进 Offboard 前先发这么久设定点 s
	ctlLowCellHold = 3.0  // 低电压持续 s

	// 降落积木。PX4 自带的 Land 在测距 ≤1 m 后只用 0.3 m/s 慢慢蹭，判落地还要约 1 s、再等 COM_DISARM_LAND，
	// 贴地时光流/测距又不可靠，所以会横滑、弹起、蹭半天。这里改成：
	// 0.4 m/s 下降 → 测距连续降到 0.10 m 以下（不是突然跳到下限）且 EKF 高度也低 → 切姿态+油门指令，
	// 机身保持水平，0.4 s 内把油门收到接近怠速（电机不停）→ 落稳后上锁。
	ctlLandV      = 0.4  // 下降速度 m/s
	ctlLandLead   = 0.25 // 高度设定点最多领先实际高度这么多 m
	ctlCutRange   = 0.10 // 测距低于这个值开始收油 m
	ctlCutRampS   = 0.4  // 油门从悬停收到怠速用的时间 s
	ctlIdleThr    = 0.06 // 收油后的油门（0–1）
	ctlLandHoldZ  = 0.30 // 低于这个高度不再做水平位置修正（贴地光流不可靠）m
	ctlDisarmWait = 0.5  // 收到怠速、静止这么久后请求上锁 s
	ctlForceWait  = 1.0  // 普通上锁被拒（PX4 还没判落地）这么久后强制上锁 s
)

type CheckItem struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Need   bool   `json:"need"` // 必须通过才能开始
	Detail string `json:"detail"`
}

type CtlEvent struct {
	T    string  `json:"t"`
	Rel  float64 `json:"rel"` // 相对本次开始的秒数
	Kind string  `json:"kind"`
	Text string  `json:"text"`
}

type Controller struct {
	mu        sync.Mutex
	cfg       CtlConfig
	owner     string // 持有控制权的网页窗口 id
	ownerAddr string
	sim       bool
	s         *ctlSession
	last      map[string]any // 上一次的结果（给网页显示）
	events    []CtlEvent
}

var theCtl = newController()

func newController() *Controller {
	c := &Controller{cfg: defaultCtlConfig()}
	if b, err := os.ReadFile(filepath.Join(dataDir(), "ctl_config.json")); err == nil {
		var cf CtlConfig
		if json.Unmarshal(b, &cf) == nil && cf.check() == nil {
			c.cfg = cf
		}
	}
	return c
}

// ---------------- 飞机状态读取 ----------------

type vstate struct {
	armed               bool
	mode                uint32
	x, y, z, vx, vy, vz float64
	yaw, yawRate        float64
	posT, attT, hb      time.Time
	batV                float64
	cells               int
	landed              int
	landedAge           float64
	groundZ             float64
	groundSet           bool
	dist                float64
	distAge             float64
	linkKind            string
	posHz, attHz        float64
	magHdg, magAge      float64
	flowQ               int
	flowAge             float64
	estFlags            uint32
	estAge              float64
	thrSp, thrAge       float64
	distT               time.Time
	params              map[string]float64
}

var ctlParamNames = []string{"COM_RC_OVERRIDE", "COM_OF_LOSS_T", "COM_OBL_RC_ACT", "NAV_RCL_ACT", "BAT1_N_CELLS", "MPC_THR_HOVER"}

func (v *Vehicle) ctlRead() vstate {
	v.mu.Lock()
	defer v.mu.Unlock()
	s := vstate{armed: v.BaseMode&uint8(common.MAV_MODE_FLAG_SAFETY_ARMED) != 0, mode: v.CustomMode,
		x: v.X, y: v.Y, z: v.Z, vx: v.VX, vy: v.VY, vz: v.VZ, yaw: v.Yaw, yawRate: v.YawRate,
		posT: v.posT, attT: v.attT, hb: v.lastHB, batV: v.BatV, landed: v.LandedState, landedAge: age(v.landedT),
		groundZ: v.GroundZ, groundSet: v.groundSet, dist: v.DistM, distAge: age(v.distT),
		posHz: v.PosHz, attHz: v.AttHz, magHdg: v.MagHdg, magAge: age(v.magT), flowQ: v.FlowQ, flowAge: age(v.flowT),
		estFlags: v.EstFlags, estAge: age(v.estT), thrSp: v.ThrSp, thrAge: age(v.thrT), distT: v.distT, params: map[string]float64{}}
	if v.link != nil {
		s.linkKind = v.link.Kind
	}
	for _, n := range ctlParamNames {
		if p, ok := v.params[n]; ok {
			s.params[n] = p.Value
		}
	}
	s.cells = int(s.params["BAT1_N_CELLS"])
	return s
}

func modeMain(cm uint32) uint32 { return (cm >> 16) & 0xff }
func modeSub(cm uint32) uint32  { return (cm >> 24) & 0xff }

const (
	pxMainPosctl   = 3
	pxMainAuto     = 4
	pxMainOffboard = 6
	pxSubLoiter    = 3
	pxSubLand      = 6
)

func (s vstate) cellV() float64 {
	if s.cells <= 0 || s.batV < 1 {
		return 0
	}
	return s.batV / float64(s.cells)
}

// 地面高度：优先用解锁那一刻的 z；没看到解锁（地面站中途才连上）就用测距推；都没有用 0（EKF 原点一般在开机位置）。
func (s vstate) ground() (float64, string) {
	if s.groundSet {
		return s.groundZ, "解锁时的高度"
	}
	if s.distAge >= 0 && s.distAge < 1 && s.dist > 0.01 {
		return s.z + s.dist, "测距推算"
	}
	return 0, "EKF 原点（没看到解锁，也没有测距）"
}

// ---------------- 发送 ----------------

var procStart = time.Now()

func (v *Vehicle) sendSetpoint(vn, ve, z, yaw float64) error {
	mask := common.POSITION_TARGET_TYPEMASK_X_IGNORE | common.POSITION_TARGET_TYPEMASK_Y_IGNORE |
		common.POSITION_TARGET_TYPEMASK_VZ_IGNORE | common.POSITION_TARGET_TYPEMASK_AX_IGNORE |
		common.POSITION_TARGET_TYPEMASK_AY_IGNORE | common.POSITION_TARGET_TYPEMASK_AZ_IGNORE |
		common.POSITION_TARGET_TYPEMASK_YAW_RATE_IGNORE
	return v.send(&common.MessageSetPositionTargetLocalNed{
		TimeBootMs: uint32(time.Since(procStart).Milliseconds()), TargetSystem: v.Sys, TargetComponent: 1,
		CoordinateFrame: common.MAV_FRAME_LOCAL_NED, TypeMask: mask,
		Z: float32(z), Vx: float32(vn), Vy: float32(ve), Yaw: float32(yaw)})
}

func (v *Vehicle) sendMode(main, sub uint32) error {
	return v.send(&common.MessageCommandLong{TargetSystem: v.Sys, TargetComponent: 1, Command: common.MAV_CMD_DO_SET_MODE,
		Param1: float32(common.MAV_MODE_FLAG_CUSTOM_MODE_ENABLED), Param2: float32(main), Param3: float32(sub)})
}

func (v *Vehicle) sendArm(arm bool) error {
	p := float32(0)
	if arm {
		p = 1
	}
	return v.send(&common.MessageCommandLong{TargetSystem: v.Sys, TargetComponent: 1,
		Command: common.MAV_CMD_COMPONENT_ARM_DISARM, Param1: p})
}

// sendForceDisarm：PX4 还没判落地时普通上锁会被拒（Commander.cpp disarm），21196 是强制。只在确认贴地、怠速后用。
func (v *Vehicle) sendForceDisarm() error {
	return v.send(&common.MessageCommandLong{TargetSystem: v.Sys, TargetComponent: 1,
		Command: common.MAV_CMD_COMPONENT_ARM_DISARM, Param1: 0, Param2: 21196})
}

// sendAttitude：Offboard 姿态+油门。滚转、俯仰为 0（保持水平），偏航 yaw，油门 0–1。
func (v *Vehicle) sendAttitude(yaw, thr float64) error {
	q := [4]float32{float32(math.Cos(yaw / 2)), 0, 0, float32(math.Sin(yaw / 2))}
	return v.send(&common.MessageSetAttitudeTarget{TimeBootMs: uint32(time.Since(procStart).Milliseconds()),
		TargetSystem: v.Sys, TargetComponent: 1,
		TypeMask: common.ATTITUDE_TARGET_TYPEMASK_BODY_ROLL_RATE_IGNORE | common.ATTITUDE_TARGET_TYPEMASK_BODY_PITCH_RATE_IGNORE |
			common.ATTITUDE_TARGET_TYPEMASK_BODY_YAW_RATE_IGNORE,
		Q: q, Thrust: float32(thr)})
}

func (v *Vehicle) requestRate(id uint32, hz float64) {
	_ = v.send(&common.MessageCommandLong{TargetSystem: v.Sys, TargetComponent: 1,
		Command: common.MAV_CMD_SET_MESSAGE_INTERVAL, Param1: float32(id), Param2: float32(1e6 / hz)})
}

// ---------------- 起飞前检查 ----------------

func ctlChecklist(s vstate, sim bool, cfg CtlConfig, paramsLoaded bool) []CheckItem {
	var out []CheckItem
	add := func(name string, ok, need bool, f string, a ...any) {
		out = append(out, CheckItem{Name: name, OK: ok, Need: need, Detail: fmt.Sprintf(f, a...)})
	}
	hb := age(s.hb)
	add("链路", hb >= 0 && hb < ctlHBStale, true, "心跳 %.1f s 前", hb)
	pa := age(s.posT)
	posOK := pa >= 0 && pa < ctlPosStale && s.estFlags&(1<<3) != 0 && s.estFlags&(1<<1) != 0
	add("本地位置", posOK, true, "数据 %.1f s 前，EKF 水平位置%s、水平速度%s", pa, yn(s.estFlags&(1<<3) != 0), yn(s.estFlags&(1<<1) != 0))
	add("数据频率", s.posHz >= 8 && s.attHz >= 8, true, "位置 %.0f Hz、姿态 %.0f Hz（都要 ≥ 8）", s.posHz, s.attHz)
	if s.magAge >= 0 && s.magAge < 2 {
		d := math.Abs(wrapPi(s.magHdg-s.yaw)) * 180 / math.Pi
		add("罗盘与 EKF 航向", d < 10, true, "相差 %.0f°（要 < 10°，否则离地后会重置航向、乱冲）", d)
	} else {
		add("罗盘与 EKF 航向", false, true, "没有罗盘数据")
	}
	if cv := s.cellV(); cv > 0 {
		add("电池", cv >= cfg.CellStart, true, "%.2f V/节（开始要 ≥ %.2f，低于 %.2f 持续 3 s 会中止）", cv, cfg.CellStart, cfg.CellAbort)
	} else {
		add("电池", false, true, "没有电压或不知道节数（BAT1_N_CELLS）")
	}
	if !sim {
		if s.flowAge >= 0 && s.flowAge < 1 {
			add("光流质量", s.flowQ >= 30, false, "%d / 255（只提示，不拦）", s.flowQ)
		} else {
			add("光流质量", false, false, "没有光流数据（只提示，不拦）")
		}
	}
	if !paramsLoaded {
		add("关键参数", false, true, "参数还没读完")
	} else {
		p := s.params
		var bad []string
		if int(p["COM_RC_OVERRIDE"])&2 == 0 {
			bad = append(bad, fmt.Sprintf("COM_RC_OVERRIDE=%v（Offboard 下动杆不能接管，要 3）", p["COM_RC_OVERRIDE"]))
		}
		if p["COM_OF_LOSS_T"] > 1.0 {
			bad = append(bad, fmt.Sprintf("COM_OF_LOSS_T=%v（要 ≤ 1 s）", p["COM_OF_LOSS_T"]))
		}
		if p["COM_OBL_RC_ACT"] != 0 {
			bad = append(bad, fmt.Sprintf("COM_OBL_RC_ACT=%v（要 0：断了切位置模式）", p["COM_OBL_RC_ACT"]))
		}
		if !sim && p["NAV_RCL_ACT"] == 0 {
			bad = append(bad, "NAV_RCL_ACT=0（遥控丢失不处理）")
		}
		if len(bad) == 0 {
			add("关键参数", true, true, "COM_RC_OVERRIDE、COM_OF_LOSS_T、COM_OBL_RC_ACT、NAV_RCL_ACT 都对")
		} else {
			add("关键参数", false, true, "%s", joinCN(bad))
		}
	}
	return out
}

func yn(b bool) string {
	if b {
		return "有效"
	}
	return "无效"
}

func joinCN(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += "；"
		}
		out += s
	}
	return out
}

func checklistOK(items []CheckItem) (bool, string) {
	for _, it := range items {
		if it.Need && !it.OK {
			return false, it.Name + "：" + it.Detail
		}
	}
	return true, ""
}

// ---------------- 会话 ----------------

type stepState struct {
	init     bool
	elapsed  float64
	sN, sE   float64 // move 起点
	sZ       float64
	dN, dE   float64
	dZ       float64
	L, s, cv float64
	arrivedT float64 // 引导点到终点后的时间
	vN, vE   float64 // vel
	y0, y1   float64 // turn
}

// 降落阶段的状态
type landState struct {
	t        float64 // 降落用时 s
	alt0     float64
	zSp      float64
	rng      []rngSample
	lastRngT time.Time
	cut      bool // 已开始收油
	cutT     float64
	thr0     float64
	thr      float64
	stillT   float64
	stuckT   float64 // 低空往下压却不动的时间
	thrHover float64 // 开始降落时的油门
	disarmN  int
	disarmT  float64
	forced   bool
	warned   map[string]bool
}

type rngSample struct {
	t time.Time
	d float64
}

type ctlSession struct {
	v        *Vehicle
	kind     string // takeoff | run
	phase    string // prestream | takeoff | run | paused | ending
	steps    []Step
	progName string
	progWS   json.RawMessage
	i        int
	st       stepState

	origN, origE float64
	groundZ      float64
	groundSrc    string
	tN, tE, tZ   float64 // 名义目标
	h            float64 // 程序航向
	yawSp        float64

	start        time.Time
	ticks        int
	prestreamN   int
	offReqT      time.Time
	offFirstReq  time.Time
	offSeen      bool
	ending       bool
	endReason    string
	endKind      string // done | abort | takeover | lost
	endT         time.Time
	posctlReqT   time.Time
	modeReqN     int
	takeoffOK    float64
	takeoffT     float64
	lowCellSince time.Time

	lastPosT                     time.Time
	lpx, lpy, lpz                float64
	lvx, lvy, lvz                float64
	reanchorN                    int       // 已跟着 EKF 跳变平移的次数（1 s 内的算一次）
	reanchorT                    time.Time // 最近一次平移的时间
	lastAttT                     time.Time
	lyaw, lyawRate               float64
	cmdN, cmdE, cmdZ             float64
	lastCmdN, lastCmdE, lastCmdZ float64 // 最近一拍发出的设定点（测试用）
	sim                          bool
	rec                          *runRec
	land                         *landState
	thrOut                       float64 // 收油时发出的油门（记录用），其他时候 -1
}

// EKF 位置跳了 (dn,de)：坐标系里记着的水平量全部平移同样的量
func (s *ctlSession) shiftNE(dn, de float64) {
	s.origN += dn
	s.origE += de
	s.tN += dn
	s.tE += de
	s.st.sN += dn
	s.st.sE += de
}

// EKF 高度跳了 dz（NED，向下为正）
func (s *ctlSession) shiftZ(dz float64) {
	s.groundZ += dz
	s.tZ += dz
	s.st.sZ += dz
	if s.land != nil {
		s.land.zSp += dz
	}
}

// EKF 航向跳了 dy（弧度）：航向目标、程序的“前”、正在转的起止角一起转
func (s *ctlSession) shiftYaw(dy float64) {
	s.h = wrapPi(s.h + dy)
	s.yawSp = wrapPi(s.yawSp + dy)
	s.st.y0 += dy
	s.st.y1 += dy
}

func (c *Controller) event(s *ctlSession, kind, f string, a ...any) {
	ev := CtlEvent{T: time.Now().Format("15:04:05"), Kind: kind, Text: fmt.Sprintf(f, a...)}
	if s != nil {
		ev.Rel = math.Round(time.Since(s.start).Seconds()*100) / 100
		if s.rec != nil {
			s.rec.event(ev)
		}
		s.v.addText(6, "[单机控制] "+ev.Text)
	}
	c.events = append(c.events, ev)
	if len(c.events) > 100 {
		c.events = c.events[len(c.events)-100:]
	}
}

// Start 开始一次会话。kind=takeoff：只起飞，到高度后切位置模式；kind=run：在地面就先起飞再跑程序，在空中直接跑程序。
func (c *Controller) Start(v *Vehicle, kind string, steps []Step, name string, ws json.RawMessage) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.s != nil {
		return fmt.Errorf("已经在执行了，先停止")
	}
	s0 := v.ctlRead()
	v.mu.Lock()
	loaded := len(v.params) > 0 && !v.paramFetching
	v.mu.Unlock()
	sim := c.sim && s0.linkKind == "udp"
	if ok, why := checklistOK(ctlChecklist(s0, sim, c.cfg, loaded)); !ok {
		return fmt.Errorf("起飞前检查没通过：%s", why)
	}
	if !s0.armed {
		return fmt.Errorf("飞机没有解锁：请先用遥控器解锁%s", map[bool]string{true: "（仿真里点“仿真解锁”）", false: ""}[sim])
	}
	gz, gsrc := s0.ground()
	alt := gz - s0.z
	onGround := s0.landed == 1 || (s0.landed == 0 && alt < 0.15)
	var flat []Step
	if kind == "run" {
		var err error
		if flat, err = flatten(steps); err != nil {
			return err
		}
		hasTakeoff := len(flat) > 0 && flat[0].Op == "takeoff"
		a0 := alt
		if onGround {
			a0 = c.cfg.TakeoffAlt
		}
		pl := makePlan(flat, s0.x, s0.y, a0, s0.yaw, s0.x, s0.y, c.cfg)
		if len(pl.Errors) > 0 {
			return fmt.Errorf("预演没通过：%s", pl.Errors[0].Msg)
		}
		if !onGround && alt < c.cfg.MinAlt-0.1 {
			return fmt.Errorf("现在高度 %.2f m，低于最低高度 %.2f m", alt, c.cfg.MinAlt)
		}
		if hasTakeoff {
			flat = flat[1:] // 在地面：照常先起飞；在空中：跳过（下面记一条事件）
			if !onGround {
				defer func() {
					if c.s != nil {
						c.event(c.s, "info", "已经在空中，跳过「起飞」")
					}
				}()
			}
		}
	} else if !onGround {
		return fmt.Errorf("飞机不在地面（高度 %.2f m），不用起飞", alt)
	}
	s := &ctlSession{v: v, kind: kind, steps: flat, progName: name, progWS: ws, start: time.Now(),
		origN: s0.x, origE: s0.y, groundZ: gz, groundSrc: gsrc, tN: s0.x, tE: s0.y, tZ: s0.z,
		h: s0.yaw, yawSp: s0.yaw, sim: sim, lastPosT: s0.posT, lpx: s0.x, lpy: s0.y, lpz: s0.z,
		lastAttT: s0.attT, lyaw: s0.yaw}
	if onGround {
		s.phase = "prestream"
		s.tZ = gz - c.cfg.TakeoffAlt
	} else {
		s.phase = "prestream"
		s.kind = "run"
	}
	s.takeoffT = -1
	s.thrOut = -1
	if onGround {
		s.takeoffT = 0
	}
	s.rec = newRunRec(s, c.cfg, v)
	c.s = s
	c.last = nil
	what := map[string]string{"takeoff": "一键起飞", "run": "运行程序"}[kind]
	c.event(s, "start", "%s开始：%s，地面高度来自%s，起点 N %.2f E %.2f，航向 %.0f°%s", what,
		map[bool]string{true: "从地面起飞", false: fmt.Sprintf("空中 %.2f m", alt)}[onGround], gsrc, s0.x, s0.y, s0.yaw*180/math.Pi,
		map[bool]string{true: "（仿真）", false: ""}[sim])
	// 控制期间把位置、姿态提到 20 Hz（只改数据流频率，飞控重启后失效）
	v.requestRate(32, 20)
	v.requestRate(30, 20)
	v.requestRate(245, 5)
	v.requestRate(83, 20) // ATTITUDE_TARGET：降落收油从当前油门起步
	go c.loop(s, onGround)
	return nil
}

func (c *Controller) loop(s *ctlSession, takeoffFirst bool) {
	tk := time.NewTicker(time.Second / ctlHz)
	defer tk.Stop()
	takeoffPending := takeoffFirst
	for range tk.C {
		c.mu.Lock()
		if c.s != s {
			c.mu.Unlock()
			return
		}
		st := s.v.ctlRead()
		done := c.tick(s, st, &takeoffPending)
		if done {
			c.finishLocked(s)
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
	}
}

func clampMag(n, e, max float64) (float64, float64) {
	m := math.Hypot(n, e)
	if m > max && m > 0 {
		return n * max / m, e * max / m
	}
	return n, e
}

// abort：我们自己发现问题。继续发零速度，请求切位置模式。
func (c *Controller) abort(s *ctlSession, kind, f string, a ...any) {
	if s.ending {
		return
	}
	s.ending, s.endKind, s.endReason, s.endT = true, kind, fmt.Sprintf(f, a...), time.Now()
	c.event(s, kind, "%s", s.endReason)
}

// tick 返回 true 表示会话结束。
func (c *Controller) tick(s *ctlSession, st vstate, takeoffPending *bool) bool {
	const dt = 1.0 / ctlHz
	s.ticks++
	v := s.v
	cfg := c.cfg
	alt := s.groundZ - st.z
	mode := modeMain(st.mode)

	if !st.armed {
		if s.land != nil && s.land.cut && !s.ending {
			s.ending, s.endKind, s.endT = true, "done", time.Now()
			s.endReason = fmt.Sprintf("降落完成，已上锁（降落用时 %.1f s，收油后 %.1f s%s）", s.land.t, s.land.cutT,
				map[bool]string{true: "，用了强制上锁", false: ""}[s.land.forced])
			c.event(s, "done", "%s", s.endReason)
		} else if !s.ending {
			c.abort(s, "lost", "飞机已上锁，停止发送")
		}
		return true
	}

	// ---------- 结束中：发零速度，切位置模式 ----------
	if s.ending {
		if s.endKind == "takeover" {
			return true
		}
		if mode == pxMainPosctl || mode == pxMainAuto { // 已经是位置模式（或者有人点了降落）
			c.event(s, "info", "已切到 %s，停止发送", px4ModeName(st.mode))
			return true
		}
		if time.Since(s.endT).Seconds() > ctlPosctlTO {
			c.event(s, "warn", "%.0f 秒内没切到位置模式或 Hold，停止发送，交给飞控的失控保护（COM_OF_LOSS_T 后切位置模式或更低）", ctlPosctlTO)
			return true
		}
		if s.land != nil && time.Since(s.posctlReqT) > 300*time.Millisecond {
			// 降落途中出问题：不回到半空悬停，交给 PX4 自己的 Land 继续降（没有 GPS 也能用）
			_ = v.sendMode(pxMainAuto, pxSubLand)
			s.posctlReqT = time.Now()
		} else if time.Since(s.posctlReqT) > 300*time.Millisecond {
			// 先请求位置模式；1.5 s 还没切过去（例如仿真里没有遥控器，PX4 不让进位置模式），
			// 就和 Hold 交替请求。Hold 要 GPS，真机没 GPS 时会被拒，但真机有遥控器，位置模式本来就能进。
			s.modeReqN++
			if time.Since(s.endT) < 1500*time.Millisecond || s.modeReqN%2 == 0 { // 按请求次数交替（按拍数奇偶会每次落在同一边）
				_ = v.sendMode(pxMainPosctl, 0)
			} else {
				_ = v.sendMode(pxMainAuto, pxSubLoiter)
			}
			s.posctlReqT = time.Now()
		}
		_ = v.sendSetpoint(0, 0, st.z, s.yawSp)
		s.rec.sample(s, st, 0, 0, st.z, s.yawSp)
		return false
	}

	// ---------- 安全检查 ----------
	if a := age(st.hb); a < 0 || a > ctlHBStale {
		c.abort(s, "abort", "心跳中断 %.1f s", a)
	} else if a := age(st.posT); a < 0 || a > ctlPosStale {
		c.abort(s, "abort", "位置数据中断 %.1f s", a)
	} else if a := age(st.attT); a < 0 || a > ctlAttStale {
		c.abort(s, "abort", "姿态数据中断 %.1f s", a)
	}
	if s.offSeen && mode != pxMainOffboard && !s.ending {
		s.ending, s.endKind, s.endT = true, "takeover", time.Now()
		s.endReason = fmt.Sprintf("模式被切到 %s（遥控接管或飞控失控保护），停止发送，不再抢回", px4ModeName(st.mode))
		c.event(s, "takeover", "%s", s.endReason)
		return true
	}
	// 降落阶段：位置/航向跳变、超速只提醒，不中止（中止会回到半空悬停）；水平修正改为就地，继续往下降
	trip := func(kind, f string, a ...any) {
		if s.land == nil {
			c.abort(s, "abort", f, a...)
			return
		}
		if !s.land.warned[kind] {
			s.land.warned[kind] = true
			c.event(s, "warn", "降落中："+f+"，不中止，就地继续降落", a...)
		}
		s.tN, s.tE = st.x, st.y
	}
	// 位置/高度/航向跳变：每来一帧新数据，和按上一帧速度推算的值比。
	// 跳变几乎都是 EKF 重置或主实例切换（真机起飞后 1–3 s 常见，跳 3–5 m），飞机本身没动。
	// 处理办法和 PX4 内部一样：把所有“记在坐标系里的东西”（目标点、安全圈圆心、地面高度、航向目标）
	// 跟着平移/旋转同样的量，飞机就不会去追一个其实不存在的位移。一次会话最多容忍 ctlMaxReanchor 次，再多就中止。
	reanchor := func(kind, f string, a ...any) bool {
		if time.Since(s.reanchorT) > time.Second { // 一次 EKF 切换常常位置、航向一起跳，1 s 内算同一次
			s.reanchorN++
		}
		s.reanchorT = time.Now()
		if s.reanchorN > ctlMaxReanchor && s.land == nil {
			c.abort(s, "abort", f+"；本次已是第 %d 次，估计不稳定，中止", append(a, s.reanchorN)...)
			return false
		}
		if s.land != nil {
			if !s.land.warned[kind] {
				s.land.warned[kind] = true
				c.event(s, "warn", "降落中："+f+"，目标跟着平移，继续降落", a...)
			}
		} else {
			c.event(s, "warn", f+"，目标和安全圈跟着平移，继续（第 %d 次）", append(a, s.reanchorN)...)
		}
		return true
	}
	if !st.posT.Equal(s.lastPosT) {
		pdt := st.posT.Sub(s.lastPosT).Seconds()
		if pdt > 0 && pdt < 1 {
			pn, pe, pz := s.lpx+s.lvx*pdt, s.lpy+s.lvy*pdt, s.lpz+s.lvz*pdt
			if d := math.Hypot(st.x-pn, st.y-pe); d > ctlJumpM {
				if reanchor("pos", "位置跳变 %.2f m（EKF 重置或切换）", d) {
					s.shiftNE(st.x-pn, st.y-pe)
				}
			}
			if d := st.z - pz; math.Abs(d) > ctlJumpM {
				if reanchor("alt", "高度跳变 %.2f m（EKF 重置或切换）", math.Abs(d)) {
					s.shiftZ(d)
				}
			}
		}
		s.lastPosT, s.lpx, s.lpy, s.lpz, s.lvx, s.lvy, s.lvz = st.posT, st.x, st.y, st.z, st.vx, st.vy, st.vz
	}
	if !st.attT.Equal(s.lastAttT) {
		adt := st.attT.Sub(s.lastAttT).Seconds()
		if adt > 0 && adt < 1 {
			dy := wrapPi(st.yaw - s.lyaw - 0.5*(st.yawRate+s.lyawRate)*adt)
			if d := math.Abs(dy) * 180 / math.Pi; d > ctlYawJumpDeg {
				if reanchor("yaw", "航向跳变 %.0f°（EKF 重置航向）", d) {
					s.shiftYaw(dy)
				}
			}
		}
		s.lastAttT, s.lyaw, s.lyawRate = st.attT, st.yaw, st.yawRate
	}
	if d := math.Hypot(st.x-s.origN, st.y-s.origE); d > cfg.BoxR {
		c.abort(s, "abort", "离起点 %.2f m，超出安全半径 %.1f m", d, cfg.BoxR)
	}
	if alt > cfg.MaxAlt {
		c.abort(s, "abort", "高度 %.2f m 超过上限 %.2f m", alt, cfg.MaxAlt)
	}
	if (s.phase == "run" || s.phase == "paused") && alt < cfg.MinAlt-0.1 {
		c.abort(s, "abort", "高度 %.2f m 低于下限 %.2f m", alt, cfg.MinAlt)
	}
	if sp := math.Hypot(st.vx, st.vy); sp > cfg.VMax+ctlOverspeed {
		trip("spd", "水平速度 %.2f m/s 超限（上限 %.1f）", sp, cfg.VMax)
	}
	if cv := st.cellV(); cv > 0 && cv < cfg.CellAbort {
		if s.lowCellSince.IsZero() {
			s.lowCellSince = time.Now()
		} else if time.Since(s.lowCellSince).Seconds() > ctlLowCellHold {
			c.abort(s, "abort", "电压 %.2f V/节，低于 %.2f 已超过 %.0f s", cv, cfg.CellAbort, ctlLowCellHold)
		}
	} else {
		s.lowCellSince = time.Time{}
	}
	if s.ending {
		return c.tick(s, st, takeoffPending) // 进入结束流程，本拍就开始发零速度
	}

	// ---------- 算设定点 ----------
	hold := func(n, e float64) (float64, float64) {
		return clampMag(ctlKp*(n-st.x), ctlKp*(e-st.y), ctlHoldVMax)
	}
	var vn, ve float64
	z := s.tZ
	switch s.phase {
	case "prestream":
		if *takeoffPending {
			z = s.groundZ - cfg.TakeoffAlt // 还没进 Offboard，飞控不用；进了就开始起飞
		} else {
			vn, ve = hold(s.tN, s.tE)
		}
		s.prestreamN++
		if float64(s.prestreamN)*dt >= ctlPrestreamS {
			if mode == pxMainOffboard {
				s.offSeen = true
				c.event(s, "info", "已进入 Offboard")
				if *takeoffPending {
					s.phase = "takeoff"
				} else {
					s.phase = "run"
				}
			} else {
				if s.offFirstReq.IsZero() {
					s.offFirstReq = time.Now()
				}
				if time.Since(s.offFirstReq).Seconds() > ctlOffboardTO {
					c.abort(s, "abort", "飞控 %.0f 秒内没有进入 Offboard（看“消息”页飞控的拒绝原因）", ctlOffboardTO)
				} else if time.Since(s.offReqT) > 500*time.Millisecond {
					_ = v.sendMode(pxMainOffboard, 0)
					s.offReqT = time.Now()
				}
			}
		}
	case "takeoff":
		s.takeoffT += dt
		z = s.groundZ - cfg.TakeoffAlt
		s.tZ = z
		if alt > 0.15 {
			vn, ve = hold(s.tN, s.tE)
		}
		// PX4 落地检测还报“在地面”就不算起飞完成：EKF 高度在地上会漂（仿真里见过地上每秒漂 0.2 m，误判过一次）
		onGroundPX := st.landed == 1 && st.landedAge >= 0 && st.landedAge < 1
		if alt >= cfg.TakeoffAlt-0.15 && !onGroundPX { // 仿真里高度有 0.1 m 左右的稳态误差，0.08 太严会超时；程序里高度设定点仍按起飞高度
			s.takeoffOK += dt
		} else {
			s.takeoffOK = 0
		}
		if s.takeoffOK >= 1.0 {
			*takeoffPending = false
			c.event(s, "info", "起飞完成，高度 %.2f m，用时 %.1f s", alt, s.takeoffT)
			if s.kind == "takeoff" {
				s.ending, s.endKind, s.endReason, s.endT = true, "done", "起飞完成，切位置模式悬停", time.Now()
				return false
			}
			s.phase = "run"
			s.h, s.yawSp = st.yaw, st.yaw // 程序的“前”= 起飞后的机头方向
		} else if s.takeoffT > ctlTakeoffTO {
			c.abort(s, "abort", "起飞 %.0f 秒还没到 %.2f m（现在 %.2f m）", ctlTakeoffTO, cfg.TakeoffAlt, alt)
		}
	case "paused":
		vn, ve = hold(s.cmdN, s.cmdE)
		z = s.cmdZ
	case "landing":
		return c.landTick(s, st, dt)
	case "run":
		if s.i < len(s.steps) && s.steps[s.i].Op == "land" {
			s.phase = "landing"
			s.land = &landState{alt0: alt, zSp: s.tZ, warned: map[string]bool{}}
			if st.thrAge >= 0 && st.thrAge < 0.5 {
				s.land.thrHover = st.thrSp
			}
			c.event(s, "step", "第 %d/%d 步：降落（%.1f m/s 下降，测距 < %.2f m 收油）", s.i+1, len(s.steps), ctlLandV, ctlCutRange)
			return c.landTick(s, st, dt)
		}
		var fin bool
		vn, ve, z, fin = c.runStep(s, st, dt)
		if fin {
			s.ending, s.endKind, s.endReason, s.endT = true, "done", "程序完成，切位置模式悬停", time.Now()
			c.event(s, "done", "%s", s.endReason)
		}
	}
	if s.phase != "paused" {
		s.cmdN, s.cmdE, s.cmdZ = s.tN, s.tE, s.tZ
		if s.phase == "run" && s.i < len(s.steps) && s.steps[s.i].Op == "move" && s.st.init {
			ss := &s.st
			k := 0.0
			if ss.L > 0 {
				k = ss.s / ss.L
			}
			s.cmdN, s.cmdE, s.cmdZ = ss.sN+ss.dN*k, ss.sE+ss.dE*k, ss.sZ+ss.dZ*k
		}
	}
	vn, ve = clampMag(vn, ve, cfg.VMax)
	if s.ending {
		vn, ve, z = 0, 0, st.z
	}
	s.lastCmdN, s.lastCmdE, s.lastCmdZ = vn, ve, z
	_ = v.sendSetpoint(vn, ve, z, s.yawSp)
	s.rec.sample(s, st, vn, ve, z, s.yawSp)
	return false
}

// runStep 执行当前积木，返回设定点（北、东速度，z），fin=true 表示整个程序跑完。
func (c *Controller) runStep(s *ctlSession, st vstate, dt float64) (vn, ve, z float64, fin bool) {
	hold := func(n, e float64) (float64, float64) {
		return clampMag(ctlKp*(n-st.x), ctlKp*(e-st.y), ctlHoldVMax)
	}
	for s.i < len(s.steps) {
		step := s.steps[s.i]
		ss := &s.st
		if !ss.init {
			*ss = stepState{init: true}
			switch step.Op {
			case "move":
				ss.sN, ss.sE, ss.sZ = s.tN, s.tE, s.tZ
				ss.dN, ss.dE = fr2ne(step.Fwd, step.Right, s.h)
				ss.dZ = -step.Up
				ss.L = math.Sqrt(ss.dN*ss.dN + ss.dE*ss.dE + ss.dZ*ss.dZ)
			case "vel":
				ss.vN, ss.vE = fr2ne(step.Fwd, step.Right, s.h)
			case "turn":
				ss.y0 = s.h
				ss.y1 = s.h + step.Deg*math.Pi/180
			}
			c.event(s, "step", "第 %d/%d 步：%s", s.i+1, len(s.steps), stepText(step))
		}
		ss.elapsed += dt
		switch step.Op {
		case "mark":
			c.event(s, "mark", "标记：%s", step.Text)
		case "hover":
			vn, ve = hold(s.tN, s.tE)
			if ss.elapsed < step.Dur {
				return vn, ve, s.tZ, false
			}
		case "vel":
			if ss.elapsed < step.Dur {
				return ss.vN, ss.vE, s.tZ, false
			}
			s.tN, s.tE = st.x, st.y // 速度阶跃是开环的，结束后就地作为新的名义位置
		case "turn":
			total := math.Abs(ss.y1 - ss.y0)
			done := math.Min(total, ctlYawRate*math.Pi/180*ss.elapsed)
			sgn := 1.0
			if ss.y1 < ss.y0 {
				sgn = -1
			}
			s.yawSp = wrapPi(ss.y0 + sgn*done)
			vn, ve = hold(s.tN, s.tE)
			if done < total {
				return vn, ve, s.tZ, false
			}
			if math.Abs(wrapPi(st.yaw-ss.y1)) > 8*math.Pi/180 && ss.arrivedT < 3 {
				ss.arrivedT += dt
				return vn, ve, s.tZ, false
			}
			s.h = wrapPi(ss.y1)
			s.yawSp = s.h
		case "move":
			if ss.L < 1e-6 {
				break
			}
			if ss.s < ss.L {
				ss.cv = math.Min(math.Min(ss.cv+ctlAcc*dt, step.Speed), math.Sqrt(2*ctlAcc*(ss.L-ss.s)))
				if ss.cv < 0.05 {
					ss.cv = math.Min(0.05, step.Speed)
				}
				ss.s = math.Min(ss.L, ss.s+ss.cv*dt)
			}
			k := ss.s / ss.L
			cn, ce, cz := ss.sN+ss.dN*k, ss.sE+ss.dE*k, ss.sZ+ss.dZ*k
			ffN, ffE := 0.0, 0.0
			if ss.s < ss.L {
				ffN, ffE = ss.cv*ss.dN/ss.L, ss.cv*ss.dE/ss.L
			}
			cN, cE := clampMag(ctlKp*(cn-st.x), ctlKp*(ce-st.y), ctlHoldVMax)
			vn, ve = ffN+cN, ffE+cE
			if ss.s < ss.L {
				return vn, ve, cz, false
			}
			endN, endE, endZ := ss.sN+ss.dN, ss.sE+ss.dE, ss.sZ+ss.dZ
			dErr := math.Sqrt(math.Pow(endN-st.x, 2) + math.Pow(endE-st.y, 2) + math.Pow(endZ-st.z, 2))
			if dErr > ctlArriveM && ss.arrivedT < ctlSettleMax {
				ss.arrivedT += dt
				return vn, ve, endZ, false
			}
			if dErr > ctlArriveM {
				c.event(s, "warn", "第 %d 步 %.0f 秒没到位（差 %.2f m），继续下一步", s.i+1, ctlSettleMax, dErr)
			}
			s.tN, s.tE, s.tZ = endN, endE, endZ
		}
		// 这一步完成
		s.i++
		s.st = stepState{}
		if s.i >= len(s.steps) {
			vn, ve = hold(s.tN, s.tE)
			return vn, ve, s.tZ, true
		}
		if step.Op != "mark" {
			// 下一步从下一拍开始算，避免一拍里连跑多步
			vn, ve = hold(s.tN, s.tE)
			return vn, ve, s.tZ, false
		}
	}
	vn, ve = hold(s.tN, s.tE)
	return vn, ve, s.tZ, true
}

// landTick：降落阶段的一拍。返回 true 表示会话结束。
func (c *Controller) landTick(s *ctlSession, st vstate, dt float64) bool {
	v, L := s.v, s.land
	L.t += dt
	alt := s.groundZ - st.z
	if !st.distT.Equal(L.lastRngT) && st.distAge >= 0 && st.distAge < 0.3 {
		L.lastRngT = st.distT
		L.rng = append(L.rng, rngSample{st.distT, st.dist})
	}
	for len(L.rng) > 0 && time.Since(L.rng[0].t) > 2*time.Second {
		L.rng = L.rng[1:]
	}

	if !L.cut {
		// 下降：高度设定点按 ctlLandV 往下走，最多领先实际高度 ctlLandLead
		L.zSp = math.Min(L.zSp+ctlLandV*dt, st.z+ctlLandLead)
		vn, ve := 0.0, 0.0
		if alt > ctlLandHoldZ {
			vn, ve = clampMag(ctlKp*(s.tN-st.x), ctlKp*(s.tE-st.y), ctlHoldVMax)
		}
		// 收油条件
		rngOK, why := false, ""
		if st.distAge >= 0 && st.distAge < 0.3 && st.dist <= ctlCutRange {
			// 连续性：掉到 0.12 以下之前的最后一个读数要 ≤ 0.25 m、在 1 s 以内，说明是一路小步降下来的，
			// 不是从高处一下跳到下限（11-26 日志里 0.5 m 时测距跳到 0.02）
			for k := len(L.rng) - 1; k >= 0; k-- {
				if r := L.rng[k]; r.d > 0.12 {
					rngOK = r.d <= 0.25 && time.Since(r.t) < time.Second
					if !rngOK {
						why = fmt.Sprintf("测距从 %.2f m 一下跳到 %.2f m", r.d, st.dist)
					}
					break
				}
			}
			if !rngOK && why == "" {
				why = "测距一直在底部（没看到它降下来）"
			}
		}
		if s.sim && alt < ctlCutRange { // SIH 没有测距，仿真里只看 EKF 高度
			rngOK = true
		}
		ekfOK := alt < 0.4 // 只防“明明在 1 m 却说测距到底”；EKF 地面高度可能偏 0.2 m 以上，不能卡太死
		still := math.Hypot(st.vx, st.vy) < 0.5 && st.vz > -0.1
		pxLanded := st.landed == 1 && st.landedAge >= 0 && st.landedAge < 1 && alt < ctlLandHoldZ
		// 压不下去：低空、一直往下压，竖直速度却 1 s 都接近 0 → 已经贴地（EKF 地面高度有偏差时会这样，
		// 仿真里见过地面在 EKF 0.2–0.27 m）。真机要测距也在底部；测距没数据时要求油门已明显低于悬停。
		rngFresh := st.distAge >= 0 && st.distAge < 0.3
		if alt < 0.4 && math.Abs(st.vz) < 0.1 {
			L.stuckT += dt
		} else {
			L.stuckT = 0
		}
		thrLow := L.thrHover > 0.05 && st.thrAge >= 0 && st.thrAge < 0.5 && st.thrSp < 0.85*L.thrHover
		stuck := L.stuckT >= 1.0 && (s.sim || (rngFresh && st.dist <= 0.12) || (!rngFresh && thrLow))
		if (rngOK && ekfOK && still) || pxLanded || stuck {
			L.cut = true
			L.thr0 = 0.5
			if st.thrAge >= 0 && st.thrAge < 0.5 && st.thrSp > 0.05 && st.thrSp < 0.9 {
				L.thr0 = st.thrSp
			} else if h := st.params["MPC_THR_HOVER"]; h > 0.05 {
				L.thr0 = h
			}
			L.thr = L.thr0
			why := "测距连续降到底"
			if pxLanded {
				why = "PX4 判定已落地"
			} else if !(rngOK && ekfOK && still) {
				why = fmt.Sprintf("往下压 %.1f s 不动", L.stuckT)
			}
			c.event(s, "info", "贴地收油（%s）：测距 %.2f m、EKF 高度 %.2f m，油门 %.2f → %.2f（%.1f s）", why, st.dist, alt,
				L.thr0, ctlIdleThr, ctlCutRampS)
		} else {
			if why != "" && !L.warned["rng"] {
				L.warned["rng"] = true
				c.event(s, "warn", "%s，先不收油，继续降，等 EKF 高度和 PX4 落地判定", why)
			}
			if L.t > L.alt0/ctlLandV+10 {
				c.abort(s, "abort", "降落 %.0f s 还没贴地（高度 %.2f m、测距 %.2f m），交给 PX4 降落模式", L.t, alt, st.dist)
				return false
			}
			s.lastCmdN, s.lastCmdE, s.lastCmdZ = vn, ve, L.zSp
			_ = v.sendSetpoint(vn, ve, L.zSp, s.yawSp)
			s.rec.sample(s, st, vn, ve, L.zSp, s.yawSp)
			return false
		}
	}

	// ---------- 收油 ----------
	L.cutT += dt
	k := math.Min(1, L.cutT/ctlCutRampS)
	L.thr = L.thr0 + (ctlIdleThr-L.thr0)*k
	// 收油后又离地（测距变大），说明判断错了：交给 PX4 Land（它会重新接管油门）
	if st.distAge >= 0 && st.distAge < 0.3 && st.dist > 0.25 && !s.sim {
		c.abort(s, "abort", "收油后测距又变成 %.2f m（可能没贴地），交给 PX4 降落模式", st.dist)
		return false
	}
	// 不看 EKF 竖直速度：贴地后 EKF 高度可能会漂（仿真里落地后 vz 一直报 -0.2 m/s），真贴地靠测距没变大来保证
	pxLanded := st.landed == 1 && st.landedAge >= 0 && st.landedAge < 1
	if k >= 1 && (math.Hypot(st.vx, st.vy) < 0.3 || pxLanded) {
		L.stillT += dt
		if pxLanded {
			L.stillT = math.Max(L.stillT, ctlDisarmWait)
		}
	} else {
		L.stillT = 0
	}
	if L.stillT >= ctlDisarmWait {
		L.disarmT += dt
		if L.disarmN == 0 || (L.disarmT > 0.5*float64(L.disarmN) && L.disarmN < 4) {
			_ = v.sendArm(false)
			L.disarmN++
		}
		if L.disarmT > ctlForceWait && !L.forced {
			L.forced = true
			c.event(s, "info", "PX4 还没判落地，普通上锁没生效，已怠速贴地 %.1f s，发强制上锁", L.disarmT)
			_ = v.sendForceDisarm()
		}
		if L.forced && L.disarmT > ctlForceWait+2 {
			c.abort(s, "abort", "强制上锁也没生效，交给 PX4 降落模式（请用遥控器上锁）")
			return false
		}
	}
	s.thrOut = L.thr
	_ = v.sendAttitude(s.yawSp, L.thr)
	s.rec.sample(s, st, 0, 0, st.z, s.yawSp)
	return false
}

func stepText(s Step) string {
	switch s.Op {
	case "land":
		return "land"
	case "takeoff":
		return "take off"
	case "move":
		return fmt.Sprintf("move fwd %.2g right %.2g up %.2g m @ %.2g m/s", s.Fwd, s.Right, s.Up, s.Speed)
	case "vel":
		return fmt.Sprintf("velocity fwd %.2g right %.2g m/s for %.2g s", s.Fwd, s.Right, s.Dur)
	case "hover":
		return fmt.Sprintf("hover %.2g s", s.Dur)
	case "turn":
		return fmt.Sprintf("turn %+.0f°", s.Deg)
	case "mark":
		return "mark " + s.Text
	}
	return s.Op
}

func (c *Controller) finishLocked(s *ctlSession) {
	if s.endReason == "" {
		s.endReason, s.endKind = "结束", "done"
	}
	s.rec.close(s)
	c.last = map[string]any{"kind": s.endKind, "reason": s.endReason, "t": time.Now().Format("15:04:05"),
		"dir": s.rec.dir, "dur": math.Round(time.Since(s.start).Seconds()*10) / 10}
	c.s = nil
	KickSync()
}

// Stop：任何窗口都能按，不要求控制权。
func (c *Controller) Stop(why string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.s == nil {
		return false
	}
	c.abort(c.s, "abort", "%s", why)
	return true
}

func (c *Controller) Pause(p bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.s
	if s == nil || s.ending {
		return fmt.Errorf("没有在执行")
	}
	if p && s.phase == "run" {
		s.phase = "paused"
		c.event(s, "info", "暂停（原地悬停，仍在 Offboard）")
	} else if !p && s.phase == "paused" {
		s.phase = "run"
		c.event(s, "info", "继续")
	} else {
		return fmt.Errorf("现在是 %s，不能%s", s.phase, map[bool]string{true: "暂停", false: "继续"}[p])
	}
	return nil
}

// Land：切 AUTO.LAND。降落只要粗略的本地位置，没有 GPS 也能用。会话（如果有）随之结束，不再发设定点。
func (c *Controller) Land(v *Vehicle) error {
	c.mu.Lock()
	if s := c.s; s != nil && s.v == v && !s.ending {
		s.ending, s.endKind, s.endReason, s.endT = true, "abort", "点了降落", time.Now()
		c.event(s, "abort", "点了降落")
	}
	c.mu.Unlock()
	if err := v.sendMode(pxMainAuto, pxSubLand); err != nil {
		return err
	}
	go func() { // 再补发两次，数传丢包时也能收到
		for k := 0; k < 2; k++ {
			time.Sleep(300 * time.Millisecond)
			_ = v.sendMode(pxMainAuto, pxSubLand)
		}
	}()
	return nil
}

func (c *Controller) Snapshot(vs []*Vehicle) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]any{"owner": c.owner, "ownerAddr": c.ownerAddr, "sim": c.sim, "cfg": c.cfg, "last": c.last}
	ev := c.events
	if len(ev) > 30 {
		ev = ev[len(ev)-30:]
	}
	out["events"] = ev
	checks := map[string]any{}
	for _, v := range vs {
		st := v.ctlRead()
		v.mu.Lock()
		loaded := len(v.params) > 0 && !v.paramFetching
		v.mu.Unlock()
		sim := c.sim && st.linkKind == "udp"
		gz, gsrc := st.ground()
		checks[fmt.Sprint(v.Sys)] = map[string]any{"items": ctlChecklist(st, sim, c.cfg, loaded), "alt": gz - st.z, "groundSrc": gsrc, "sim": sim}
	}
	out["checks"] = checks
	if s := c.s; s != nil {
		cur := map[string]any{"sys": s.v.Sys, "kind": s.kind, "phase": s.phase, "i": s.i, "n": len(s.steps),
			"elapsed": math.Round(time.Since(s.start).Seconds()*10) / 10, "ending": s.ending, "endReason": s.endReason,
			"origN": s.origN, "origE": s.origE, "cmdN": s.cmdN, "cmdE": s.cmdE, "name": s.progName}
		if s.i < len(s.steps) {
			cur["stepId"] = s.steps[s.i].ID
			cur["stepText"] = stepText(s.steps[s.i])
		}
		out["run"] = cur
	}
	return out
}
