package main

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gomavlib/v3/pkg/message"
)

// Inspector 记录每种原始 MAVLink 消息的最新内容和频率（所有系统、所有组件）。
type inspEntry struct {
	Sys   uint8
	Comp  uint8
	ID    uint32
	Name  string
	Count uint64
	Rate  float64
	Last  message.Message
	lastT time.Time
	winN  int
	winT  time.Time
}

type Inspector struct {
	mu sync.Mutex
	m  map[string]*inspEntry
}

var insp = &Inspector{m: map[string]*inspEntry{}}

func msgName(msg message.Message) string {
	t := reflect.TypeOf(msg)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	n := strings.TrimPrefix(t.Name(), "Message")
	// 驼峰转大写下划线：AttitudeQuaternion -> ATTITUDE_QUATERNION
	var b strings.Builder
	for i, r := range n {
		if i > 0 && r >= 'A' && r <= 'Z' {
			prev := rune(n[i-1])
			if prev >= 'a' && prev <= 'z' || prev >= '0' && prev <= '9' {
				b.WriteByte('_')
			}
		}
		b.WriteRune(r)
	}
	return strings.ToUpper(b.String())
}

func (in *Inspector) Add(sys, comp uint8, msg message.Message) {
	now := time.Now()
	key := fmt.Sprintf("%d/%d/%d", sys, comp, msg.GetID())
	in.mu.Lock()
	defer in.mu.Unlock()
	e := in.m[key]
	if e == nil {
		e = &inspEntry{Sys: sys, Comp: comp, ID: msg.GetID(), Name: msgName(msg), winT: now}
		in.m[key] = e
	}
	e.Count++
	e.Last = msg
	e.lastT = now
	e.winN++
	if dt := now.Sub(e.winT).Seconds(); dt >= 1 {
		e.Rate = float64(e.winN) / dt
		e.winN = 0
		e.winT = now
	}
}

// List 返回列表；detail 给出时附带该消息的全部字段。
func (in *Inspector) List(detail string) []map[string]any {
	in.mu.Lock()
	defer in.mu.Unlock()
	out := make([]map[string]any, 0, len(in.m))
	for k, e := range in.m {
		rate := e.Rate
		if time.Since(e.lastT) > 3*time.Second {
			rate = 0
		}
		row := map[string]any{"key": k, "sys": e.Sys, "comp": e.Comp, "id": e.ID, "name": e.Name,
			"count": e.Count, "rate": rate, "age": age(e.lastT)}
		if detail == "*" || detail == k {
			row["fields"] = e.Last
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a["sys"].(uint8) != b["sys"].(uint8) {
			return a["sys"].(uint8) < b["sys"].(uint8)
		}
		if a["comp"].(uint8) != b["comp"].(uint8) {
			return a["comp"].(uint8) < b["comp"].(uint8)
		}
		return a["name"].(string) < b["name"].(string)
	})
	return out
}
