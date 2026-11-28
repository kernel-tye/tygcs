#!/bin/sh
# 编译 Windows 和 Linux 版到 dist/。如果有 build.local（TOKEN=、SYNC=），就把口令和日志服务器地址编进去。
set -e
cd "$(dirname "$0")"
TOKEN=""; SYNC=""
[ -f build.local ] && . ./build.local
LD="-s -w -X main.uploadToken=$TOKEN -X main.defaultSync=$SYNC"
mkdir -p dist
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "$LD" -o dist/甜源创新地面站.exe .
GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "$LD" -o dist/tygcs-linux .
go build -ldflags "-X main.uploadToken=$TOKEN -X main.defaultSync=$SYNC" -o tygcs .
echo "dist/ 已更新$( [ -n "$TOKEN" ] && echo '（带日志上传配置）' || echo '（没有 build.local，不带上传配置）')"
