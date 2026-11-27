# 管理网页的构建产物

`web/` 用 `npm run build` 构建，产物写到本目录的 `app/`。`app/` 不提交（见仓库根的 `.gitignore`），
程序编译时用 `go:embed` 把它嵌进去。没构建就编译，`/admin/` 回一页说明，告诉人执行 `scripts/build.sh`。

本文件要留着：`go:embed` 要求这个目录里至少有一个文件。
