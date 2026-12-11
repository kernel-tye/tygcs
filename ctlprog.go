package main

// 单机控制：积木程序的步骤、展开和预演。
//
// 网页把积木翻译成 []Step 发过来（翻译在 web/ctl.js）。这里只认几种动作，
// 坐标按“程序航向”算：程序开始时机头朝向为“前”，turn 之后“前”跟着转（和小乌龟画图一样）。
// 预演（makePlan）和真正执行（ctl.go）用同一套几何，预演不合格就不让运行。

import (
	"fmt"
	"math"
)

type Step struct {
	ID    string  `json:"id,omitempty"`    // Blockly 积木 id，运行时高亮用
	Op    string  `json:"op"`              // move | vel | hover | turn | repeat | mark | takeoff | land
	Fwd   float64 `json:"fwd,omitempty"`   // move：米；vel：m/s。程序航向坐标：前、右
	Right float64 `json:"right,omitempty"` //
	Up    float64 `json:"up,omitempty"`    // move：米（向上为正）
	Speed float64 `json:"speed,omitempty"` // move 的速度 m/s
	Dur   float64 `json:"dur,omitempty"`   // vel / hover 的秒数
	Deg   float64 `json:"deg,omitempty"`   // turn：正数右转（俯视顺时针）
	N     int     `json:"n,omitempty"`     // repeat 次数
	Body  []Step  `json:"body,omitempty"`  // repeat 里面的积木
	Text  string  `json:"text,omitempty"`  // mark 的文字
}

const maxFlatSteps = 2000

// flatten 把 repeat 展开成一串简单步骤。
func flatten(in []Step) ([]Step, error) {
	var out []Step
	var walk func(ss []Step, depth int) error
	walk = func(ss []Step, depth int) error {
		if depth > 8 {
			return fmt.Errorf("repeat 套得太深（超过 8 层）")
		}
		for _, s := range ss {
			if s.Op == "repeat" {
				if s.N < 0 || s.N > 100 {
					return fmt.Errorf("repeat 次数 %d 超出 0–100", s.N)
				}
				for k := 0; k < s.N; k++ {
					if err := walk(s.Body, depth+1); err != nil {
						return err
					}
				}
				continue
			}
			switch s.Op {
			case "move", "vel", "hover", "turn", "mark":
			case "takeoff", "land":
				if depth > 0 {
					return fmt.Errorf("「%s」不能放在 repeat 里面", map[string]string{"takeoff": "起飞", "land": "降落"}[s.Op])
				}
			default:
				return fmt.Errorf("不认识的动作 %q", s.Op)
			}
			out = append(out, s)
			if len(out) > maxFlatSteps {
				return fmt.Errorf("展开后超过 %d 步，程序太长", maxFlatSteps)
			}
		}
		return nil
	}
	err := walk(in, 0)
	return out, err
}

// 程序航向坐标（前、右）转成北、东。h 是程序航向（弧度，北为 0，顺时针为正）。
func fr2ne(fwd, right, h float64) (float64, float64) {
	return fwd*math.Cos(h) - right*math.Sin(h), fwd*math.Sin(h) + right*math.Cos(h)
}

const (
	ctlAcc     = 0.8  // move 的加减速 m/s²（只用于生成“引导点”，PX4 自己还有加速度限制）
	ctlYawRate = 45.0 // turn 的转速 °/s
)

type PlanPoint struct {
	N   float64 `json:"n"`
	E   float64 `json:"e"`
	Alt float64 `json:"alt"`
}

type PlanErr struct {
	Idx int    `json:"idx"`
	ID  string `json:"id"`
	Msg string `json:"msg"`
}

type Plan struct {
	Points   []PlanPoint `json:"points"` // 起点 + 每步结束时的名义位置
	Duration float64     `json:"duration"`
	Steps    int         `json:"steps"`
	Errors   []PlanErr   `json:"errors"`
}

func stepDuration(s Step, dist float64) float64 {
	switch s.Op {
	case "move":
		if s.Speed <= 0 {
			return 0
		}
		return dist/s.Speed + s.Speed/ctlAcc
	case "vel", "hover":
		return s.Dur
	case "turn":
		return math.Abs(s.Deg) / ctlYawRate
	case "takeoff":
		return 8
	case "land":
		return dist/ctlLandV + 2
	}
	return 0
}

