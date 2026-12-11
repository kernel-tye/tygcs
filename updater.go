package main

// 自动更新：从 T5820（和日志上传同一组地址）检查新版。
//
// 什么时候算“有新版”：服务端对应系统的文件 SHA-256 和本机程序不同，而且它的修改时间比本程序的编译时间晚
// （不看时间会反复“更新成自己”或退回旧版）。下载后核对 SHA-256 和 ed25519 签名（公钥编进程序，私钥只在作者电脑上），
// 都对才替换：当前程序改名 .old（Windows 允许给正在运行的 exe 改名），新文件改成原名。
//
// 启动时：还没打开窗口、没连飞机，查到就直接换新版并重启（最多等几秒，连不上服务器就跳过）。
// 运行中：每 10 分钟查一次，下载好只在灯板上提示，点了才重启；飞机解锁、单机控制在跑、正在刷固件或同步参数时拒绝重启。
// 没有注入编译时间或公钥的开发版不自动更新。

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	buildTime    string // 编译时注入：unix 秒
	updatePubKey string // 编译时注入：base64 ed25519 公钥
)

// 程序文件路径，启动时记一次。不能每次现查 os.Executable：Linux 上程序被改名后，它返回改名后的 .old，
// 2026-12-11 本机测试时因此“重启”成旧版、旧版又去更新，无限循环。
var exePath = func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	return exe
}()

// 因为更新而重启的进程带这个环境变量，本次启动不再检查更新（双保险，防止循环）。
const updEnvFlag = "TYGCS_JUST_UPDATED"

type UpdState struct {
	mu      sync.Mutex
	Enabled bool   `json:"enabled"`
	Ready   bool   `json:"ready"`   // 新版已经换到磁盘上，重启就生效
	NewTime string `json:"newTime"` // 新版的发布时间
	Err     string `json:"err"`
	Checked string `json:"checked"`
	Busy    bool   `json:"busy"`
}

var updSt UpdState

func (u *UpdState) Snapshot() map[string]any {
	u.mu.Lock()
	defer u.mu.Unlock()
	bt := ""
	if n, err := strconv.ParseInt(buildTime, 10, 64); err == nil {
		bt = time.Unix(n, 0).Format("2006-01-02 15:04")
	}
	return map[string]any{"enabled": u.Enabled, "ready": u.Ready, "newTime": u.NewTime, "err": u.Err, "checked": u.Checked, "build": bt}
}

func updDistName() string {
	switch runtime.GOOS {
	case "windows":
		return "甜源创新地面站.exe"
	case "linux":
		return "tygcs-linux"
	}
	return ""
}

func updEnabled() bool {
	_, err := strconv.ParseInt(buildTime, 10, 64)
	return err == nil && updatePubKey != "" && updDistName() != "" && len(syncServers) > 0
}

type verEntry struct {
	Name string `json:"name"`
	Sha  string `json:"sha"`
	Size int64  `json:"size"`
	Mod  int64  `json:"mod"`
	Sig  string `json:"sig"`
}

func selfSha() (string, string, error) {
	exe := exePath
	if exe == "" {
		return "", "", fmt.Errorf("找不到程序文件")
	}
	f, err := os.Open(exe)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	h := sha256.New()
	_, _ = io.Copy(h, f)
	return exe, hex.EncodeToString(h.Sum(nil)), nil
}

// 同时问所有服务器，用第一个回答的。
func fetchVersion(timeout time.Duration) (string, *verEntry, error) {
	type res struct {
		base string
		e    *verEntry
		err  error
	}
	ch := make(chan res, len(syncServers))
	c := &http.Client{Timeout: timeout}
	for _, b := range syncServers {
		go func(b string) {
			r, err := c.Get(b + "/api/version")
			if err != nil {
				ch <- res{b, nil, err}
				return
			}
			defer r.Body.Close()
			var l []verEntry
			if err := json.NewDecoder(r.Body).Decode(&l); err != nil || r.StatusCode != 200 {
				ch <- res{b, nil, fmt.Errorf("服务器版本太旧或回复不对（%d）", r.StatusCode)}
				return
			}
			for _, e := range l {
				if e.Name == updDistName() {
					e := e
					ch <- res{b, &e, nil}
					return
				}
			}
			ch <- res{b, nil, fmt.Errorf("服务器上没有 %s", updDistName())}
		}(b)
	}
	var last error
	for range syncServers {
		r := <-ch
		if r.err == nil {
			return r.base, r.e, nil
		}
		last = r.err
	}
	return "", nil, last
}

