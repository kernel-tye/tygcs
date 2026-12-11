package main

import (
	"compress/gzip"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// 服务端模式（跑在 T5820 上）：tygcs -server -listen 0.0.0.0:8767 -dist DIR -store DIR
//   /            下载页：Windows 版和 Linux 版
//   /dl/{name}   下载文件
//   /logs        各台电脑上传的日志列表，/logs/{client}/{path} 下载
//   /api/ping    客户端探测用
//   /api/upload  客户端上传（要口令）
// 不带地面站功能，不碰串口。

type distFile struct {
	Name, Label, Sha string
	Size             int64
	Mod              time.Time
}

var shaCache sync.Map // path|size|mtime → sha256

func fileSha(p string, st os.FileInfo) string {
	k := fmt.Sprintf("%s|%d|%d", p, st.Size(), st.ModTime().UnixNano())
	if v, ok := shaCache.Load(k); ok {
		return v.(string)
	}
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	_, _ = io.Copy(h, f)
	s := hex.EncodeToString(h.Sum(nil))
	shaCache.Store(k, s)
	return s
}

func listDist(dir string) []distFile {
	labels := map[string]string{"甜源创新地面站.exe": "Windows 版（双击运行）", "tygcs-linux": "Linux 版（x86_64，chmod +x 后运行）"}
	var out []distFile
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || strings.HasSuffix(e.Name(), ".sig") {
			continue
		}
		st, err := e.Info()
		if err != nil {
			continue
		}
		lb := labels[e.Name()]
		if lb == "" {
			lb = "其他文件"
		}
		out = append(out, distFile{Name: e.Name(), Label: lb, Size: st.Size(), Mod: st.ModTime(), Sha: fileSha(filepath.Join(dir, e.Name()), st)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

func human(n int64) string {
	switch {
	case n > 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n > 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n > 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

const pageHead = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s</title><style>
body{margin:0;background:#0f1216;color:#e6e9ee;font:15px/1.5 "Microsoft YaHei","PingFang SC","Noto Sans CJK SC",sans-serif}
main{max-width:860px;margin:0 auto;padding:28px 18px}
h1{font-size:22px;margin:0 0 4px}h2{font-size:16px;margin:28px 0 8px;color:#8b95a1;font-weight:400}
.muted{color:#8b95a1;font-size:13px}a{color:#6cb0ff}
.dl{display:flex;align-items:center;gap:16px;background:#181c22;border:1px solid #2a3038;border-radius:6px;padding:14px 16px;margin:10px 0}
.dl .t{flex:1}.dl b{font-size:16px}.dl code{font-size:11px;color:#8b95a1;word-break:break-all}
.btn{background:#1d4f86;border:1px solid #2c6db3;color:#fff;text-decoration:none;padding:8px 18px;border-radius:5px;white-space:nowrap}
table{border-collapse:collapse;width:100%%;font-size:13px}td,th{padding:4px 8px;border-bottom:1px solid #2a3038;text-align:left}th{color:#8b95a1;font-weight:400}
nav a{margin-right:14px}
</style></head><body><main>`

func serverPage(w http.ResponseWriter, title string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, pageHead, html.EscapeString(title))
	fmt.Fprint(w, `<nav><a href="/">下载</a><a href="/logs">已上传的日志</a></nav>`)
}

var safeSeg = func(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `\:*?"<>|`) && !strings.HasPrefix(s, ".")
}

// cleanRel 只允许 a/b/c 这种相对路径，拒绝 ..、绝对路径、隐藏文件
func cleanRel(p string) (string, bool) {
	p = strings.Trim(filepath.ToSlash(p), "/")
	if p == "" || len(p) > 300 {
		return "", false
	}
	for _, seg := range strings.Split(p, "/") {
		if !safeSeg(seg) {
			return "", false
		}
	}
	return filepath.FromSlash(p), true
}

// 日志页要密码（HTTP Basic，用户名随意）。内网明文传输，只挡随手点开。
func logAuth(pass string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, p, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(p), []byte(pass)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="tygcs logs", charset="UTF-8"`)
			http.Error(w, "需要密码", 401)
			return
		}
		h(w, r)
	}
}

func runServer(listen, dist, store, logPass string) {
	if err := os.MkdirAll(store, 0o755); err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "tygcs-server ok")
	})
	// 客户端自动更新：每个文件的 SHA-256、大小、修改时间（unix 秒）、签名（dist 里同名 .sig，由作者电脑上的 build.sh 生成）
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) {
		type ent struct {
			Name string `json:"name"`
			Sha  string `json:"sha"`
			Size int64  `json:"size"`
			Mod  int64  `json:"mod"`
			Sig  string `json:"sig"`
		}
		out := []ent{}
		for _, f := range listDist(dist) {
			sig, _ := os.ReadFile(filepath.Join(dist, f.Name+".sig"))
			out = append(out, ent{f.Name, f.Sha, f.Size, f.Mod.Unix(), strings.TrimSpace(string(sig))})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		serverPage(w, "甜源创新无人系统地面站 下载")
		fmt.Fprint(w, `<h1>甜源创新无人系统地面站</h1><p class="muted">PX4 地面站：连飞控 USB 或数传，看姿态、轨迹、罗盘、电池，调参，nsh 控制台。
单个程序，不用安装、不用联网。参数备份和遥测日志存在程序旁边的 tygcs_data 文件夹；能连上本服务器时会自动把日志传上来。</p>`)
		for _, f := range listDist(dist) {
			fmt.Fprintf(w, `<div class="dl"><div class="t"><b>%s</b><br><span class="muted">%s · %s · %s</span><br><code>SHA-256 %s</code></div><a class="btn" href="/dl/%s" download>下载</a></div>`,
				html.EscapeString(f.Label), html.EscapeString(f.Name), human(f.Size), f.Mod.Format("2006-01-02 15:04"), f.Sha, html.EscapeString(f.Name))
		}
		fmt.Fprint(w, `<h2>使用</h2><p class="muted">Windows：双击 exe，会用 Edge 打开一个没有地址栏的窗口；关掉窗口程序就退出。第一次运行若提示“已保护你的电脑”，点“更多信息 → 仍要运行”。<br>
Linux：<code>chmod +x tygcs-linux && ./tygcs-linux</code>，串口要求用户在 dialout 组。<br>
飞控 USB 选 115200；微空数传（CP210x）会自动选 921600 + MAVLink1。改参数前会检查未解锁并备份旧值。</p></main></body></html>`)
	})
	mux.HandleFunc("GET /dl/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !safeSeg(name) {
			http.NotFound(w, r)
			return
		}
		p := filepath.Join(dist, name)
		if _, err := os.Stat(p); err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+urlPathEscape(name))
		http.ServeFile(w, r, p)
	})
	mux.HandleFunc("POST /api/upload", func(w http.ResponseWriter, r *http.Request) {
		if uploadToken == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Token")), []byte(uploadToken)) != 1 {
			http.Error(w, "口令不对", 403)
			return
		}
		client := r.URL.Query().Get("client")
		rel, ok := cleanRel(r.URL.Query().Get("path"))
		if !safeSeg(client) || !ok {
			http.Error(w, "路径不合法", 400)
			return
		}
		var body io.Reader = http.MaxBytesReader(w, r.Body, 4<<30)
		if r.Header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(body)
			if err != nil {
				http.Error(w, "gzip: "+err.Error(), 400)
				return
			}
			defer gz.Close()
			body = io.LimitReader(gz, 8<<30)
		}
		dst := filepath.Join(store, client, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		tmp := dst + ".uploading"
		f, err := os.Create(tmp)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		n, err := io.Copy(f, body)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(tmp)
			http.Error(w, "接收失败: "+err.Error(), 400)
			return
		}
		if err := os.Rename(tmp, dst); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		log.Printf("收到 %s/%s %s 来自 %s", client, filepath.ToSlash(rel), human(n), host)
		fmt.Fprint(w, "ok")
	})
	mux.HandleFunc("GET /logs", logAuth(logPass, func(w http.ResponseWriter, r *http.Request) {
		serverPage(w, "已上传的日志")
		fmt.Fprint(w, `<h1>已上传的日志</h1><p class="muted">按上传的电脑分组。.tlog 是遥测日志，可用 QGC、MAVExplorer 或 pymavlink 打开。</p>`)
		clients, _ := os.ReadDir(store)
		for _, c := range clients {
			if !c.IsDir() {
				continue
			}
			type row struct {
				rel string
				st  os.FileInfo
			}
			var rows []row
			base := filepath.Join(store, c.Name())
			_ = filepath.Walk(base, func(p string, st os.FileInfo, err error) error {
				if err == nil && !st.IsDir() && !strings.HasSuffix(p, ".uploading") {
					rel, _ := filepath.Rel(base, p)
					rows = append(rows, row{filepath.ToSlash(rel), st})
				}
				return nil
			})
			sort.Slice(rows, func(i, j int) bool { return rows[i].st.ModTime().After(rows[j].st.ModTime()) })
			fmt.Fprintf(w, `<h2>%s（%d 个文件）</h2><table><tr><th>文件</th><th>大小</th><th>时间</th></tr>`, html.EscapeString(c.Name()), len(rows))
			for i, x := range rows {
				if i >= 300 {
					fmt.Fprintf(w, `<tr><td colspan="3" class="muted">还有 %d 个未列出</td></tr>`, len(rows)-i)
					break
				}
				fmt.Fprintf(w, `<tr><td><a href="/logs/%s/%s">%s</a></td><td>%s</td><td>%s</td></tr>`, urlPathEscape(c.Name()), urlPathEscapeSlash(x.rel),
					html.EscapeString(x.rel), human(x.st.Size()), x.st.ModTime().Format("2006-01-02 15:04"))
			}
			fmt.Fprint(w, `</table>`)
		}
		fmt.Fprint(w, `</main></body></html>`)
	}))
	mux.HandleFunc("GET /logs/{client}/{path...}", logAuth(logPass, func(w http.ResponseWriter, r *http.Request) {
		client := r.PathValue("client")
		rel, ok := cleanRel(r.PathValue("path"))
		if !safeSeg(client) || !ok {
			http.NotFound(w, r)
			return
		}
		p := filepath.Join(store, client, rel)
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+urlPathEscape(filepath.Base(p)))
		http.ServeFile(w, r, p)
	}))

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("tygcs 服务端: http://%s/  下载目录 %s  日志存放 %s", ln.Addr(), dist, store)
	log.Fatal(http.Serve(ln, mux))
}

func urlPathEscape(s string) string { return url.PathEscape(s) }

func urlPathEscapeSlash(s string) string {
	parts := strings.Split(s, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}
