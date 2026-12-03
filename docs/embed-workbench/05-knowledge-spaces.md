# 项目知识空间：WeKnora 侧实现

PixLab 项目工作台在原有「单项目私有库」之上增加「组织维护、按项目授权的公共库」。
一个项目的一次提问会同时检索：

- `PROJECT`：项目绑定私有库（唯一可写目标，`pixlab_project_bindings.knowledge_base_id`）。
- `PUBLIC`：PixLab 公共目录授权给该项目的逻辑源（`source_ref`），经本仓
  `pixlab_public_source_bindings` 映射到物理知识库，项目只读。

PixLab 是项目、成员、公共目录、项目授权与 `scope_revision` 的业务权威；WeKnora 是物理库、
文档、索引、检索、答案与引用的权威。浏览器从不传物理 KB/tenant。

## 1. 数据

扩展迁移：`migrations/ext/{versioned,sqlite}/000002_knowledge_spaces.{up,down}.sql`
（上游链 137 之后由启动时的扩展迁移链自动应用，`schema_migrations_ext=2`）。

- `pixlab_public_source_bindings`：`source_ref` → 宿主/组织/tenant/物理 KB/共享状态/revision。
- `answer_source_lineage`：每条答案生成时实际使用的来源集合（含工具/历史依赖）、
  `scope_revision`、失败源；用于历史/引用重鉴权与「撤权后收起」。

## 2. 内部背通道（PixLab → WeKnora）

路由：`/api/v1/pixlab-workbench/internal/...`，注册在全局 JWT/API-key 中间件之前，
不使用工作台 Cookie/CSRF，仅用共享密钥 HMAC：

`X-PixLab-Key-Id`、`X-PixLab-Timestamp`（±60s）、`X-PixLab-Nonce`（Redis 防重放）、
`X-PixLab-Signature`；签名串 `timestamp\nnonce\nMETHOD\nrequest.url.path\nsha256(body)`。
成功响应为纯 JSON；失败为 4xx/5xx + `{"error","code","request_id"}`。

| 方法/路径 | 作用 |
|---|---|
| `POST /project-spaces` | 按 `project_code` 幂等创建/认领项目私有库与绑定（预生成 KB ID，并发收敛为同一个库） |
| `POST /public-sources` | 按 `source_ref` 幂等创建/认领公共库；同租户或跨租户组织共享（viewer） |
| `GET /public-sources/:ref/summary` | 文档/解析统计 |
| `GET/POST /public-sources/:ref/documents` | 公共文档列表 / 上传（服务主体 `pixlab:public-maintainer`） |
| `POST /public-sources/:ref/documents/:id/replace-file` | 原位更新（复用 `DocumentReplaceService`） |
| `GET /public-sources/:ref/documents/:id/status` | 解析状态/版本 |
| `GET /public-sources/:ref/documents/:id/preview` | 受控原文流 |

新建知识库必须写入租户默认 `EmbeddingModelID`/`SummaryModelID`（`types.PickDefaultModel`）
与切片默认（512/50），否则文档解析会失败；幂等/重试路径会为旧库补齐（repair）。

### 2.1 宿主侧的 principal 契约

联合检索不需要新增 iframe 消息，也不新增浏览器接口路径；宿主只需在 ticket 兑换和
principal 复核响应里如实返回范围字段：

| 字段 | 必填 | 作用 |
|---|---|---|
| `features` | 启用时必填 | 必须包含 `public_project_knowledge`，否则即使带了 `public_sources` 也按单库旧行为 |
| `scope_revision` | 建议 | 范围版本；用于流式取消与续流拒绝 |
| `public_sources` | 建议 | 授权给该项目的公共源，字符串或 `{source_ref,label,revision}` |
| `organization_id` | 共享时需要 | 公共库所属组织，参与跨租户共享判定 |
| `host` | 建议 | 宿主标识，写入 lineage 与审计 |
| `unavailable_public_sources` | 可选 | 已授权但暂不可用的源，用于 `partial` 覆盖状态 |

