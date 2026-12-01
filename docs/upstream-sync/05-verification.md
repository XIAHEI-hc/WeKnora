# 测试与功能验收报告（v0.9.1）

执行环境：Windows + WSL2 Docker（Engine 29.7.2）。Go 侧在
`golang:1.26-bookworm` 容器内执行（额外安装 `libsqlite3-dev` 以满足 cgo）；
前端在 Windows Node 24 上执行。

## 1. 结果汇总

| 检查项 | 命令 | 结果 |
|---|---|---|
| 后端全量构建 | `go build ./...` | 通过 |
| 数据库包（含新增迁移测试） | `go test ./internal/database/` | 通过（26.4s） |
| PostgreSQL 迁移演练 | `WEKNORA_MIGRATION_TEST_POSTGRES_DSN=... go test ./internal/database/ -run TestPostgres` | 7 个用例全部通过 |
| handler 包 | `go test ./internal/handler/` | 通过（4.3s） |
| service 包 | `go test ./internal/application/service/` | 通过（262s） |
| types 包 | `go test ./internal/types/` | 通过 |
| 前端类型检查 | `npm run type-check` | 通过 |
| 前端主 bundle | `npm run build:main` | 通过（1m9s） |
| 工作台 bundle | `npm run build:workbench` | 通过（1m2s） |
| 三模式 E2E | `python e2e/upstream-sync/run_e2e.py` | **42/42 通过** |
| 容器内迁移 | E2E app 容器启动日志 | `0 → 137`，扩展链 `0 → 1` |

## 2. 迁移演练明细

环境：部署同款 `paradedb/paradedb:v0.25.11-pg17`（pg_search 0.25.11 / vector 0.8.4），
另在 `v0.22.6-pg17` 上复跑一遍。两套镜像都是独立 compose（`e2e/upstream-sync`）的
一次性数据库，不复用生产卷。`TestPostgres*` 共 7 个用例在两套镜像上均通过。

| 用例 | 断言 |
|---|---|
| `TestSQLiteForkLegacyUpgradeReplaysConsumedUpstreamMigrations` | 旧魔改 SQLite 库 35 → 回退 33 → 53；补上 `mcp_metadata` 与 `usage_instructions`；绑定/会话数据保留；扩展链记为 1 |
| `TestPostgresForkLegacyUpgradeReplaysConsumedUpstreamMigrations` | 旧魔改 PG 库 116（含 90 字符 principal）→ 回退 114 → 137；上游 116 重写空工具列表；列宽 512；扩展链 down 后上游版本不动 |
| `TestSQLiteUpstreamDatabaseOnForkVersionIsNotRewound` | 恰好停在 35 的上游库不被回退，不产生重复 DDL |
| `TestExtensionMigrationChainIsIndependent` | 扩展链幂等，`down` 只删魔改对象 |
| `TestMigrationDirectoriesLoad` | 四条链（versioned / sqlite / ext-versioned / ext-sqlite）均可加载，无重复编号 |

## 3. E2E 覆盖（`e2e/upstream-sync`）

栈：ParadeDB + Redis + 应用容器（本仓库构建产物）+ nginx 同源网关 + 两个 mock 宿主
+ OpenAI 兼容 mock 模型。

### 3.1 独立运行模式

- 健康检查、未授权访问被拒、登录、带 token 的 system info
- 租户解析、知识库创建、手工知识创建与列表
- 模型注册、工作区默认模型设置、快捷问答 Agent 创建
- SPA、`/weknora-workbench/` 页面、`/api/` 同源代理

### 3.2 PixLab 模式

- ticket → 会话（Cookie + CSRF）→ 项目 context → 受限文档列表
- 受限 Wiki 页面 / 统计 / 图谱接口按项目作用域返回
- 通过受限接口上传 Markdown 文档，上传后出现在文档列表
- 创建会话 → 提问 → SSE 到达 QA 流水线并终止；会话历史可读且带项目作用域
- 无 CSRF 写入被拒；异源 Origin 被拒；跨项目、跨用户访问被拒
- 宿主撤销成员关系后下一次请求被拒

### 3.3 MemoryLab 模式

