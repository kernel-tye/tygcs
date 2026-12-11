package main

// 单机控制执行层的单元测试：用编造的飞机状态逐条触发安全规则，确认会中止、原因对。
// 这些情况（位置跳变、出安全圈、低电压……）在仿真里不好人为制造。
// 飞机没有链路，send 会返回错误，tick 里忽略，不影响逻辑。

import (
	"math"
	"strings"
	"testing"
	"time"
)

func testSession(t *testing.T, steps []Step) (*Controller, *ctlSession) {
	t.Helper()
	c := &Controller{cfg: defaultCtlConfig()}
	flat, err := flatten(steps)
	if err != nil {
		t.Fatal(err)
	}
	v := newVehicle(1)
	now := time.Now()
	s := &ctlSession{v: v, kind: "run", phase: "run", steps: flat, start: now, offSeen: true,
		origN: 0, origE: 0, groundZ: 0, tN: 0, tE: 0, tZ: -1, h: 0, yawSp: 0,
		lastPosT: now.Add(-50 * time.Millisecond), lpz: -1, lastAttT: now.Add(-50 * time.Millisecond)}
	c.s = s
	return c, s
}

// 正常悬停在 1 m 的状态
func okState() vstate {
	now := time.Now()
	return vstate{armed: true, mode: pxMainOffboard << 16, z: -1, posT: now, attT: now, hb: now, batV: 12.0, cells: 3, landed: 2}
}

func tickOnce(c *Controller, s *ctlSession, st vstate) bool {
	tp := false
	return c.tick(s, st, &tp)
}

func wantEnd(t *testing.T, s *ctlSession, kind, substr string) {
	t.Helper()
	if !s.ending || s.endKind != kind || !strings.Contains(s.endReason, substr) {
		t.Fatalf("想要 %s「%s」，实际 ending=%v kind=%s reason=%s", kind, substr, s.ending, s.endKind, s.endReason)
	}
}

func hover() []Step { return []Step{{Op: "hover", Dur: 100}} }

func TestNormalHoverNoAbort(t *testing.T) {
	c, s := testSession(t, hover())
	for i := 0; i < 20; i++ {
		st := okState()
		if tickOnce(c, s, st) || s.ending {
			t.Fatalf("正常悬停不该结束：%s", s.endReason)
		}
		s.lastPosT, s.lastAttT = st.posT.Add(-50*time.Millisecond), st.attT.Add(-50*time.Millisecond)
	}
}

func TestStalePosition(t *testing.T) {
	c, s := testSession(t, hover())
	st := okState()
	st.posT = time.Now().Add(-800 * time.Millisecond)
	s.lastPosT = st.posT
	tickOnce(c, s, st)
	wantEnd(t, s, "abort", "位置数据中断")
}

func TestStaleAttitude(t *testing.T) {
	c, s := testSession(t, hover())
	st := okState()
	st.attT = time.Now().Add(-700 * time.Millisecond)
	s.lastAttT = st.attT
	tickOnce(c, s, st)
	wantEnd(t, s, "abort", "姿态数据中断")
}

// EKF 跳变：不中止，目标、安全圈圆心跟着平移
func TestPositionJump(t *testing.T) {
	c, s := testSession(t, hover())
	st := okState()
	st.x, st.y = 4.0, -3.0 // 50 ms 里跳 5 m，速度却是 0（真机 12-10 一键起飞 4 次都是这样被中止的）
	tickOnce(c, s, st)
	if s.ending {
		t.Fatalf("EKF 跳变不该中止：%s", s.endReason)
	}
	if s.tN != 4 || s.tE != -3 || s.origN != 4 || s.origE != -3 || s.reanchorN != 1 {
		t.Fatalf("目标/圆心没跟着平移：t=(%.2f,%.2f) orig=(%.2f,%.2f) n=%d", s.tN, s.tE, s.origN, s.origE, s.reanchorN)
	}
	// 平移后发出的水平修正应当约为 0（不去追假位移）
	if math.Hypot(s.lastCmdN, s.lastCmdE) > 0.01 {
		t.Fatalf("平移后不该去追假位移：发出速度=(%.2f,%.2f)", s.lastCmdN, s.lastCmdE)
	}
}

