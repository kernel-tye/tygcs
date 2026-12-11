#!/bin/sh
# 编译 Windows 和 Linux 版到 dist/。如果有 build.local（TOKEN=、SYNC=），就把口令和日志服务器地址编进去。
# 如果有更新签名私钥（默认 ~/.config/tygcs/update_ed25519，可在 build.local 里用 UPDKEY= 改），
# 就把编译时间和公钥编进 dist 里的两个版本，并给它们签名（dist/*.sig），这两个版本会自动更新。
# 本机的 ./tygcs 是开发版，不带公钥，不会自动更新。
set -e
cd "$(dirname "$0")"
TOKEN=""; SYNC=""; UPDKEY="$HOME/.config/tygcs/update_ed25519"
[ -f build.local ] && . ./build.local
LD="-s -w -X main.uploadToken=$TOKEN -X main.defaultSync=$SYNC"
DISTLD="$LD"
if [ -f "$UPDKEY" ]; then
  PUB=$(go run ./cmd/tysign -pub "$UPDKEY")
  DISTLD="$LD -X main.buildTime=$(date +%s) -X main.updatePubKey=$PUB"
fi
mkdir -p dist
rm -f dist/*.sig
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "$DISTLD" -o dist/甜源创新地面站.exe .
GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "$DISTLD" -o dist/tygcs-linux .
go build -ldflags "-X main.uploadToken=$TOKEN -X main.defaultSync=$SYNC" -o tygcs .
if [ -f "$UPDKEY" ]; then
  go run ./cmd/tysign -key "$UPDKEY" dist/甜源创新地面站.exe dist/tygcs-linux >/dev/null
fi
echo "dist/ 已更新$( [ -n "$TOKEN" ] && echo '（带日志上传配置）' || echo '（没有 build.local，不带上传配置）')$( [ -f "$UPDKEY" ] && echo '，已签名、会自动更新' || echo '，没有签名私钥、不自动更新')"
echo "发布到 T5820：scp dist/* T5820:~/tygcs_server/dist/（.sig 也要传）"
