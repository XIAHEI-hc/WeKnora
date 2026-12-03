# 魔改能力保留清单（iframe 嵌入 / 宿主桥）

## 1. 能力总览

| 能力 | 实现位置 | v0.9.1 后状态 |
|---|---|---|
| iframe 嵌入工作台（独立 bundle） | `frontend/src/pixlab-workbench/**`、`vite.workbench.config.ts`、`frontend/nginx.conf` | 保留，bundle 随 `npm run build` 一起产出到 `dist/weknora-workbench/` |
| 宿主身份认证 + 免二次登录 | `internal/handler/pixlab_workbench.go`、`internal/application/service/pixlab_workbench.go` | 保留；单次 ticket + Redis 会话 + HttpOnly Cookie + CSRF |
| HMAC 认证桥 | 同上（`pixLabHTTPClient`） | 保留；`HMAC-SHA256(timestamp\nnonce\nPOST\npath\nsha256(body))` |
| 项目绑定 | `pixlab_project_bindings`（`migrations/ext/**`） | 保留，迁移迁入扩展链 |
| 用户隔离 | `sessions.user_id = <platform>:<subject>` | 保留；上游新增 `owner_auth_source` 与之并存 |
| 知识库隔离 | 受限 API 全部按绑定 `knowledge_base_id` 收敛 | 保留；新增 Wiki/图谱/文档分片受限接口 |
| 项目知识空间（PUBLIC+PROJECT 联合检索） | `pixlab_scope.go`、`pixlab_public_source.go`、`migrations/ext/**/000002_knowledge_spaces` | 保留；principal `features` 开关，未开启时保持单私有库旧行为 |
| 受限 API | `/api/v1/pixlab-workbench/projects/:project_code/**` | 保留；仍注册在全局鉴权之前 |
| PixLab 平台适配 | `X-PixLab-*`、`pixlab:`、`pixlab-workbench` channel | 保留 |
| MemoryLab 平台适配 | `X-MemoryLab-*`、`memorylab:`、`memorylab-workbench` channel、固定 `MEMORYLAB_MRA` | 保留 |
| 长连接期间的授权复核 | `session/authorization_lifetime.go` + `qa.go` | 保留，改为挂在官方 `cancelCause` 闭包上 |
| 审计归属 | `audit_logs.actor_user_id`（512） | 保留，`000135` 改造为 512 以满足宿主 principal 长度 |

## 2. 安全边界（必须持续成立）

| 边界 | 机制 | 回归验证 |
|---|---|---|
| 宿主 → WeKnora | 一次性 ticket，只能换取一次会话 | E2E：`workbench: ticket is single use` |
| 平台 → 平台 | 独立密钥/请求头/用户前缀；项目代码决定适配器 | E2E：`cross-platform ticket rejected`、`cross-platform project rejected` |
| 用户 → 用户 | 会话按 `tenant_id + pixlab_project_code + user_id` 过滤 | E2E：`cross-user session rejected` |
| 项目 → 项目 | 路径中的 `project_code` 必须等于会话 principal 的项目 | E2E：`cross-project access rejected` |
| 浏览器 → 写接口 | 必须带 `X-CSRF-Token` | E2E：`write without CSRF rejected` |
| 浏览器来源 | `Origin` 必须精确等于平台 `PUBLIC_ORIGIN` | E2E：`foreign origin rejected` |
| 宿主撤销权限 | 每次请求 + 流式期间重新校验 principal | E2E：`revoked membership rejected` |
| 普通 WeKnora 接口 | 不通过宿主网关暴露 | E2E：仅访问 `/api/v1/pixlab-workbench/*` |

## 3. 嵌入模式下的官方功能开放原则

官方新增功能默认**不自动开放**给工作台。要开放必须同时满足：

1. 存在对应的受限接口（只接受 `project_code`，不接受浏览器传入的 KB/Agent）；
2. 服务端在该接口内再次校验绑定与宿主能力（`read`/`upload`/`chat`）；
3. 前端入口用 `pixlabProject` 条件包裹，不依赖登录态推断；
4. 在 `e2e/upstream-sync/run_e2e.py` 增加正向 + 越界两类断言。

本次按该原则收敛的能力：沙箱侧栏、子 Agent 标签、会话分叉/回退、推荐问题、
助手入口、命令面板、知识库编辑弹窗、附件预览抽屉、全局设置。

## 4. 独立运行模式（非嵌入）

不带 `pixlabProject` 时，`chat/index.vue` 走官方主站路径，所有 v0.9.1 功能
（子 Agent、steering、后台任务、产物库、推荐问题、助手入口、沙箱面板）保持
可用；E2E 的 `native:` 用例验证了注册、登录、租户、知识库、手工知识、模型与
默认设置链路。

## 5. 配置矩阵

| 变量 | PixLab | MemoryLab | 说明 |
|---|---|---|---|
| `*_BRIDGE_ENABLED` | `PIXLAB_BRIDGE_ENABLED` | `MEMORYLAB_BRIDGE_ENABLED` | 关闭时该平台接口返回 404 |
| 项目代码 | 由宿主返回 | `MEMORYLAB_PROJECT_CODE`（默认 `MEMORYLAB_MRA`） | 决定使用哪个适配器 |
| 请求头前缀 | `X-PixLab` | `X-MemoryLab` | 不可复用 |
| 用户前缀 | `pixlab:` | `memorylab:` | 写入 `sessions.user_id` 与审计 |
| 会话 channel | `pixlab-workbench` | `memorylab-workbench` | 参与 QA 请求 |
| 会话 TTL | `PIXLAB_WORKBENCH_SESSION_TTL` | `MEMORYLAB_WORKBENCH_SESSION_TTL` | 秒 |
| 公共 Origin | `PIXLAB_PUBLIC_ORIGIN` | `MEMORYLAB_PUBLIC_ORIGIN` | 精确匹配，无尾斜杠 |
| 项目私有库租户 | `PIXLAB_DEFAULT_TENANT_ID` | — | 知识空间解析私有库归属（参考值 10000） |
| 公共源租户 | `PIXLAB_PUBLIC_SOURCE_TENANT_ID` | — | `0` 表示与私有库同租户 |
| 公共源共享组织 | `PIXLAB_PUBLIC_SHARE_ORG_ID` | — | 跨租户共享时的组织 ID |
| 内部网络 | `PIXLAB_DOCKER_NETWORK` | `MEMORYLAB_DOCKER_NETWORK` | Docker 覆盖文件使用 |

详见 [docs/embed-workbench/](../embed-workbench/README.md)；新宿主接入协议见
[宿主 iframe 接入指南](../embed-workbench/06-host-iframe-integration.md)。
