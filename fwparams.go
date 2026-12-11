package main

// 「固件」页的参数部分：备份，以及把作者飞机的参数（编译时放进 fw/ref_params.json）同步到别的飞机上。
// 电机相关、每台机器自己的校准和身份参数不同步（默认列出来但不能勾）。

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type refParams struct {
	Sysid  int    `json:"sysid"`
	Time   string `json:"time"`
	Note   string `json:"note"`
	Params map[string]struct {
		Value float64
		Type  int
	} `json:"params"`
}

func loadRefParams() (*refParams, error) {
	b, err := fwFS.ReadFile("fw/ref_params.json")
	if err != nil {
		return nil, fmt.Errorf("这个版本的地面站没有内置参考参数")
	}
	var r refParams
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("参考参数文件坏了: %v", err)
	}
	return &r, nil
}

var (
	reRCcal = regexp.MustCompile(`^RC\d+_(MIN|MAX|TRIM|REV|DZ)$`)
)

// 不同步的参数和原因。分类：motor 电机/电调；cal 本机校准；id 身份和统计。
func syncExclude(n string) (cat, why string) {
	pre := func(ps ...string) bool {
		for _, p := range ps {
			if strings.HasPrefix(n, p) {
				return true
			}
		}
		return false
	}
	switch {
	case pre("CA_"):
		return "motor", "电机位置、转向（执行器几何）"
	case pre("PWM_", "DSHOT_", "MOT_", "ESC", "UAVCAN_EC"):
		return "motor", "电机输出、电调协议"
	case n == "THR_MDL_FAC" || n == "MPC_THR_HOVER":
		return "motor", "和电机/重量有关的油门曲线、悬停油门"
	case pre("CAL_", "TC_"):
		return "cal", "本机传感器校准"
	case n == "SENS_BOARD_X_OFF" || n == "SENS_BOARD_Y_OFF" || n == "SENS_BOARD_Z_OFF":
		return "cal", "本机水平校准"
	case n == "SENS_DPRES_OFF" || pre("BAT1_V_DIV", "BAT1_A_PER_V", "BAT2_V_DIV", "BAT2_A_PER_V", "BAT_V_OFFS"):
		return "cal", "本机电压/电流计校准"
	case reRCcal.MatchString(n):
		return "cal", "遥控器通道校准"
	case n == "MAV_SYS_ID" || n == "MAV_COMP_ID":
		return "id", "飞机编号（多机时每架要不同）"
	case pre("LND_FLIGHT_T_") || n == "COM_FLIGHT_UUID" || n == "SYS_RESTART_TYPE" || n == "SYS_AUTOCONFIG" || n == "SYS_PARAM_VER":
		return "id", "飞行统计、系统内部"
	}
	return "", ""
}

type ParamDiff struct {
	Name   string  `json:"name"`
	Ref    float64 `json:"ref"`
	Cur    float64 `json:"cur"`
	HasCur bool    `json:"hasCur"`
	Cat    string  `json:"cat"` // "" 可同步；motor/cal/id 不同步；missing 飞控没有
	Why    string  `json:"why"`
}

func sameVal(a, b float64) bool {
	return math.Abs(a-b) <= 1e-6*math.Max(1, math.Max(math.Abs(a), math.Abs(b)))
}

// DiffRef：只返回值不同的参数（以及飞控上没有的）。
func (v *Vehicle) DiffRef() (map[string]any, error) {
	ref, err := loadRefParams()
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	got, total := len(v.paramByIndex), v.paramCount
	cur := map[string]float64{}
	for k, p := range v.params {
		cur[k] = p.Value
	}
	v.mu.Unlock()
	if total == 0 || got < total {
		return nil, fmt.Errorf("飞控参数还没读全（%d/%d），等一下或者到“全部参数”页重新读取", got, total)
	}
	var out []ParamDiff
	same := 0
	for n, rp := range ref.Params {
		c, ok := cur[n]
		if ok && sameVal(c, rp.Value) {
			same++
			continue
		}
		d := ParamDiff{Name: n, Ref: rp.Value, Cur: c, HasCur: ok}
		d.Cat, d.Why = syncExclude(n)
		if !ok {
			d.Cat, d.Why = "missing", "飞控上没有这个参数（固件版本不同，或功能没编进去）"
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Cat == "") != (out[j].Cat == "") {
			return out[i].Cat == ""
		}
		return out[i].Name < out[j].Name
	})
	return map[string]any{"refTime": ref.Time, "refSys": ref.Sysid, "refNote": ref.Note, "refCount": len(ref.Params),
		"same": same, "diff": out}, nil
}

// ---------------- 批量同步 ----------------