func TestJumpDuringTakeoff(t *testing.T) {
	c, s := testSession(t, nil)
	s.kind, s.phase = "takeoff", "takeoff"
	s.groundZ, s.tZ = 0, 0
	st := okState()
	st.z, s.lpz = -0.3, -0.3
	st.landed = 2
	tp := true
	c.tick(s, st, &tp)
	s.lastPosT = st.posT.Add(-50 * time.Millisecond)
	st2 := okState()
	st2.z, st2.x, st2.y = -0.3+1.2, 3.5, 2.0 // 高度往下跳 1.2 m、水平跳 4 m
	st2.landed = 2
	st2.yaw = 0.6 // 航向也跳 34°
	c.tick(s, st2, &tp)
	if s.ending {
		t.Fatalf("起飞中 EKF 跳变不该中止：%s", s.endReason)
	}
	if math.Abs(s.groundZ-1.2) > 1e-9 || s.reanchorN != 1 || math.Abs(s.yawSp-0.6) > 1e-9 {
		t.Fatalf("地面高度/航向没跟着平移：groundZ=%.2f yawSp=%.2f n=%d", s.groundZ, s.yawSp, s.reanchorN)
	}
}

func TestTooManyJumps(t *testing.T) {
	c, s := testSession(t, hover())
	x := 0.0
	for i := 0; i < 4; i++ {
		x += 2
		st := okState()
		st.x = x
		tickOnce(c, s, st)
		s.lastPosT, s.lastAttT = st.posT.Add(-50*time.Millisecond), st.attT.Add(-50*time.Millisecond)
		s.reanchorT = s.reanchorT.Add(-2 * time.Second) // 假装两次之间隔了 2 s
	}
	wantEnd(t, s, "abort", "第 4 次")
}

func TestNoFalseJumpWhenMoving(t *testing.T) {
	c, s := testSession(t, hover())
	s.lvx = 1.0 // 上一帧速度 1 m/s，50 ms 走 5 cm
	st := okState()
	st.x, st.vx = 0.05, 1.0
	tickOnce(c, s, st)
	if s.ending {
		t.Fatalf("正常移动不该判跳变：%s", s.endReason)
	}
}

func TestYawJump(t *testing.T) {
	c, s := testSession(t, hover())
	st := okState()
	st.yaw = 40 * math.Pi / 180
	tickOnce(c, s, st)
	if s.ending || math.Abs(s.yawSp-st.yaw) > 1e-9 || math.Abs(s.h-st.yaw) > 1e-9 {
		t.Fatalf("航向跳变应平移航向目标、不中止：ending=%v yawSp=%.3f h=%.3f", s.ending, s.yawSp, s.h)
	}
}

func TestBox(t *testing.T) {
	c, s := testSession(t, hover())
	st := okState()
	st.x, s.lpx = 4.2, 4.2 // 慢慢飘出去（没有跳变）
	tickOnce(c, s, st)
	wantEnd(t, s, "abort", "安全半径")
}

func TestMaxAlt(t *testing.T) {
	c, s := testSession(t, hover())
	st := okState()
	st.z, s.lpz = -2.3, -2.3
	tickOnce(c, s, st)
	wantEnd(t, s, "abort", "超过上限")
}

func TestMinAlt(t *testing.T) {
	c, s := testSession(t, hover())
	st := okState()
	st.z, s.lpz = -0.1, -0.1
	tickOnce(c, s, st)
	wantEnd(t, s, "abort", "低于下限")
}

func TestOverspeed(t *testing.T) {
	c, s := testSession(t, hover())
	st := okState()
	st.vx, s.lvx = 1.9, 1.9
	st.x = 1.9 * 0.05
	tickOnce(c, s, st)
	wantEnd(t, s, "abort", "速度")
}

