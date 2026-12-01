# 冲突处理规则

## 1. 基本原则

1. **官方为基**：冲突区域先取官方版本，再把魔改意图重新表达在官方新架构上。
   只有在确认官方已完全覆盖魔改诉求时，才允许整取官方文件。
2. **禁止整侧取舍**：`git checkout --ours/--theirs <语义文件>` 视为缺陷，
   除非能在报告里证明另一侧在该文件上没有独立诉求。
3. **魔改收敛**：能放进扩展模块/适配器/配置层的，不要改官方文件。
   本次合并后，魔改对官方 Go 文件的侵入只剩 6 处（见第 3 节）。
4. **可验证**：每一处冲突解决都要能被构建、单测或 E2E 覆盖；无法覆盖的要在
   报告里登记为已知风险。
5. **数据优先**：任何会让已有数据失效的选择都不可接受（迁移、列宽、权限）。

## 2. 按文件类型的处理流程

| 类型 | 做法 |
|---|---|
| Go 类型 / 常量 | 取并集：官方新字段与魔改字段同时保留，注释说明各自来源 |
| Go handler / service | 保留官方新签名与中间件链，把魔改逻辑挂到官方提供的扩展点（如 `bindAuthorizationRevocation`） |
| Go router / container | 官方注册顺序不变，魔改路由作为独立 `Register*Routes` 在全局鉴权前插入 |
| 迁移 SQL | 魔改只进 `migrations/ext/**`；上游迁移不改，除非会在已有数据上失败（必须登记） |
| 前端页面 | 以官方模板/脚本为准，把魔改的“双会话/受限模式”作为条件分支或组合式函数叠回 |
| 构建配置（Dockerfile/Makefile） | 官方若已实现同样能力（镜像源、缓存），整取官方并在报告说明 |
| 文档 / README | 两边内容合并，官方版本号/链接升级，魔改文档入口保留 |

## 3. 魔改对官方代码的侵入点（长期清单）

合并 v0.9.1 后，`main`（单分支，同时承载官方版本与魔改）对上游文件只有以下改动。新增侵入点必须
先在本表登记原因，否则视为架构回退。

| 文件 | 改动 | 为什么不能放进扩展层 |
|---|---|---|
| `internal/container/container.go` | 注册 3 个魔改 Provider（repository / service / handler） | dig 容器是唯一装配入口 |
| `internal/router/router.go` | `RouterParams` 增加 handler 字段，并在全局鉴权前注册魔改路由 | 路由必须在匿名 embed/APIKey 中间件之前挂载 |
| `internal/types/session.go` | 增加 `PixLabProjectCode` 列 | 会话表是官方模型，加列必须改实体 |
| `internal/types/audit_log.go` | actor/target 列宽 512（官方 64） | 主体标识长度由宿主编排决定 |
| `internal/handler/session/qa.go` | SSE 流绑定宿主授权撤销 | 长连接期间持续复核宿主权限，必须挂在官方流生命周期上 |
| `internal/middleware/logger.go` | 敏感字段正则增加 `csrf[_]?token` | 官方日志脱敏白名单，扩展层无法拦截 |

`frontend` 侧的侵入集中在 `chat/index.vue`（`render*` 双会话层）、`menu.vue`
（工作台导航）、`Input-field.vue`（`externalStop`）与 `api-base.ts`
（`/weknora-workbench/` 前缀），均以“官方为基 + 条件分支”实现。

## 4. 已改造的上游文件（长期维护项）

| 文件 | 改造 | 同步时检查点 |
|---|---|---|
| `migrations/versioned/000135_audit_log_actor_width.up.sql` | 目标宽度 64 → 512 | 上游若修改该迁移，重新评估“不收窄已有列”的约束 |
| `internal/handler/deployment_capabilities_test.go` | 解析前端 key 时兼容 CRLF | 上游若重写该测试，直接取官方版本（本改造只为 Windows 检出） |

## 5. 常见陷阱

- **同编号不同名的迁移**：Git 不会报冲突（文件名不同），但 golang-migrate
  会因版本号重复拒绝加载，或在已升级库上静默跳过。同步后必须检查
  `migrations/versioned` 与 `migrations/sqlite` 的编号唯一性。
- **上游删除/重命名文件**：魔改若 import 了被删文件，`git merge` 不报冲突，
  只有构建才失败。本次即出现 `chat-hljs-dark.less` 被替换为
  `chat-hljs-theme.less`。
- **同名 props/参数增删**：Vue 组件 props、TS 函数可选参数变化不会冲突，
  靠 `vue-tsc --build` 才能发现。
- **环境变量语义变化**：如 `AUTO_RECOVER_DIRTY`、`SSRF_WHITELIST_EXTRA`
  需要在部署文档同步更新。
- **CRLF 检出**：仓库默认 `core.autocrlf=true`，Go 里按字节比较的测试
  （如前端文件解析）在 Windows 上会假失败。

## 6. 解决冲突的验收门槛

一个冲突只有同时满足以下条件才算解决：

1. `git diff --diff-filter=U` 为空，且文件里没有 `<<<<<<<` 残留；
2. `go build ./...` 通过；
3. `npm run type-check` 与 `npm run build`（含 workbench bundle）通过；
4. 相关单测通过；数据库迁移改动要通过 SQLite + PostgreSQL 双演练；
5. 涉及权限/隔离的改动要在 `e2e/upstream-sync` 里新增或更新断言。