type SyncJob struct {
	mu      sync.Mutex
	Running bool        `json:"running"`
	Done    int         `json:"done"`
	Total   int         `json:"total"`
	Backup  string      `json:"backup"`
	Results []SetResult `json:"results"`
	Err     string      `json:"err"`
	Fin     bool        `json:"fin"`
}

var syncJob SyncJob

func (j *SyncJob) Snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	return map[string]any{"running": j.Running, "done": j.Done, "total": j.Total, "backup": j.Backup,
		"results": append([]SetResult(nil), j.Results...), "err": j.Err, "fin": j.Fin}
}

func (v *Vehicle) StartSync(names []string) error {
	ref, err := loadRefParams()
	if err != nil {
		return err
	}
	if v.Armed() {
		return fmt.Errorf("飞机已解锁，拒绝改参数")
	}
	var todo []string
	for _, n := range names {
		if _, ok := ref.Params[n]; !ok {
			return fmt.Errorf("参考参数里没有 %s", n)
		}
		if c, _ := syncExclude(n); c != "" {
			return fmt.Errorf("%s 属于不同步的参数", n)
		}
		todo = append(todo, n)
	}
	if len(todo) == 0 {
		return fmt.Errorf("没有选中要同步的参数")
	}
	syncJob.mu.Lock()
	if syncJob.Running {
		syncJob.mu.Unlock()
		return fmt.Errorf("正在同步")
	}
	syncJob.Running, syncJob.Fin, syncJob.Done, syncJob.Total, syncJob.Results, syncJob.Err, syncJob.Backup = true, false, 0, len(todo), nil, "", ""
	syncJob.mu.Unlock()
	go func() {
		defer func() {
			syncJob.mu.Lock()
			syncJob.Running, syncJob.Fin = false, true
			syncJob.mu.Unlock()
		}()
		fn, err := v.SaveSnapshot()
		if err != nil {
			syncJob.mu.Lock()
			syncJob.Err = "同步前存档失败，没有改任何参数：" + err.Error()
			syncJob.mu.Unlock()
			return
		}
		syncJob.mu.Lock()
		syncJob.Backup = fn
		syncJob.mu.Unlock()
		v.addText(6, fmt.Sprintf("[参数同步] 开始，共 %d 项，改前存档 %s", len(todo), filepath.Base(fn)))
		for _, n := range todo {
			if v.Armed() {
				syncJob.mu.Lock()
				syncJob.Err = "飞机被解锁，停止同步"
				syncJob.mu.Unlock()
				return
			}
			r, err := v.setParam(n, ref.Params[n].Value, false)
			if err != nil {
				r.Name, r.Want, r.Msg = n, ref.Params[n].Value, err.Error()
			}
			syncJob.mu.Lock()
			syncJob.Results = append(syncJob.Results, r)
			syncJob.Done++
			syncJob.mu.Unlock()
		}
		ok := 0
		for _, r := range syncJob.Results {
			if r.OK {
				ok++
			}
		}
		v.addText(6, fmt.Sprintf("[参数同步] 完成 %d/%d 项读回一致", ok, len(todo)))
	}()
	return nil
}

// ---------------- 备份 ----------------

type BackupFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Time string `json:"time"`
}

func listParamBackups(sys int) []BackupFile {
	var out []BackupFile
	ms, _ := filepath.Glob(filepath.Join(dataDir(), "param_backups", fmt.Sprintf("sys%d_all_*.json", sys)))
	for _, p := range ms {
		if st, err := os.Stat(p); err == nil {
			out = append(out, BackupFile{Name: filepath.Base(p), Size: st.Size(), Time: st.ModTime().Format("2006-01-02 15:04:05")})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out
}

// 飞控上正在跑的固件：用 nsh 的 ver all 读编译时间、git、UID。
func (v *Vehicle) FwVersion() map[string]any {
	out, err := v.Shell("ver all", 2500*time.Millisecond)
	res := map[string]any{"raw": out}
	if err != nil {
		res["err"] = err.Error()
		return res
	}
	for _, ln := range strings.Split(out, "\n") {
		ln = strings.TrimSpace(ln)
		if k, val, ok := strings.Cut(ln, ":"); ok {
			val = strings.TrimSpace(val)
			switch strings.TrimSpace(k) {
			case "HW arch":
				res["hw"] = val
			case "Build datetime":
				res["build"] = val
				if t, err := time.Parse("Jan 2 2006 15:04:05", strings.Join(strings.Fields(val), " ")); err == nil {
					res["build_unix"] = t.Unix()
				}
			case "PX4 git-hash", "FW git-hash":
				res["git"] = val
			case "PX4GUID", "UID":
				res["uid"] = val
			case "PX4 version", "FW version":
				res["ver"] = val
			case "Build variant":
				res["variant"] = val
			}
		}
	}
	return res
}