func TestLowCellNeedsThreeSeconds(t *testing.T) {
	c, s := testSession(t, hover())
	st := okState()
	st.batV = 3 * 3.2
	tickOnce(c, s, st)
	if s.ending {
		t.Fatal("低电压刚出现不该马上中止")
	}
	s.lowCellSince = time.Now().Add(-4 * time.Second)
	st = okState()
	st.batV = 3 * 3.2
	tickOnce(c, s, st)
	wantEnd(t, s, "abort", "电压")
}

func TestTakeoverStopsImmediately(t *testing.T) {
	c, s := testSession(t, hover())
	st := okState()
	st.mode = pxMainPosctl << 16
	if !tickOnce(c, s, st) {
		t.Fatal("模式被切走应该立即结束")
	}
	wantEnd(t, s, "takeover", "不再抢回")
}

func TestDisarmEnds(t *testing.T) {
	c, s := testSession(t, hover())
	st := okState()
	st.armed = false
	if !tickOnce(c, s, st) {
		t.Fatal("上锁应该结束")
	}
	wantEnd(t, s, "lost", "上锁")
}

func TestEndingSendsUntilPosctl(t *testing.T) {
	c, s := testSession(t, hover())
	c.abort(s, "abort", "测试")
	st := okState()
	if tickOnce(c, s, st) {
		t.Fatal("还在 Offboard，结束流程应该继续发")
	}
	st.mode = pxMainPosctl << 16
	if !tickOnce(c, s, st) {
		t.Fatal("切到位置模式后应该结束")
	}
	st.mode = pxMainOffboard << 16
	c2, s2 := testSession(t, hover())
	c2.abort(s2, "abort", "测试")
	s2.endT = time.Now().Add(-4 * time.Second)
	if !tickOnce(c2, s2, st) {
		t.Fatal("3 秒没切过去应该放弃，交给飞控")
	}
}

// 用一个完美跟随速度指令的“飞机”跑完整程序：方框应回到起点附近，转 4 次 90° 后航向回到原样。
func TestSquareWithIdealVehicle(t *testing.T) {
	steps := []Step{{Op: "repeat", N: 4, Body: []Step{{Op: "move", Fwd: 2, Speed: 0.5}, {Op: "hover", Dur: 0.5}, {Op: "turn", Deg: 90}}}}
	c, s := testSession(t, steps)
	x, y, z, yaw := 0.0, 0.0, -1.0, 0.0
	maxDev := 0.0
	var visited [][2]float64
	lastI := -1
	for k := 0; k < 20*200; k++ {
		now := time.Now()
		st := vstate{armed: true, mode: pxMainOffboard << 16, x: x, y: y, z: z, yaw: yaw, posT: now, attT: now, hb: now, batV: 12, cells: 3, landed: 2}
		// 让跳变检测按“完美跟随”预测：上一帧速度就是上一拍的指令
		s.lastPosT, s.lastAttT = now.Add(-50*time.Millisecond), now.Add(-50*time.Millisecond)
		s.lpx, s.lpy, s.lpz, s.lyaw = x, y, z, yaw
		s.lvx, s.lvy, s.lvz = 0, 0, 0
		tp := false
		if s.i != lastI {
			visited = append(visited, [2]float64{x, y})
			lastI = s.i
		}
		vn, ve, zc := 0.0, 0.0, z
		if !s.ending {
			// 复制 tick 里算设定点的结果：直接调 runStep
			if done := c.tick(s, st, &tp); done {
				break
			}
			if s.ending {
				break
			}
			vn, ve, zc = s.lastCmdN, s.lastCmdE, s.lastCmdZ
		}
		x += vn * 0.05
		y += ve * 0.05
		z = zc
		yaw = s.yawSp
		if d := math.Max(math.Abs(x), math.Abs(y)); d > maxDev {
			maxDev = d
		}
	}
	if s.endKind != "done" {
		t.Fatalf("程序应正常完成，实际 %s：%s", s.endKind, s.endReason)
	}
	if math.Hypot(x, y) > 0.3 {
		t.Fatalf("方框应回到起点附近，实际差 %.2f m", math.Hypot(x, y))
	}
	if maxDev > 2.3 || maxDev < 1.8 {
		t.Fatalf("方框边长应约 2 m，最远 %.2f", maxDev)
	}
	if math.Abs(wrapPi(yaw)) > 0.05 {
		t.Fatalf("转 4 次 90° 应回到原航向，实际 %.1f°", yaw*180/math.Pi)
	}
}

