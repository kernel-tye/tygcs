// tysign：给发布的地面站程序签名（ed25519），客户端自动更新时用编进程序的公钥核对。
//
//	go run ./cmd/tysign -gen ~/.config/tygcs/update_ed25519   生成密钥（私钥只留在本机），打印公钥
//	go run ./cmd/tysign -key 私钥文件 文件...                  每个文件旁边写一个 .sig
//	go run ./cmd/tysign -pub 私钥文件                          打印公钥
//
// 签的是文件的 SHA-256（32 字节），签名用 base64 存。
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func loadKey(p string) ed25519.PrivateKey {
	b, err := os.ReadFile(p)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读私钥失败:", err)
		os.Exit(1)
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		fmt.Fprintln(os.Stderr, "私钥格式不对")
		os.Exit(1)
	}
	return ed25519.NewKeyFromSeed(seed)
}

func main() {
	gen := flag.String("gen", "", "生成密钥到这个文件")
	key := flag.String("key", "", "私钥文件")
	pub := flag.String("pub", "", "打印这个私钥对应的公钥")
	flag.Parse()
	switch {
	case *gen != "":
		if _, err := os.Stat(*gen); err == nil {
			fmt.Fprintln(os.Stderr, *gen, "已存在，不覆盖")
			os.Exit(1)
		}
		_, priv, _ := ed25519.GenerateKey(rand.Reader)
		_ = os.MkdirAll(filepath.Dir(*gen), 0o700)
		if err := os.WriteFile(*gen, []byte(base64.StdEncoding.EncodeToString(priv.Seed())+"\n"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey)))
	case *pub != "":
		fmt.Println(base64.StdEncoding.EncodeToString(loadKey(*pub).Public().(ed25519.PublicKey)))
	case *key != "":
		k := loadKey(*key)
		for _, f := range flag.Args() {
			fh, err := os.Open(f)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			h := sha256.New()
			_, _ = io.Copy(h, fh)
			fh.Close()
			sig := ed25519.Sign(k, h.Sum(nil))
			if err := os.WriteFile(f+".sig", []byte(base64.StdEncoding.EncodeToString(sig)+"\n"), 0o644); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			fmt.Println("已签名", f)
		}
	default:
		flag.Usage()
		os.Exit(2)
	}
}
