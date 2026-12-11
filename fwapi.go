package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func registerFwAPI(mux *http.ServeMux, m *Manager) {
	vehOf := func(w http.ResponseWriter, r *http.Request) *Vehicle {
		n, _ := strconv.Atoi(r.URL.Query().Get("sys"))
		v := m.Vehicle(uint8(n))
		if v == nil {
			errJSON(w, 404, fmt.Errorf("没有选中飞机（sysid=%d）", n))
		}
		return v
	}
	// 内置固件、上传的固件
	mux.HandleFunc("GET /api/fw/images", func(w http.ResponseWriter, r *http.Request) {
		res := map[string]any{}
		if f := builtinFw(); f != nil {
			res["builtin"] = f.Info()
		}
		fwUpMu.Lock()
		if fwUp != nil {
			res["upload"] = fwUp.Info()
		}
		fwUpMu.Unlock()
		if ref, err := loadRefParams(); err == nil {
			res["ref"] = map[string]any{"time": ref.Time, "sys": ref.Sysid, "count": len(ref.Params), "note": ref.Note}
		}
		writeJSON(w, 200, res)
	})
	mux.HandleFunc("POST /api/fw/upload", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		if err != nil {
			errJSON(w, 400, err)
			return
		}
		f, err := parsePx4(r.URL.Query().Get("name"), b)
		if err != nil {
			errJSON(w, 400, err)
			return
		}
		fwUpMu.Lock()
		fwUp = f
		fwUpMu.Unlock()
		writeJSON(w, 200, f.Info())
	})
	// 飞控上正在跑的固件
	mux.HandleFunc("GET /api/fw/version", func(w http.ResponseWriter, r *http.Request) {
		if v := vehOf(w, r); v != nil {
			writeJSON(w, 200, v.FwVersion())
		}
	})
	mux.HandleFunc("POST /api/fw/flash", func(w http.ResponseWriter, r *http.Request) {
		var req FlashReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			errJSON(w, 400, err)
			return
		}
		if err := m.StartFlash(req); err != nil {
			errJSON(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /api/fw/flash", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, fwJob.Snapshot())
	})

	// 参数：备份、列表、下载、和参考参数比对、同步
	mux.HandleFunc("POST /api/fw/backup", func(w http.ResponseWriter, r *http.Request) {
		v := vehOf(w, r)
		if v == nil {
			return
		}
		v.FetchParams() // 先从飞控重新读一遍，保证是最新的
		v.mu.Lock()
		got, total := len(v.paramByIndex), v.paramCount
		v.mu.Unlock()
		if total == 0 || got < total {
			errJSON(w, 500, fmt.Errorf("参数没读全（%d/%d），没有存档。数传丢包时请换 USB 再试", got, total))
			return
		}
		fn, err := v.SaveSnapshot()
		if err != nil {
			errJSON(w, 500, err)
			return
		}
		KickSync()
		writeJSON(w, 200, map[string]any{"file": filepath.Base(fn), "count": got})
	})
	mux.HandleFunc("GET /api/fw/backups", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("sys"))
		writeJSON(w, 200, listParamBackups(n))
	})
	mux.HandleFunc("GET /api/fw/backups/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if strings.ContainsAny(name, `/\`) || !strings.HasSuffix(name, ".json") {
			errJSON(w, 400, fmt.Errorf("文件名不对"))
			return
		}
		b, err := os.ReadFile(filepath.Join(dataDir(), "param_backups", name))
		if err != nil {
			errJSON(w, 404, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /api/fw/refdiff", func(w http.ResponseWriter, r *http.Request) {
		v := vehOf(w, r)
		if v == nil {
			return
		}
		d, err := v.DiffRef()
		if err != nil {
			errJSON(w, 400, err)
			return
		}
		writeJSON(w, 200, d)
	})
	mux.HandleFunc("POST /api/fw/sync", func(w http.ResponseWriter, r *http.Request) {
		v := vehOf(w, r)
		if v == nil {
			return
		}
		var req struct {
			Names []string `json:"names"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			errJSON(w, 400, err)
			return
		}
		if err := v.StartSync(req.Names); err != nil {
			errJSON(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/update/restart", func(w http.ResponseWriter, r *http.Request) {
		if err := restartForUpdate(); err != nil {
			errJSON(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/update/check", func(w http.ResponseWriter, r *http.Request) {
		if !updEnabled() {
			errJSON(w, 400, fmt.Errorf("这个版本没有开自动更新（开发版，或没配置服务器）"))
			return
		}
		ok, err := checkAndApply(5 * time.Second)
		updSt.mu.Lock()
		updSt.Checked, updSt.Err = time.Now().Format("15:04:05"), ""
		if err != nil {
			updSt.Err = err.Error()
		}
		updSt.mu.Unlock()
		if err != nil {
			errJSON(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ready": ok})
	})
	mux.HandleFunc("GET /api/fw/sync", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, syncJob.Snapshot())
	})
}