func TestPlanChecks(t *testing.T) {
	cfg := defaultCtlConfig()
	flat, _ := flatten([]Step{{Op: "move", Fwd: 5, Speed: 0.5}})
	if p := makePlan(flat, 0, 0, 0.6, 0, 0, 0, cfg); len(p.Errors) == 0 || !strings.Contains(p.Errors[0].Msg, "安全半径") {
		t.Fatalf("5 m 应超出 4 m 安全半径：%+v", p.Errors)
	}
	flat, _ = flatten([]Step{{Op: "move", Fwd: 1, Speed: 2}})
	if p := makePlan(flat, 0, 0, 0.6, 0, 0, 0, cfg); len(p.Errors) == 0 {
		t.Fatal("速度 2 m/s 超过 1 m/s 上限应报错")
	}
	flat, _ = flatten([]Step{{Op: "move", Up: -0.5, Speed: 0.3}})
	if p := makePlan(flat, 0, 0, 0.6, 0, 0, 0, cfg); len(p.Errors) == 0 {
		t.Fatal("降到 0.1 m 低于 0.3 m 下限应报错")
	}
	// 右转 90° 后“前进”应该朝东
	flat, _ = flatten([]Step{{Op: "turn", Deg: 90}, {Op: "move", Fwd: 1, Speed: 0.5}})
	p := makePlan(flat, 0, 0, 0.6, 0, 0, 0, cfg)
	last := p.Points[len(p.Points)-1]
	if math.Abs(last.N) > 1e-9 || math.Abs(last.E-1) > 1e-9 {
		t.Fatalf("右转后前进应朝东，实际 N %.3f E %.3f", last.N, last.E)
	}
	if _, err := flatten([]Step{{Op: "repeat", N: 100, Body: []Step{{Op: "repeat", N: 100, Body: []Step{{Op: "hover"}}}}}}); err == nil {
		t.Fatal("展开 10000 步应拒绝")
	}
}

// 位置模式一直切不过去（仿真没有遥控器）时，1.5 s 后要交替请求 Hold。
// 以前按拍数奇偶交替，0.3 s 正好 6 拍，每次都落在同一边，一直只发位置模式。
func TestEndingAlternatesHold(t *testing.T) {
	c, s := testSession(t, hover())
	c.abort(s, "abort", "测试")
	s.endT = time.Now().Add(-1600 * time.Millisecond)
	st := okState()
	reqs := 0
	for k := 0; k < 6; k++ {
		s.posctlReqT = time.Now().Add(-time.Second) // 让每拍都到了该发请求的时候
		before := s.modeReqN
		tickOnce(c, s, st)
		if s.modeReqN != before {
			reqs++
		}
	}
	if reqs != 6 || s.modeReqN%2 != 0 {
		t.Fatalf("应发 6 次请求、位置/Hold 交替，实际 %d 次，计数 %d", reqs, s.modeReqN)
	}
}

// ---------------- 降落 ----------------

// 简单飞机：高度一阶跟踪设定点（时间常数 0.3 s），不低于地面；测距 = 高度（下限 0.02）。
type landSim struct {
	z, vz  float64
	t      time.Time
	glitch func(alt float64) (float64, bool) // 可替换测距读数
	gOff   float64                           // 真实地面比 EKF 认为的地面高这么多 m
	thr    float64
}

