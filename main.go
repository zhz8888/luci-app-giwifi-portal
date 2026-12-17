// giwifi-portal 是 GiWiFi 校园网认证/守护后端的 Go 静态二进制入口。
package main

import (
	"os"

	"github.com/zhz8888/luci-app-giwifi-portal/cmd"
)

// main 执行命令行入口，并以 cmd.Execute 的返回码结束进程。
func main() {
	os.Exit(cmd.Execute())
}
