# rosetta 管理网页

rosetta 的管理网页，挂在 `/admin/` 下（登录页 `/admin/login`，接口 `/admin/api/`）。写法照 `~/traceboard`：React 19、Vite、TypeScript、Tailwind 4、shadcn（`base-nova`）、TanStack Table、recharts。
接口和约定见 `docs/host.md` 第二十节。

```bash
npm install
npm run lint     # oxlint，警告也算失败
npm run build    # tsc -b && vite build，产物写到 ../admin/dist/app（不提交）
npm run dev      # 开发：/admin/api 转给本机 rosetta（网页在 http://localhost:5173/admin/），地址用 ROSETTA_URL 改，默认 http://127.0.0.1:3000
npm run dev:mock # 模拟模式：不连后端，浏览器里的 Mock Service Worker 回假数据；管理员 ham、普通用户 bob，密码随便填
```

- 接口约定在 `src/api/contract.ts`：每个接口的类型、谁能调、错误码，标“已实现”“改动”“待后端”。前端、模拟数据、后端都照它。
- 模拟数据在 `src/mocks/`（`data.ts` 造数据，`handlers.ts` 一个接口一个处理函数；约定里每个接口都要有实现，少了类型检查过不了）。
  只在 `--mode mock` 时加载；生产构建里没有 msw 和模拟数据。

编出带网页的 rosetta：在仓库根执行 `scripts/build.sh`。