// makePlan：从 (n0,e0,alt0)、航向 h0 出发，按名义路线算一遍，检查速度、盒子、高度。
// 盒子以 (on,oe) 为圆心。vel 步按“速度 × 时间”估位移（实际会少一点，因为有加速过程）。
func makePlan(flat []Step, n0, e0, alt0, h0, on, oe float64, cfg CtlConfig) Plan {
	p := Plan{Points: []PlanPoint{{n0, e0, alt0}}, Steps: len(flat)}
	n, e, alt, h := n0, e0, alt0, h0
	bad := func(i int, s Step, f string, a ...any) {
		p.Errors = append(p.Errors, PlanErr{Idx: i, ID: s.ID, Msg: fmt.Sprintf("第 %d 步：", i+1) + fmt.Sprintf(f, a...)})
	}
	if len(flat) == 0 {
		p.Errors = append(p.Errors, PlanErr{Idx: -1, Msg: "程序是空的：把积木接在 start 下面"})
	}
	for i, s := range flat {
		dist := 0.0
		switch s.Op {
		case "move":
			dn, de := fr2ne(s.Fwd, s.Right, h)
			dist = math.Sqrt(dn*dn + de*de + s.Up*s.Up)
			if dist < 0.01 {
				bad(i, s, "移动距离是 0")
			} else if dist > 20 {
				bad(i, s, "一次移动 %.1f m，超过 20 m", dist)
			}
			if !(s.Speed > 0) || s.Speed > cfg.VMax {
				bad(i, s, "速度 %.2f m/s 不在 0–%.2f m/s（设置里的最大速度）", s.Speed, cfg.VMax)
			}
			n, e, alt = n+dn, e+de, alt+s.Up
		case "vel":
			sp := math.Hypot(s.Fwd, s.Right)
			if sp > cfg.VMax {
				bad(i, s, "速度 %.2f m/s 超过最大速度 %.2f", sp, cfg.VMax)
			}
			if !(s.Dur > 0) || s.Dur > 10 {
				bad(i, s, "持续时间 %.1f s 不在 0–10 s", s.Dur)
			}
			dn, de := fr2ne(s.Fwd, s.Right, h)
			n, e = n+dn*s.Dur, e+de*s.Dur
		case "hover":
			if s.Dur < 0 || s.Dur > 600 {
				bad(i, s, "悬停 %.0f s 不在 0–600 s", s.Dur)
			}
		case "takeoff":
			if i != 0 {
				bad(i, s, "「起飞」只能放在第一步")
			}
		case "land":
			if i != len(flat)-1 {
				bad(i, s, "「降落」只能放在最后一步（真机上地面站不解锁，落地后不能再起飞）")
			}
			dist = math.Max(alt, 0)
			alt = 0
		case "turn":
			if math.Abs(s.Deg) > 360 {
				bad(i, s, "一次转 %.0f°，超过 360°", s.Deg)
			}
			h = wrapPi(h + s.Deg*math.Pi/180)
		}
		p.Duration += stepDuration(s, dist)
		if s.Op == "land" {
			p.Points = append(p.Points, PlanPoint{n, e, 0})
		}
		if s.Op == "move" || s.Op == "vel" {
			p.Points = append(p.Points, PlanPoint{n, e, alt})
			if d := math.Hypot(n-on, e-oe); d > cfg.BoxR {
				bad(i, s, "会飞到离起点 %.1f m，超出安全半径 %.1f m", d, cfg.BoxR)
			}
			if alt > cfg.MaxAlt+1e-6 {
				bad(i, s, "高度 %.2f m 超过上限 %.2f m", alt, cfg.MaxAlt)
			}
			if alt < cfg.MinAlt-1e-6 {
				bad(i, s, "高度 %.2f m 低于下限 %.2f m", alt, cfg.MinAlt)
			}
		}
		if len(p.Errors) > 20 {
			break
		}
	}
	return p
}