- 独立密钥/请求头完成同样握手；项目 context 指向独立知识库
- 受限 Wiki 接口按 MemoryLab 项目作用域返回
- 用 MemoryLab 会话访问 PixLab 项目被拒
- 用 MemoryLab ticket 兑换 PixLab 项目被拒（跨平台 ticket）
- 创建会话 → 提问 → SSE 到达 QA 流水线并终止

### 3.4 会话与票据

- ticket 单次使用（第二次兑换失败）
- 未知项目被拒

## 4. 本次发现并修复的问题

| 问题 | 影响 | 处理 |
|---|---|---|
| 迁移编号被双方占用（PG 115/116、SQLite 34/35） | 旧库升级后静默缺失上游迁移 | 魔改迁移迁入 `migrations/ext/**` + 旧库回退重放 |
| 上游 000135 把审计列收窄到 64 | 存在 >64 字符 principal 时升级在 135 失败并 dirty | 该迁移目标宽度改 512，并登记为长期改造项 |
| 工作台 bundle 引用已被上游删除的 `chat-hljs-dark.less` | 工作台构建失败 | 改引 `chat-hljs-theme.less`（上游新主题变量） |
| `deployment_capabilities_test` 按字节解析前端文件 | Windows CRLF 检出下假失败 | 解析前先 TrimSpace，兼容 CRLF |
| gojieba 词典依赖 Go module 缓存 | 非官方镜像启动 panic | 部署记录：镜像需按 Dockerfile.app 拷贝词典；E2E 挂载词典目录 |

## 5. 已知限制

1. **模型内容生成未在 E2E 中打通**：v0.9.1 的模型解析依赖模型目录
   （`config/builtin_models.yaml`）或 `spec.api` 协议覆盖。测试部署没有目录文件，
   API 创建的模型会被标记 `download_failed`，即使手工置为 `active` 仍报
   `unsupported chat model source: openai`。因此 E2E 断言到“SSE 到达 QA 流水线并
   正常终止”，回答文本由 `internal/handler/session`、`internal/application/service`
   的单测（含 fake LLM）覆盖。生产环境使用真实模型目录时不受此限制。
2. **前端视觉回归**：本次只做构建与类型检查，未做像素级对比；工作台页面以
   nginx 返回 HTML + 同源 API 代理验证。

## 6. 复现方式

```bash
# 后端
docker run --rm -v "$PWD:/src" -w /src golang:1.26-bookworm \
  bash -lc "apt-get update -qq && apt-get install -y -qq libsqlite3-dev >/dev/null && go build ./... && go test ./internal/database/ ./internal/handler/"

# 前端
cd frontend && npm ci && npm run type-check && npm run build

# E2E
docker build -t weknora-app:e2e -f e2e/upstream-sync/app.Dockerfile .   # 或使用已有构建产物
cd e2e/upstream-sync && docker compose up -d && python run_e2e.py
```

## 7. 真实部署升级实测（2026-12-01）

在仓库 owner 的本机部署上按 [01-database-upgrade.md](./01-database-upgrade.md) 执行了一次真实升级（先备份，再重建镜像并启动）：

| 步骤 | 结果 |
|---|---|
| 备份 | `pg_dump -Fc` 11.63 MB（PGDMP 格式、144 个对象可读），上传目录 `weknora-data-files.tar.gz` |
| 升级前基线 | `schema_migrations = 116`，2 个知识库 / 17 个文档 / 23 个会话 / 52 条消息 |
| 启动升级 | 日志出现“检测到旧魔改库（116），回退到 114”，随后 `114 → 137`，扩展链 `1` |
| 升级后数据 | 2 / 17 / 23 / 52，全部保留；`pixlab_project_bindings` 存在；`audit_logs.actor_user_id = 512` |
| 服务状态 | app `healthy`、postgres `healthy`、docreader `healthy`、frontend 运行中 |
| 冒烟 | `/` 200、`/weknora-workbench/` 200、工作台深链 200、工作台 1.48 MB 资源 200、`/health` 200、未带票据的工作台 API 返回 401 |

升级过程中发现并修复了一个真实缺陷：`frontend/nginx.conf` 的
`location ^~ /weknora-workbench/` 使用 `try_files $uri $uri/ …`，`$uri/` 命中目录后
nginx 因缺少 `index.html` 返回 403，iframe 入口无法打开。已改为
`index workbench.html` + `try_files $uri $uri/index.html …`，并在运行中的部署上复验
（`/weknora-workbench/` 与深链均 200）。
