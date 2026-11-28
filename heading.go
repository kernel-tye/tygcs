package main

import (
	"math"
	"time"

	"github.com/bluenviron/gomavlib/v3/pkg/dialects/common"
)

// 三个航向对比（罗盘表用）：
//   EKF：ATTITUDE.yaw，飞控融合后的结果。
//   罗盘：HIGHRES_IMU 的 xmag/ymag/zmag（机体 FRD 系，已校准、已减去 EKF 学到的零偏，见 PX4 HIGHRES_IMU.hpp），
//         用 EKF 的滚转/俯仰做倾斜补偿，再加 EKF2_MAG_DECL 磁偏角。
//   IMU：只用陀螺积分，起点对齐到 EKF。看漂了多少可以判断谁在乱跳。

func wrapPi(a float64) float64 {
	for a > math.Pi {
		a -= 2 * math.Pi
	}
	for a < -math.Pi {
		a += 2 * math.Pi
	}
	return a
}

// 调用方持锁
func (v *Vehicle) onHighresIMU(m *common.MessageHighresImu, now time.Time) {
	if uint32(m.FieldsUpdated)&(7<<6) == 0 {
		return
	}
	mx, my, mz := float64(m.Xmag), float64(m.Ymag), float64(m.Zmag)
	if math.IsNaN(mx) || (mx == 0 && my == 0 && mz == 0) {
		return
	}
	r, p := v.Roll, v.Pitch
	xh := mx*math.Cos(p) + my*math.Sin(r)*math.Sin(p) + mz*math.Cos(r)*math.Sin(p)
	yh := my*math.Cos(r) - mz*math.Sin(r)
	decl := 0.0
	if pp, ok := v.params["EKF2_MAG_DECL"]; ok {
		decl = pp.Value * math.Pi / 180
	}
	v.MagHdg = wrapPi(math.Atan2(-yh, xh) + decl)
	v.MagField = math.Sqrt(mx*mx + my*my + mz*mz)
	v.magT = now
	v.cntMag++
}

// 调用方持锁；在 ATTITUDE 更新姿态之后调用。机体角速度换成欧拉偏航角速度再积分。
func (v *Vehicle) integrateImuYaw(bootMs uint32) {
	if !v.imuYawInit {
		v.ImuYaw, v.imuYawInit, v.imuLastMs = v.Yaw, true, bootMs
		return
	}
	last := v.imuLastMs
	v.imuLastMs = bootMs
	if bootMs <= last {
		return
	}
	dt := float64(bootMs-last) / 1000
	if dt > 0.5 { // 断流或飞控重启：重新对齐
		v.ImuYaw = v.Yaw
		return
	}
	cp := math.Cos(v.Pitch)
	if math.Abs(cp) < 0.1 {
		return
	}
	yawRate := (v.PitchRate*math.Sin(v.Roll) + v.YawRate*math.Cos(v.Roll)) / cp
	v.ImuYaw = wrapPi(v.ImuYaw + yawRate*dt)
}
