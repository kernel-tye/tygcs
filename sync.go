package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 自动上传：后台每分钟试一次 T5820，连得上就把 tygcs_data 里没传过的文件传上去。
// 传什么：tlogs/*.tlog（录完的遥测日志）、param_backups/*.json、param_changes.log。
// 正在录的 .tlog.part 不传。传过的记在 tygcs_data/uploaded.json（文件名 → 大小:修改时间），改过的会重传。
// 地址按顺序试（-sync 参数，或编译时注入的 defaultSync，见 token.go）。

var syncServers []string

type SyncState struct {
	mu        sync.Mutex
	Enabled   bool      `json:"enabled"`
	Server    string    `json:"server"`  // 当前连上的地址，空 = 连不上
	LastOK    time.Time `json:"lastOk"`  // 最近一次连通
	LastTry   time.Time `json:"lastTry"` // 最近一次尝试
	Pending   int       `json:"pending"` // 还没传的文件数
	Uploading string    `json:"uploading"`
	Done      int       `json:"done"` // 本次运行传成功的文件数
	LastErr   string    `json:"lastErr"`
	kick      chan struct{}
}

var syncSt = &SyncState{kick: make(chan struct{}, 1)}

func (s *SyncState) Snapshot() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]any{"enabled": s.Enabled, "server": s.Server, "lastOk": age(s.LastOK), "lastTry": age(s.LastTry),
		"pending": s.Pending, "uploading": s.Uploading, "done": s.Done, "lastErr": s.LastErr}
}

func syncClientName() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		h = "unknown"
	}
	return strings.Trim(unsafeName.ReplaceAllString(h, "_"), "_")
}

func syncCandidates() []string {
	var out []string
	add := func(dir, pat string) {
		ms, _ := filepath.Glob(filepath.Join(dataDir(), dir, pat))
		out = append(out, ms...)
	}
	add("tlogs", "*.tlog")
	add("param_backups", "*.json")
	add("runs", "*/run.json") // 单机控制的实验记录（录完才改名，所以不会传半截）
	add("runs", "*/samples.csv")
	add("programs", "*.json")
	add("", "param_changes.log")
	return out
}

func loadUploaded() map[string]string {
	m := map[string]string{}
	b, err := os.ReadFile(filepath.Join(dataDir(), "uploaded.json"))
	if err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func saveUploaded(m map[string]string) {
	b, _ := json.MarshalIndent(m, "", " ")
	tmp := filepath.Join(dataDir(), "uploaded.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, filepath.Join(dataDir(), "uploaded.json"))
	}
}

func fileKey(p string) (string, bool) {
	st, err := os.Stat(p)
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("%d:%d", st.Size(), st.ModTime().Unix()), true
}

var syncHTTP = &http.Client{Timeout: 10 * time.Minute}

func pingServer(base string) bool {
	c := &http.Client{Timeout: 3 * time.Second}
	r, err := c.Get(base + "/api/ping")
	if err != nil {
		return false
	}
	r.Body.Close()
	return r.StatusCode == 200
}

// 整个文件 gzip 压缩后流式上传，服务端解压存原文件。
func uploadFile(base, rel, full string) error {
	f, err := os.Open(full)
	if err != nil {
		return err
	}
	defer f.Close()
	pr, pw := io.Pipe()
	go func() {
		gz := gzip.NewWriter(pw)
		_, err := io.Copy(gz, f)
		if err == nil {
			err = gz.Close()
		}
		pw.CloseWithError(err)
	}()
	q := url.Values{"client": {syncClientName()}, "path": {filepath.ToSlash(rel)}}
	req, _ := http.NewRequest("POST", base+"/api/upload?"+q.Encode(), pr)
	req.Header.Set("X-Token", uploadToken)
	req.Header.Set("Content-Encoding", "gzip")
	r, err := syncHTTP.Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 300))
		return fmt.Errorf("服务器 %d: %s", r.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func syncOnce() {
	s := syncSt
	s.mu.Lock()
	s.LastTry = time.Now()
	s.mu.Unlock()

	server := ""
	for _, b := range syncServers {
		if pingServer(b) {
			server = b
			break
		}
	}
	uploaded := loadUploaded()
	var todo []string
	for _, full := range syncCandidates() {
		rel, _ := filepath.Rel(dataDir(), full)
		if k, ok := fileKey(full); ok && uploaded[filepath.ToSlash(rel)] != k {
			todo = append(todo, full)
		}
	}
	s.mu.Lock()
	s.Server, s.Pending = server, len(todo)
	if server != "" {
		s.LastOK = time.Now()
	}
	s.mu.Unlock()
	if server == "" {
		return
	}
	for i, full := range todo {
		rel, _ := filepath.Rel(dataDir(), full)
		key := filepath.ToSlash(rel)
		k, _ := fileKey(full)
		s.mu.Lock()
		s.Uploading = key
		s.mu.Unlock()
		err := uploadFile(server, rel, full)
		s.mu.Lock()
		s.Uploading = ""
		if err != nil {
			s.LastErr = time.Now().Format("15:04:05") + " " + key + ": " + err.Error()
			s.mu.Unlock()
			return // 下一轮再试
		}
		s.Done++
		s.Pending = len(todo) - i - 1
		s.LastOK = time.Now()
		s.mu.Unlock()
		uploaded[key] = k
		saveUploaded(uploaded)
	}
}

func startSync(enabled bool) {
	syncSt.mu.Lock()
	syncSt.Enabled = enabled
	syncSt.mu.Unlock()
	if !enabled {
		return
	}
	go func() {
		time.Sleep(5 * time.Second)
		for {
			syncOnce()
			select {
			case <-time.After(time.Minute):
			case <-syncSt.kick:
			}
		}
	}()
}

// KickSync 让后台马上再试一次（例如刚录完一个 tlog）。
func KickSync() {
	select {
	case syncSt.kick <- struct{}{}:
	default:
	}
}
