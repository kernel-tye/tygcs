package main

import (
	"math"
	"time"

	"github.com/bluenviron/gomavlib/v3/pkg/dialects/common"
)

// 光流轨迹：只用光流 + 测距 + 航向自己积分出来的水平位置，和 EKF 的位置（红线）对比用。
//
// 公式照抄 PX4 1.17 EKF（EKF2.cpp 2370 行、optical_flow_control.cpp 115–124 行）：
//   flow_rate = -pixel_flow / dt，gyro_rate = -delta_angle / dt
//   comp      = flow_rate - gyro_rate = (delta_angle - pixel_flow) / dt
//   v_body_x  = -comp_y * range，v_body_y = comp_x * range
// 再按 EKF 航向转到北/东。没有考虑倾角，也没有陀螺零偏修正，所以只能看个大概。
// OPTICAL_FLOW_RAD 每条只覆盖约 20 ms 的积分时间，而消息约 10 Hz，
// 所以这里是“采样速度 × 消息间隔”，不是把光流原始量直接相加。

const flowMinRange = 0.05 // m，MTF-02P 贴地读 0.02，低于此视为在地上，不积分

func (v *Vehicle) onFlowRad(m *common.MessageOpticalFlowRad, now time.Time) {
	v.FlowQ = int(m.Quality)
	v.flowT = now

	t := m.TimeUsec
	last := v.flowLastUs
	v.flowLastUs = t
	v.FlowVN, v.FlowVE, v.FlowValid = 0, 0, false

	dtInt := float64(m.IntegrationTimeUs) / 1e6
	rng := float64(m.Distance)
	if rng < 0 {
		rng = v.DistM
	}
	if dtInt <= 0 || m.Quality == 0 || rng < flowMinRange {
		return
	}
	compX := (float64(m.IntegratedXgyro) - float64(m.IntegratedX)) / dtInt
	compY := (float64(m.IntegratedYgyro) - float64(m.IntegratedY)) / dtInt
	vbx := -compY * rng
	vby := compX * rng
	c, s := math.Cos(v.Yaw), math.Sin(v.Yaw)
	vn := c*vbx - s*vby
	ve := s*vbx + c*vby
	if math.IsNaN(vn) || math.IsNaN(ve) {
		return
	}
	v.FlowVN, v.FlowVE, v.FlowValid = vn, ve, true

	if last == 0 || t <= last {
		return
	}
	dt := float64(t-last) / 1e6
	if dt > 0.5 { // 断流太久就不补，免得一下跳很远
		return
	}
	v.FlowX += vn * dt
	v.FlowY += ve * dt
}

// resetTrackLocked 把光流轨迹的起点对到 EKF 当前位置，并让网页清掉旧轨迹。调用方持锁。
func (v *Vehicle) resetTrackLocked() {
	v.FlowX, v.FlowY = v.X, v.Y
	v.ImuYaw = v.Yaw
	v.TrackEpoch++
}

func (v *Vehicle) ResetTrack() {
	v.mu.Lock()
	v.resetTrackLocked()
	v.mu.Unlock()
}

// ensureStreams：数传口是 Normal 模式，默认不发 OPTICAL_FLOW_RAD，LOCAL_POSITION_NED 也很慢。
// 连接几秒后如果频率不够，就请求飞控按 10 Hz 发。这只改数据流频率，重启飞控后失效，不是控制指令。
func (v *Vehicle) ensureStreams() {
	v.mu.Lock()
	v.cntFlow, v.cntPos, v.cntMag = 0, 0, 0
	v.mu.Unlock()
	time.Sleep(4 * time.Second)
	v.mu.Lock()
	nf, np, nm := v.cntFlow, v.cntPos, v.cntMag
	v.mu.Unlock()
	req := func(id uint32, name string) {
		err := v.send(&common.MessageCommandLong{TargetSystem: v.Sys, TargetComponent: 1,
			Command: common.MAV_CMD_SET_MESSAGE_INTERVAL, Param1: float32(id), Param2: 100000})
		if err == nil {
			v.addText(6, "已请求飞控以 10 Hz 发送 "+name+"（重启后失效）")
		}
	}
	if nf < 20 { // 4 秒内少于 5 Hz
		req(106, "OPTICAL_FLOW_RAD")
	}
	if np < 20 {
		req(32, "LOCAL_POSITION_NED")
	}
	if nm < 20 { // 罗盘表要用磁力计原始值
		req(105, "HIGHRES_IMU")
	}
}