// checkAndApply：有新版就下载、校验、替换磁盘上的程序。返回 true 表示已经换好（重启生效）。
func checkAndApply(timeout time.Duration) (bool, error) {
	base, e, err := fetchVersion(timeout)
	if err != nil {
		return false, err
	}
	exe, mine, err := selfSha()
	if err != nil {
		return false, err
	}
	bt, _ := strconv.ParseInt(buildTime, 10, 64)
	if e.Sha == mine || e.Mod <= bt {
		return false, nil
	}
	pub, err := base64.StdEncoding.DecodeString(updatePubKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false, fmt.Errorf("程序里的公钥不对")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(e.Sig))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false, fmt.Errorf("服务器上的新版没有签名，不更新")
	}
	want, err := hex.DecodeString(e.Sha)
	if err != nil || !ed25519.Verify(ed25519.PublicKey(pub), want, sig) {
		return false, fmt.Errorf("新版签名不对，不更新")
	}
	log.Printf("发现新版（%s），从 %s 下载", time.Unix(e.Mod, 0).Format("2006-01-02 15:04"), base)
	c := &http.Client{Timeout: 5 * time.Minute}
	r, err := c.Get(base + "/dl/" + urlPathEscape(e.Name))
	if err != nil {
		return false, err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return false, fmt.Errorf("下载失败 %d", r.StatusCode)
	}
	tmp := exe + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return false, fmt.Errorf("没法写到程序所在文件夹: %v", err)
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(r.Body, 200<<20))
	f.Close()
	if err != nil {
		os.Remove(tmp)
		return false, err
	}
	if got := h.Sum(nil); !ed25519.Verify(ed25519.PublicKey(pub), got, sig) || hex.EncodeToString(got) != e.Sha {
		os.Remove(tmp)
		return false, fmt.Errorf("下载的文件校验不对，已丢弃")
	}
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		os.Remove(tmp)
		return false, fmt.Errorf("替换程序失败: %v", err)
	}
	if err := os.Rename(tmp, exe); err != nil {
		_ = os.Rename(old, exe)
		return false, fmt.Errorf("替换程序失败: %v", err)
	}
	updSt.mu.Lock()
	updSt.Ready, updSt.NewTime = true, time.Unix(e.Mod, 0).Format("2006-01-02 15:04")
	updSt.mu.Unlock()
	log.Printf("新版已就位：%s", exe)
	return true, nil
}

// 启动时调用（还没监听端口、没开窗口）。换好新版就启动新版并退出本进程。
func updateAtStartup() {
	cleanOld()
	if !updEnabled() {
		return
	}
	if os.Getenv(updEnvFlag) != "" {
		_ = os.Unsetenv(updEnvFlag)
		return
	}
	updSt.mu.Lock()
	updSt.Enabled = true
	updSt.mu.Unlock()
	fmt.Println("检查新版本…")
	ok, err := checkAndApply(3 * time.Second)
	updSt.mu.Lock()
	updSt.Checked = time.Now().Format("15:04:05")
	if err != nil {
		updSt.Err = err.Error()
	}
	updSt.mu.Unlock()
	if err != nil {
		fmt.Println("检查新版本跳过：", err)
		return
	}
	if ok {
		fmt.Println("已更新到新版，正在重启…")
		if err := relaunch(nil); err != nil {
			fmt.Println("启动新版失败，继续用旧版：", err)
			return
		}
		os.Exit(0)
	}
}

