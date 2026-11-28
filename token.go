package main

// 上传口令和默认日志服务器地址在编译时注入，不写在源码里：
//
//	go build -ldflags "-X main.uploadToken=口令 -X main.defaultSync=http://服务器:8767" .
//
// build.sh 会从不进仓库的 build.local 里读这两项。都为空时，客户端不上传，服务端拒收上传。
// 口令只防内网里的误操作，不是强认证。
var (
	uploadToken string
	defaultSync string
)
