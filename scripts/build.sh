#!/bin/sh
# GiWiFi 本地/交叉构建脚本（POSIX sh，可在 Linux、macOS、WSL 与 Git Bash 中使用）。
#
# 用法：
#   sh scripts/build.sh [动作 ...]
#
# 动作（可组合；未指定时默认执行 build）：
#   build    构建 Go 二进制到 dist/
#   fmt      使用 gofmt -w 格式化仓库中的 Go 源码
#   vet      运行 go vet ./...
#   test     运行 go test ./... -count=1
#   check    只读检查：gofmt -l 无输出，再执行 vet 与 test
#   clean    删除 dist/ 目录
#   help     显示本帮助
#
# 环境变量（均可选，默认值如下）：
#   PKG_NAME=giwifi-portal
#   PKG_VERSION=1.0.0_rc1
#   GO=go                  GOFMT=gofmt
#   GOOS / GOARCH         默认取 go env GOOS / go env GOARCH
#   GOARM / GOMIPS / GOMIPS64
#   OUT=dist/<PKG_NAME>[.exe]（GOOS=windows 时追加 .exe）
#   CGO_ENABLED=0  GOTOOLCHAIN=local  GOPROXY=off  GOWORK=off
#   TAGS="netgo osusergo"
#   LDFLAGS="-s -w -X <GO_PKG>/internal/version.Version=<PKG_VERSION>"
#   GO_PKG=github.com/zhz8888/luci-app-giwifi-portal
#
# 示例：
#   sh scripts/build.sh build
#   sh scripts/build.sh check
#   sh scripts/build.sh vet test
#   sh scripts/build.sh clean
#   GOOS=linux GOARCH=amd64 OUT=dist/giwifi-portal-linux-amd64 sh scripts/build.sh build
#   GOOS=linux GOARCH=arm64 OUT=dist/giwifi-portal-linux-arm64 sh scripts/build.sh build
#   GOOS=linux GOARCH=arm GOARM=7 OUT=dist/giwifi-portal-linux-arm sh scripts/build.sh build
#   GOOS=linux GOARCH=mipsle GOMIPS=softfloat OUT=dist/giwifi-portal-linux-mipsle sh scripts/build.sh build
#   GOOS=linux GOARCH=mips64le GOMIPS64=hardfloat OUT=dist/giwifi-portal-linux-mips64le sh scripts/build.sh build
set -eu

ROOT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT_DIR"

usage() {
    awk 'NR == 1 { next } /^set -eu$/ { exit } { sub(/^# ?/, ""); print }' "$0"
}

if [ "$#" -gt 0 ]; then
    ACTIONS="$*"
else
    ACTIONS="build"
fi
for action in $ACTIONS; do
    case "$action" in
        -h|--help|help) usage; exit 0 ;;
        build|fmt|vet|test|check|clean) ;;
        *) echo "[ERROR] 未知动作: $action（可用: build fmt vet test check clean help）" >&2; exit 2 ;;
    esac
done

PKG_NAME=${PKG_NAME:-giwifi-portal}
PKG_VERSION=${PKG_VERSION:-1.0.0_rc1}
GO_PKG=${GO_PKG:-github.com/zhz8888/luci-app-giwifi-portal}
GO=${GO:-go}
GOFMT=${GOFMT:-gofmt}
CGO_ENABLED=${CGO_ENABLED:-0}
GOTOOLCHAIN=${GOTOOLCHAIN:-local}
GOPROXY=${GOPROXY:-off}
GOWORK=${GOWORK:-off}
TAGS=${TAGS:-netgo osusergo}
GOARM=${GOARM:-}
GOMIPS=${GOMIPS:-}
GOMIPS64=${GOMIPS64:-}
GOOS=${GOOS:-}
GOARCH=${GOARCH:-}
OUT=${OUT:-}

if [ -z "${LDFLAGS:-}" ]; then
    LDFLAGS="-s -w -X $GO_PKG/internal/version.Version=$PKG_VERSION"
fi

resolve_build_target() {
    if [ -z "$GOOS" ]; then
        GOOS=$("$GO" env GOOS | tr -d '\r')
    fi
    if [ -z "$GOARCH" ]; then
        GOARCH=$("$GO" env GOARCH | tr -d '\r')
    fi
    if [ -z "$OUT" ]; then
        EXE=""
        if [ "$GOOS" = "windows" ]; then
            EXE=".exe"
        fi
        OUT="dist/$PKG_NAME$EXE"
    fi
}

run_build() {
    resolve_build_target
    mkdir -p "$(dirname "$OUT")"
    CGO_ENABLED="$CGO_ENABLED" \
    GOOS="$GOOS" \
    GOARCH="$GOARCH" \
    GOARM="$GOARM" \
    GOMIPS="$GOMIPS" \
    GOMIPS64="$GOMIPS64" \
    GOTOOLCHAIN="$GOTOOLCHAIN" \
    GOPROXY="$GOPROXY" \
    GOWORK="$GOWORK" \
    "$GO" build -trimpath -buildvcs=false -tags "$TAGS" -ldflags "$LDFLAGS" -o "$OUT" .
    echo "built $OUT ($PKG_NAME $PKG_VERSION, GOOS=$GOOS GOARCH=$GOARCH)"
}

run_fmt() {
    "$GOFMT" -w .
}

run_vet() {
    "$GO" vet ./...
}

run_test() {
    "$GO" test ./... -count=1
}

run_check_format() {
    unformatted=$("$GOFMT" -l .)
    if [ -n "$unformatted" ]; then
        echo "[ERROR] 以下 Go 文件未通过 gofmt 检查，请先运行 sh scripts/build.sh fmt:" >&2
        echo "$unformatted" >&2
        return 1
    fi
    echo "[OK] gofmt -l . 无输出"
}

run_check() {
    run_check_format
    run_vet
    run_test
}

run_clean() {
    rm -rf "$ROOT_DIR/dist"
    echo "removed $ROOT_DIR/dist"
}

for action in $ACTIONS; do
    case "$action" in
        build) run_build ;;
        fmt) run_fmt ;;
        vet) run_vet ;;
        test) run_test ;;
        check) run_check ;;
        clean) run_clean ;;
    esac
done
