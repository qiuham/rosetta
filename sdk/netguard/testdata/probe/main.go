// probe 是一个普通程序（不是测试程序），给 TestOffInProduction 用：打印保护开没开、标准库默认 Transport 和解析器有没有被改。
// 只看变量，不拨号、不查 DNS。
package main

import (
	"fmt"
	"net"
	"net/http"

	"rosetta/sdk/netguard"
)

func main() {
	tr := http.DefaultTransport.(*http.Transport)
	fmt.Printf("on=%v proxy=%v resolver=%v\n", netguard.On(), tr.Proxy != nil, net.DefaultResolver.Dial != nil)
}
