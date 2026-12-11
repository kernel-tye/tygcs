package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.bug.st/serial"
	"go.bug.st/serial/enumerator"
)

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(safe(v))
}

func errJSON(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

type PortInfo struct {
	Name    string `json:"name"`
	Product string `json:"product"`
	VID     string `json:"vid"`
	PID     string `json:"pid"`
	Hint    string `json:"hint"` // 根据 VID/PID 猜的设备
	Baud    int    `json:"baud"` // 建议波特率
	V1      bool   `json:"v1"`   // 建议用 MAVLink1
}

func listPorts() []PortInfo {
	var out []PortInfo
	seen := map[string]bool{}
	if ds, err := enumerator.GetDetailedPortsList(); err == nil {
		for _, d := range ds {
			p := PortInfo{Name: d.Name, Product: d.Product, VID: strings.ToLower(d.VID), PID: strings.ToLower(d.PID), Baud: 115200}
			switch {
			case p.VID == "1b8c": // MicoAir 飞控 USB
				p.Hint = "飞控 USB"
			case p.VID == "10c4" && p.PID == "ea60": // CP210x，微空数传地面端
				p.Hint = "数传 (CP210x)"
				p.Baud = 921600
				p.V1 = true
			case p.VID == "26ac" || p.VID == "3162":
				p.Hint = "PX4 飞控 USB"
			}
			out = append(out, p)
			seen[d.Name] = true
		}
	}
	if names, err := serial.GetPortsList(); err == nil {
		for _, n := range names {
			if !seen[n] {
				out = append(out, PortInfo{Name: n, Baud: 115200})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func registerAPI(mux *http.ServeMux, m *Manager) {
	mux.HandleFunc("GET /api/ports", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, listPorts())
	})
	mux.HandleFunc("POST /api/links", func(w http.ResponseWriter, r *http.Request) {
		var req LinkReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			errJSON(w, 400, err)
			return
		}
		l, err := m.AddLink(req)
		if err != nil {
			errJSON(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]any{"id": l.ID, "desc": l.Desc})
	})
	mux.HandleFunc("DELETE /api/links/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(r.PathValue("id"))
		m.RemoveLink(id)
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	// 实时数据：SSE，每 50 ms 推一帧（所有飞机）
	mux.HandleFunc("GET /api/stream", func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flush", 500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		streamClients.Add(1)
		streamEver.Store(true)
		defer streamClients.Add(-1)
		tk := time.NewTicker(50 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-tk.C:
				b, err := json.Marshal(safe(m.Snapshot()))
				if err != nil {
					continue
				}
				fmt.Fprintf(w, "data: %s\n\n", b)
				fl.Flush()
			}
		}
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, m.Snapshot())
	})

	mux.HandleFunc("GET /api/inspector", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, insp.List(r.URL.Query().Get("detail")))
	})

	veh := func(w http.ResponseWriter, r *http.Request) *Vehicle {
		n, err := strconv.Atoi(r.PathValue("sys"))
		if err != nil {
			errJSON(w, 400, err)
			return nil
		}
		v := m.Vehicle(uint8(n))
		if v == nil {
			errJSON(w, 404, fmt.Errorf("没有 sysid=%d 的飞机", n))
		}
		return v
	}
	mux.HandleFunc("GET /api/v/{sys}/params", func(w http.ResponseWriter, r *http.Request) {
		if v := veh(w, r); v != nil {
			writeJSON(w, 200, v.ParamList())
		}
	})
	mux.HandleFunc("POST /api/v/{sys}/params/refresh", func(w http.ResponseWriter, r *http.Request) {
		if v := veh(w, r); v != nil {
			go v.FetchParams()
			writeJSON(w, 200, map[string]any{"ok": true})
		}
	})
	mux.HandleFunc("POST /api/v/{sys}/params/snapshot", func(w http.ResponseWriter, r *http.Request) {
		if v := veh(w, r); v != nil {
			fn, err := v.SaveSnapshot()
			if err != nil {
				errJSON(w, 500, err)
				return
			}
			writeJSON(w, 200, map[string]any{"file": fn})
		}
	})
	mux.HandleFunc("POST /api/v/{sys}/param", func(w http.ResponseWriter, r *http.Request) {
		v := veh(w, r)
		if v == nil {
			return
		}
		var req struct {
			Name  string  `json:"name"`
			Value float64 `json:"value"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			errJSON(w, 400, err)
			return
		}
		res, err := v.SetParam(req.Name, req.Value)
		if err != nil {
			errJSON(w, 400, err)
			return
		}
		writeJSON(w, 200, res)
	})
	mux.HandleFunc("POST /api/v/{sys}/shell", func(w http.ResponseWriter, r *http.Request) {
		v := veh(w, r)
		if v == nil {
			return
		}
		var req struct {
			Cmd  string  `json:"cmd"`
			Wait float64 `json:"wait"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Wait <= 0 || req.Wait > 20 {
			req.Wait = 2
		}
		out, err := v.Shell(req.Cmd, time.Duration(req.Wait*float64(time.Second)))
		if err != nil {
			errJSON(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]any{"out": out})
	})
	mux.HandleFunc("POST /api/v/{sys}/reboot", func(w http.ResponseWriter, r *http.Request) {
		if v := veh(w, r); v != nil {
			if err := v.Reboot(); err != nil {
				errJSON(w, 400, err)
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true})
		}
	})

	mux.HandleFunc("POST /api/v/{sys}/track/reset", func(w http.ResponseWriter, r *http.Request) {
		if v := veh(w, r); v != nil {
			v.ResetTrack()
			writeJSON(w, 200, map[string]any{"ok": true})
		}
	})

	registerFleetAPI(mux, m)
	registerCtlAPI(mux, m)
	registerFwAPI(mux, m)
}