// 运行中每 10 分钟查一次。
func updateLoop() {
	if !updEnabled() {
		return
	}
	for {
		time.Sleep(10 * time.Minute)
		updSt.mu.Lock()
		ready := updSt.Ready
		updSt.mu.Unlock()
		if ready {
			continue
		}
		_, err := checkAndApply(5 * time.Second)
		updSt.mu.Lock()
		updSt.Checked = time.Now().Format("15:04:05")
		updSt.Err = ""
		if err != nil {
			updSt.Err = err.Error()
		}
		updSt.mu.Unlock()
	}
}

func cleanOld() {
	if exePath == "" {
		return
	}
	old := exePath + ".old"
	if _, err := os.Stat(old); err != nil {
		return
	}
	go func() { // Windows 上旧进程可能还没完全退出，多试几次
		for i := 0; i < 20; i++ {
			if os.Remove(old) == nil {
				return
			}
			time.Sleep(time.Second)
		}
	}()
}

// relaunch：用同样的参数（再加 extra）启动磁盘上的程序。
func relaunch(extra []string) error {
	exe := exePath
	if exe == "" {
		return fmt.Errorf("找不到程序文件")
	}
	args := []string{}
	for _, a := range os.Args[1:] {
		if a != "-relaunched" {
			args = append(args, a)
		}
	}
	for _, a := range extra {
		if !containsStr(args, a) {
			args = append(args, a)
		}
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), updEnvFlag+"=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Dir, _ = os.Getwd()
	return cmd.Start()
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// 运行中点“重启更新”：先检查安全，再收尾日志、启动新版（不再开新窗口，网页自己重新载入）、退出。
func restartForUpdate() error {
	updSt.mu.Lock()
	ready := updSt.Ready
	updSt.mu.Unlock()
	if !ready {
		return fmt.Errorf("还没有下载好的新版")
	}
	if theMgr != nil {
		theMgr.mu.Lock()
		vs := make([]*Vehicle, 0)
		for _, v := range theMgr.vehicles {
			vs = append(vs, v)
		}
		theMgr.mu.Unlock()
		for _, v := range vs {
			if v.Armed() {
				return fmt.Errorf("sysid %d 已解锁，飞完上锁后再重启", v.Sys)
			}
		}
	}
	theCtl.mu.Lock()
	busyCtl := theCtl.s != nil
	theCtl.mu.Unlock()
	if busyCtl {
		return fmt.Errorf("单机控制正在运行")
	}
	fwJob.mu.Lock()
	busyFw := fwJob.Running
	fwJob.mu.Unlock()
	syncJob.mu.Lock()
	busySync := syncJob.Running
	syncJob.mu.Unlock()
	if busyFw || busySync {
		return fmt.Errorf("正在刷固件或同步参数")
	}
	go func() {
		time.Sleep(300 * time.Millisecond) // 先让网页收到回复
		if theMgr != nil {
			theMgr.saveLinksForRelaunch()
			theMgr.CloseAllTlogs()
		}
		if err := relaunch([]string{"-nobrowser", "-relaunched"}); err != nil {
			log.Printf("启动新版失败: %v", err)
			return
		}
		os.Exit(0)
	}()
	return nil
}

// 重启更新时记下打开着的链路，新版启动后按原参数重连。
func relaunchLinksFile() string { return filepath.Join(dataDir(), "relaunch_links.json") }

func (m *Manager) saveLinksForRelaunch() {
	m.mu.Lock()
	var reqs []LinkReq
	for _, l := range m.links {
		reqs = append(reqs, l.req)
	}
	m.mu.Unlock()
	b, _ := json.Marshal(reqs)
	_ = os.WriteFile(relaunchLinksFile(), b, 0o644)
}

func (m *Manager) restoreLinksAfterRelaunch() {
	b, err := os.ReadFile(relaunchLinksFile())
	if err != nil {
		return
	}
	_ = os.Remove(relaunchLinksFile())
	var reqs []LinkReq
	if json.Unmarshal(b, &reqs) != nil {
		return
	}
	for _, r := range reqs {
		go func(r LinkReq) {
			for i := 0; i < 10; i++ { // 旧进程刚退出，串口可能还没放开
				if _, err := m.AddLink(r); err == nil {
					log.Printf("更新后已重连 %s", r.Device+r.Addr)
					return
				}
				time.Sleep(time.Second)
			}
		}(r)
	}
}
