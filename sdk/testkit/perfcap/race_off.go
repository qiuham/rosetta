//go:build !race

package perfcap

// Race 报告是不是 -race 编译的。-race 下分配次数不准，分配次数闸门跳过；
// check.sh 另跑一遍不带 -race 的闸门。
const Race = false