旧宿主不返回这些字段时行为完全不变（只有 `PROJECT`），因此可以分两步升级：先部署
WeKnora 侧，再逐步给宿主加字段。字段语义与完整示例见
[宿主 iframe 接入指南](./06-host-iframe-integration.md)第 6.3 节。

## 3. 工作台语义

- `GET /context` 增加 `scope_revision`、`sources[]`（PROJECT 在前、PUBLIC 在后，含 `ref/kind/label/knowledge_base_id/writable/document_count/status`）、
  `coverage{status: ready|partial|unconfigured, failed_sources[]}`、`features[]`。
- `POST /sessions/:id/answers`：请求体只接受 `query/reasoning_effort/disable_title/mode(quick|agent)`；
  客户端传入的 `knowledge_base_ids/agent_id/scope_*` 一律忽略。服务端解析 scope，把
  「私有库 + 可用公共库」作为 `KnowledgeBaseIDs` 与 `AllowedKnowledgeBaseIDs`，服务层在
  Agent/KBSelectionMode=all/工具检索解析之后强制取交集；空集合不检索（不回退默认库）。
- 引用：每个 citation 带 `source_kind/source_ref/source_label/knowledge_base_id`；
  消息带 `visibility/sources_used/coverage/failed_sources/no_match`。
- 历史/原文/片段：每次读取按当前 scope 重鉴权；撤权后旧答案整体收起
  （`content=null, citations=[], visibility=redacted_scope_changed`），标题回落到「已收起的历史对话」。
- 流：生成期间每 2s 复核 principal；`scope_revision` 变化 → 取消生成并记录；
  `continue-stream` 在 revision 变化或引用 lineage 已收起时返回 409 `SCOPE_CHANGED`。
- 下一轮历史上下文不包含已收起答案（`excluded_history_message_ids`）。
- Project 文档列表/上传/替换/预览仍严格固定到私有库。

## 4. 测试

```bash
docker exec -w /src wk-go go build ./...
docker exec -w /src wk-go go test ./internal/handler ./internal/application/service ./internal/database \
  -run 'PixLab|Scope|KnowledgeSpace|PublicSource|MigrationExt' -count=1
# 前端（workbench）
cd frontend && node_modules/.bin/tsx --test src/pixlab-workbench/*.test.ts
```

覆盖：scope（same-tenant / cross-tenant share / not-shared / archived / mapping-missing / feature-off / 去重 / 文档计数）、
ChatAnswer 联合注入与客户端越权字段忽略、引用标注、lineage 重鉴权、旧消息保守收起、续流拒绝、
HMAC（好/坏签名/过期/重放/未配置）、provision 幂等与修复、迁移 up/down、前端范围栏/引用徽章/redacted 占位。

## 5. 部署与回滚

- 部署：构建二进制与当前 `migrations/` 同源镜像，重建 app；`AUTO_MIGRATE=true` 时自动执行扩展迁移。
  可用 `scripts/build_knowledge_spaces_image.sh` 一次性完成：它从当前树构建二进制，并用当前
  `migrations/` 覆盖基础镜像里的旧副本。基础镜像自带的 migrations 过期时，扩展链 `000002`
  会被静默跳过、新表不会出现，启动日志也不会报错——这正是该脚本存在的原因。成功标志是启动
  日志出现 `Fork extension migrations are up to date (version: 2)`。
- 配置：`PIXLAB_DEFAULT_TENANT_ID`(10000)、`PIXLAB_PUBLIC_SOURCE_TENANT_ID`(0=同租户)、
  `PIXLAB_PUBLIC_SHARE_ORG_ID`、`PIXLAB_PUBLIC_ORIGIN`。
- 回滚：**能力开关回滚**。PixLab 关闭 `PUBLIC_PROJECT_KNOWLEDGE_ENABLED` 后 principal 不再携带
  `features/public_sources`，WeKnora 回到单库旧行为；不执行二进制降级回滚（旧二进制不认识
  lineage，可能回传联合模式正文）。新增表/文档/授权保留，恢复开关即恢复联合问答。
