package plugin

// 所有插件都导入本包，所以插件包的测试程序都会链接“测试只准连本机”的保护（sdk/netguard 的 init）。
// 插件改成只导入 SDK 以后不再导入核心，保护要放在这里（11-27 executor/oauth 的测试没被保护，真的连了外网）。
import _ "rosetta/sdk/netguard" // 只为它的 init：打开测试时的保护
