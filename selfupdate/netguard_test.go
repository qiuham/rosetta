package selfupdate

// 测试只准连本机：本包不导入 sdk/convert、核心，测试程序要自己链接保护（scripts/check-netguard.sh 查）。
import _ "rosetta/sdk/netguard"
