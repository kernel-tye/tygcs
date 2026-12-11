// tygcs: 自用小地面站。Go 单二进制，网页内嵌。
// 功能：选串口/UDP 连接、姿态仪与状态监控、参数读写（带备份与读回）、PID 调参页、MAVLink 控制台。
// 所有状态按 sysid 区分，以后做编队时多架飞机可以同时接入。
package main

import (
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

func dataDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "tygcs_data"
	}
	return filepath.Join(filepath.Dir(exe), "tygcs_data")
}

// 找 Edge 或 Chrome，用 --app 模式打开：没有地址栏，窗口最大化。
// 单独的用户目录让窗口成为独立进程，窗口关闭时返回 true，程序随之退出。
func appBrowserCandidates() []string {
	switch runtime.GOOS {
	case "windows":
		pf := os.Getenv("ProgramFiles")
		pf86 := os.Getenv("ProgramFiles(x86)")
		local := os.Getenv("LocalAppData")
		return []string{
			filepath.Join(pf86, `Microsoft\Edge\Application\msedge.exe`),
			filepath.Join(pf, `Microsoft\Edge\Application\msedge.exe`),
			filepath.Join(pf, `Google\Chrome\Application\chrome.exe`),
			filepath.Join(pf86, `Google\Chrome\Application\chrome.exe`),
			filepath.Join(local, `Google\Chrome\Application\chrome.exe`),
		}
	case "darwin":
		return []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"}
	default:
		return []string{"google-chrome", "chromium", "chromium-browser", "microsoft-edge"}
	}
}

func openAppWindow(url string) bool {
	profile := filepath.Join(dataDir(), "browser_profile")
	for _, c := range appBrowserCandidates() {
		p := c
		if !filepath.IsAbs(c) {
			lp, err := exec.LookPath(c)
			if err != nil {
				continue
			}
			p = lp
		} else if _, err := os.Stat(c); err != nil {
			continue
		}
		cmd := exec.Command(p, "--app="+url, "--start-maximized", "--user-data-dir="+profile,
			"--no-first-run", "--no-default-browser-check")
		if err := cmd.Start(); err != nil {
			continue
		}
		// 不再用 cmd.Wait 判断窗口关闭：Windows 上 Edge 的启动进程常常马上退出，把窗口交给已有的后台进程，
		// 程序会误以为窗口关了而退出（2026-11-28 用户实测“127.0.0.1 拒绝连接”）。改由 watchWindow 看网页连接。
		go func() { _ = cmd.Wait() }()
		return true
	}
	return false
}

func openBrowser(url string) {
	if openAppWindow(url) {
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

func main() {
	listen := flag.String("listen", "127.0.0.1:8765", "网页监听地址")
	noBrowser := flag.Bool("nobrowser", false, "启动时不自动打开浏览器")
	upload := flag.Bool("upload", true, "能连上 T5820 时自动上传遥测日志和参数备份")
	syncURL := flag.String("sync", "", "日志服务器地址，逗号分隔，按顺序试（默认用编译时注入的地址；没有就不上传）")
	serverMode := flag.Bool("server", false, "服务端模式（T5820 用）：只提供下载页和接收日志上传")
	dist := flag.String("dist", "dist", "服务端模式：下载页提供的文件目录")
	store := flag.String("store", "uploads", "服务端模式：上传的日志存放目录")
	logPass := flag.String("logpass", "123456", "服务端模式：日志列表页密码")
	noUpdate := flag.Bool("noupdate", false, "不自动检查新版")
	relaunched := flag.Bool("relaunched", false, "（内部用）自动更新后重启的进程")
	flag.Parse()

	if *serverMode {
		if *listen == "127.0.0.1:8765" {
			*listen = "0.0.0.0:8767"
		}
		runServer(*listen, *dist, *store, *logPass)
		return
	}

	if err := os.MkdirAll(filepath.Join(dataDir(), "param_backups"), 0o755); err != nil {
		log.Printf("创建数据目录失败: %v", err)
	}

	recoverPartTlogs()
	mgr := NewManager()
	theMgr = mgr
	if *syncURL == "" {
		*syncURL = defaultSync
	}
	for _, s := range strings.Split(*syncURL, ",") {
		if s = strings.TrimSpace(s); s != "" {
			syncServers = append(syncServers, s)
		}
	}
	if !*noUpdate && !*relaunched {
		updateAtStartup() // 有新版会在这里换掉并重启，不会往下走
	} else {
		cleanOld()
	}
	if !*noUpdate && updEnabled() {
		updSt.mu.Lock()
		updSt.Enabled = true
		updSt.mu.Unlock()
		go updateLoop()
	}
	startSync(*upload && len(syncServers) > 0 && uploadToken != "")
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigs
		fmt.Println("收到退出信号，正在收尾遥测日志…（再关一次立即退出）")
		go func() { <-sigs; os.Exit(0) }()
		shutdown(0)
	}()
	sub, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.FS(sub)))
	registerAPI(mux, mgr)

	ln, err := net.Listen("tcp", *listen)
	for i := 0; err != nil && *relaunched && i < 40; i++ { // 更新重启：旧进程刚退出，端口可能还占着
		time.Sleep(250 * time.Millisecond)
		ln, err = net.Listen("tcp", *listen)
	}
	if err != nil {
		fmt.Printf("监听 %s 失败: %v\n可能已经有一个 tygcs 在运行。按回车退出。\n", *listen, err)
		fmt.Scanln()
		os.Exit(1)
	}
	url := "http://" + ln.Addr().String() + "/"
	fmt.Printf("甜源创新无人系统地面站 已启动: %s\n数据目录: %s\n关闭这个窗口即退出。\n", url, dataDir())
	if !*noBrowser {
		go func() { time.Sleep(300 * time.Millisecond); openBrowser(url) }()
		go watchWindow()
	} else if *relaunched {
		streamEver.Store(true) // 网页还开着（会自己重新载入），按“窗口关了就退出”处理
		go watchWindow()
	}
	if *relaunched {
		mgr.restoreLinksAfterRelaunch()
	}
	log.Fatal(http.Serve(ln, mux))
}

var theMgr *Manager
var shutOnce sync.Once

// shutdown：收尾所有遥测日志（.part 改成 .tlog），能连上 T5820 就再传一次（最多 30 s），然后退出。
func shutdown(code int) {
	shutOnce.Do(func() {
		// 无论如何 20 秒后强制退出：串口卡住或上传太慢都不能让程序关不掉
		time.AfterFunc(20*time.Second, func() { fmt.Println("收尾超时，强制退出。"); os.Exit(code) })
	})
	if theMgr != nil {
		theMgr.CloseAllTlogs()
	}
	syncSt.mu.Lock()
	en := syncSt.Enabled
	syncSt.mu.Unlock()
	if en {
		done := make(chan struct{})
		go func() { syncOnce(); close(done) }()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			fmt.Println("上传超时，剩下的下次启动再传。")
		}
	}
	os.Exit(code)
}

// 网页的实时数据连接（/api/stream）计数。窗口打开过、之后所有连接断开超过 15 s，就认为窗口关了。
var streamClients atomic.Int32
var streamEver atomic.Bool

func watchWindow() {
	var since time.Time
	for range time.Tick(time.Second) {
		if !streamEver.Load() || streamClients.Load() > 0 {
			since = time.Time{}
			continue
		}
		if since.IsZero() {
			since = time.Now()
		} else if time.Since(since) > 15*time.Second {
			fmt.Println("地面站窗口已关闭，正在收尾遥测日志…")
			shutdown(0)
		}
	}
}