func (p *landSim) step(s *ctlSession) vstate {
	dt := 0.05
	zsp := s.lastCmdZ
	if s.land != nil && s.land.cut {
		zsp = 0.01 // 收油后压在地上
	}
	nz := p.z + (zsp-p.z)*dt/0.3
	if nz > -p.gOff { // NED：z>0 在地面以下
		nz = -p.gOff
	}
	p.vz = (nz - p.z) / dt
	p.z = nz
	p.t = p.t.Add(50 * time.Millisecond)
	st := okState()
	st.posT, st.attT, st.hb = time.Now(), time.Now(), time.Now()
	st.z, st.vz = p.z, p.vz
	alt := -p.z - p.gOff
	d := math.Max(alt, 0.02)
	if p.glitch != nil {
		if g, ok := p.glitch(alt); ok {
			d = g
		}
	}
	st.dist, st.distAge, st.distT = d, 0.01, p.t
	if p.thr == 0 {
		p.thr = 0.45
	}
	if alt < 0.005 { // 贴地后位置环积分慢慢把油门往下拉
		p.thr = math.Max(0.2, p.thr-0.01)
	}
	st.thrSp, st.thrAge = p.thr, 0.02
	if alt < 0.005 {
		st.landed = 2 // PX4 还没判落地（测试我们自己的收油逻辑）
	}
	return st
}

func landRun(t *testing.T, sim *landSim, s *ctlSession, c *Controller, maxTicks int, until func() bool) {
	t.Helper()
	for i := 0; i < maxTicks; i++ {
		st := sim.step(s)
		s.lastPosT, s.lastAttT = st.posT.Add(-50*time.Millisecond), st.attT.Add(-50*time.Millisecond)
		s.lpz, s.lvz = st.z-st.vz*0.05, st.vz
		if tickOnce(c, s, st) || until() {
			return
		}
	}
}

func TestLandNormal(t *testing.T) {
	c, s := testSession(t, []Step{{Op: "hover", Dur: 0.05}, {Op: "land"}})
	sim := &landSim{z: -1, t: time.Now()}
	landRun(t, sim, s, c, 400, func() bool { return s.land != nil && s.land.disarmN > 0 })
	if s.ending {
		t.Fatalf("不该中止：%s", s.endReason)
	}
	if s.land == nil || !s.land.cut || s.land.disarmN == 0 {
		t.Fatalf("应当收油并请求上锁：land=%+v", s.land)
	}
	if s.thrOut > ctlIdleThr+1e-6 {
		t.Fatalf("油门应收到 %.2f，实际 %.2f", ctlIdleThr, s.thrOut)
	}
	if s.land.t > 1/ctlLandV+3 {
		t.Fatalf("1 m 降落用了 %.1f s，太慢", s.land.t)
	}
	// 上锁 → 正常结束
	st := sim.step(s)
	st.armed = false
	tickOnce(c, s, st)
	wantEnd(t, s, "done", "降落完成")
}

func TestLandRangeGlitchNoCut(t *testing.T) {
	c, s := testSession(t, []Step{{Op: "land"}})
	// 0.6 m 以上时测距突然打到下限 0.02（11-26 日志里见过）
	sim := &landSim{z: -1, t: time.Now(), glitch: func(alt float64) (float64, bool) { return 0.02, alt > 0.6 }}
	landRun(t, sim, s, c, 20, func() bool { return -sim.z < 0.65 })
	if s.land == nil || s.land.cut {
		t.Fatalf("测距跳变时不该收油：land=%+v alt=%.2f", s.land, -sim.z)
	}
	if !s.land.warned["rng"] {
		t.Fatalf("应当提示测距突然到底")
	}
}

func TestLandJumpNoAbort(t *testing.T) {
	c, s := testSession(t, []Step{{Op: "land"}})
	sim := &landSim{z: -1, t: time.Now()}
	landRun(t, sim, s, c, 10, func() bool { return false })
	st := sim.step(s)
	st.x = 1.5 // 降落中 EKF 位置跳 1.5 m
	s.lastPosT, s.lastAttT = st.posT.Add(-50*time.Millisecond), st.attT.Add(-50*time.Millisecond)
	s.lpz, s.lvz = st.z-st.vz*0.05, st.vz
	tickOnce(c, s, st)
	if s.ending {
		t.Fatalf("降落中位置跳变不该中止：%s", s.endReason)
	}
	if !s.land.warned["pos"] || s.tN != 1.5 {
		t.Fatalf("应提示并就地继续：warned=%v tN=%.2f", s.land.warned, s.tN)
	}
}

func TestLandTimeoutGivesPX4Land(t *testing.T) {
	c, s := testSession(t, []Step{{Op: "land"}})
	sim := &landSim{z: -1, t: time.Now(), glitch: func(alt float64) (float64, bool) { return 0.5, true }} // 测距坏了一直 0.5
	// 飞机卡在 0.5 m 下不去（例如地面效应 + 估计错）
	for i := 0; i < 1000 && !s.ending; i++ {
		st := sim.step(s)
		sim.z = -0.5
		st.z, st.vz = -0.5, 0
		s.lastPosT, s.lastAttT = st.posT.Add(-50*time.Millisecond), st.attT.Add(-50*time.Millisecond)
		s.lpz, s.lvz = st.z, 0
		tickOnce(c, s, st)
	}
	wantEnd(t, s, "abort", "交给 PX4 降落模式")
}

func TestPlanTakeoffLand(t *testing.T) {
	cfg := defaultCtlConfig()
	chk := func(steps []Step, want string) {
		t.Helper()
		flat, err := flatten(steps)
		if err != nil {
			if want == "" || !strings.Contains(err.Error(), want) {
				t.Fatalf("flatten 报错 %v，想要 %q", err, want)
			}
			return
		}
		p := makePlan(flat, 0, 0, 1, 0, 0, 0, cfg)
		if want == "" {
			if len(p.Errors) > 0 {
				t.Fatalf("不该报错：%v", p.Errors)
			}
			return
		}
		if len(p.Errors) == 0 || !strings.Contains(p.Errors[0].Msg, want) {
			t.Fatalf("想要 %q，实际 %v", want, p.Errors)
		}
	}
	chk([]Step{{Op: "takeoff"}, {Op: "hover", Dur: 2}, {Op: "land"}}, "")
	chk([]Step{{Op: "hover", Dur: 2}, {Op: "takeoff"}}, "只能放在第一步")
	chk([]Step{{Op: "land"}, {Op: "hover", Dur: 2}}, "只能放在最后一步")
	chk([]Step{{Op: "repeat", N: 2, Body: []Step{{Op: "land"}}}}, "不能放在 repeat")
}

func TestLandStuckOnGround(t *testing.T) {
	c, s := testSession(t, []Step{{Op: "land"}})
	// EKF 以为地面在 0.25 m 以下：EKF 高度最低只到 0.25，永远到不了 0.10
	sim := &landSim{z: -1, t: time.Now(), gOff: 0.25}
	landRun(t, sim, s, c, 400, func() bool { return s.land != nil && s.land.cut })
	if s.ending || s.land == nil || !s.land.cut {
		t.Fatalf("贴地压不下去应当收油：ending=%v %s land=%+v", s.ending, s.endReason, s.land)
	}
	if s.land.t > 1/ctlLandV+4 {
		t.Fatalf("用了 %.1f s 才收油，太慢", s.land.t)
	}
}

func TestLandGlitchLowNoCut(t *testing.T) {
	c, s := testSession(t, []Step{{Op: "land"}})
	// 0.35 m 正常下降中测距突然打到 0.02：飞机还在动，不能收油
	sim := &landSim{z: -1, t: time.Now(), glitch: func(alt float64) (float64, bool) { return 0.02, alt < 0.4 && alt > 0.2 }}
	landRun(t, sim, s, c, 400, func() bool { return -sim.z < 0.22 })
	if s.land == nil || s.land.cut {
		t.Fatalf("在 %.2f m 就收油了", -sim.z)
	}
}
