# 文档原位更新（文档更新能力）

本文件描述 WeKnora 多平台原生工作台在 iframe 嵌入模式下开放的“已有文档内容更新”能力。
它不是 PixLab 专属功能：嵌入接口、权限模型、冲突检测和审计记录都属于通用的多平台
Embedding 扩展体系，PixLab 与 MemoryLab 共用同一套实现，未来宿主平台按同样的方式接入。
iframe 握手、同源代理与宿主后端的通用接入步骤见
[宿主 iframe 接入指南](./06-host-iframe-integration.md)，本文只讲更新能力本身。

## 1. 目标与范围

| 需求 | 实现方式 | 证据 |
|---|---|---|
| F01 单文件原位更新 | 复用官方 `ReplaceKnowledgeFile()`；保留 `knowledge_id`、目录、标签、业务关联，替换文件内容/Hash/大小/更新时间后自动重新解析 | `internal/application/service/knowledge_replace.go`（官方）、`internal/application/service/document_replace.go`（新增薄封装） |
| F02 批量上传与增量更新 | 新增上传前冲突预检接口，按“知识库 + 相对路径 + 文件名 + 内容 Hash”分类为新增 / 原位更新 / 未变化 / 需确认 | `DocumentReplaceService.PlanUploads`、`DocumentUploadPlanDialog.vue` |
| F03 更新过程与状态 | 复用现有上传任务面板与文档处理轨迹（等待 / 上传中 / 保存中 / 解析中 / 可检索 / 失败），失败可重试 | `stores/uploadQueue.ts`、`UploadTasksPanel.vue`、`knowledge-processing-timeline.vue` |
| F04 更新记录 | 写入 `audit_logs`（动作 `knowledge.file_replaced`），记录时间、操作者、宿主平台、项目、新旧 Hash 与大小、结果 | `DocumentReplaceService.record`、`GET .../documents/:id/updates` |

本阶段**不包含**历史文件保存、版本预览和回滚。文档 ID 不变只说明是“原位更新”，不等于
拥有版本历史；真正的版本回滚需要独立的版本管理模块（文件版本表、保留策略、回滚状态机），
不能靠 `knowledge_id` 不变来宣称已实现。

## 2. 复用的官方实现

WeKnora 官方 `knowledgeService.ReplaceKnowledgeFile` 已经实现了完整的替换语义，本项目
**没有**另写解析、切分、向量化或知识图谱逻辑，只在其外层增加了与嵌入体系相关的三件事：

1. 同一文档的更新串行化；
2. 可选的“期望文件哈希”前置条件；
3. 更新审计记录。

官方方法的既有保证（本项目直接继承，未做修改）：

- 先落新文件 → 摘除旧文件的在途解析任务 → 单条 UPDATE 把行指向新文件并置 `pending` →
  `reparseKnowledge(tasksDequeued=true)` 同步清理旧 chunk / 向量 / 图片 / 图谱并重新入队 →
  成功后才删除旧文件；
- 步骤 3 失败时丢弃新文件；步骤 4 失败时恢复原 source 列并标记 `failed`，绝不会留下
  “行指向已删除文件”的状态；
- 解析 attempt 递增 + 取消旧任务，旧解析结果不会覆盖新文件内容；
- 内容完全一致（同 Hash、同文件名、同目录）时不重新解析。

## 3. 权限模型

### 3.1 capability

| capability | 含义 | 由谁授予 |
|---|---|---|
| `read` | 进入项目工作台、读取绑定知识库 | 宿主 |
| `upload` | 向绑定知识库新增文档、重试本人文档 | 宿主 |
| `chat` | 项目内问答 | 宿主 |
| `document:update` | **更新他人上传的文档**（覆盖其文件、清理其索引） | 宿主，需显式授予 |

规则：

- **具有上传权限不代表必然具有覆盖他人文档的权限**。仅持 `upload` 时只能更新自己上传的
  文档；更新他人文档必须同时具备 `document:update`。
- 宿主未下发 `document:update` 时系统按“旧行为”运行，不会因为升级而突然放开覆盖能力。
- capability 由宿主在 ticket 兑换和 principal 复核响应中给出，WeKnora 不做本地提升。

### 3.2 文档归属

工作台上传/更新文档时写入两组元数据（新的中性键优先，旧键保留兼容）：

| 键 | 说明 |
|---|---|
| `workbench_project_code` / `workbench_uploader_user_id` | 中性键，所有宿主通用 |
| `pixlab_project_code` / `pixlab_uploader_user_id` | 首个实现的兼容键，仍写入并仍可读取 |
| `workbench_source` | 宿主平台标识（`pixlab` / `memorylab` / …） |
| `workbench_original_uploader_user_id` | 被他人接管更新前的原始上传者，可追溯 |
| `workbench_file_replaced_at` | 最近一次更新提交时间 |

### 3.3 服务端校验顺序

嵌入接口按以下顺序拒绝，且**全部由服务端判定**：

1. Origin 校验（同源白名单）；
2. HttpOnly Cookie 会话 + CSRF；
3. 宿主 principal 复核（含 `permission_version`、`binding_revision`）；
4. `upload` capability；
5. 文档必须属于本项目绑定的知识库，否则 **404 `DOCUMENT_NOT_FOUND`**（不泄露存在性）；
6. 文档类型必须是 `file`、不能处于 `deleting`；
7. 归属或 `document:update` 授权，否则 **403 `DOCUMENT_UPDATE_FORBIDDEN`**；
8. 文件名 / 大小 / JSON 内容 / 存储引擎等业务校验；
9. 每文档更新锁与可选的前置哈希。

浏览器无法通过项目路径读写其他项目、其他知识库或其他平台的文档；普通 WeKnora
`/api/v1/*` 管理接口不通过宿主网关暴露，因此也不能被用来绕过上述校验。

## 4. 接口

### 4.1 嵌入接口（workbench）

| 方法 | 路径 | 作用 |
|---|---|---|
| POST | `/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/replace-file` | 原位更新源文件 |
| POST | `/api/v1/pixlab-workbench/projects/:project_code/documents/upload-plan` | 上传前冲突预检 |
| GET | `/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/updates?limit=` | 该文档的更新记录 |

`replace-file` 为 `multipart/form-data`：

| 字段 | 必填 | 说明 |
|---|---|---|
| `file` | 是 | 新版文件 |
| `fileName` | 否 | 新的相对路径；缺省按“原目录 + 新文件名”保留目录、跟随新文件类型 |
| `metadata` | 否 | 字符串映射，合并进现有元数据；宿主控制键随后被服务端覆盖 |
| `expected_file_hash` | 否 | 打开更新弹窗时看到的文件 Hash；不一致时返回 409 |

成功响应：

```json
{
  "data": {
    "changed": true,
    "previous_file_hash": "…",
    "document": { "id": "…", "file_name": "…", "file_hash": "…", "parse_status": "pending", "can_update": true }
  }
}
```

文档 DTO 新增字段：`file_hash`、`can_update`（服务端给出的逐文档更新权限）。

错误码：

| HTTP | code | 场景 |
|---|---|---|
| 403 | `DOCUMENT_UPDATE_FORBIDDEN` | 仅 `upload`，且更新他人文档 |
| 404 | `DOCUMENT_NOT_FOUND` | 文档不存在或不在本项目绑定知识库 |
| 409 | `UPDATE_IN_PROGRESS` | 同一文档已有更新在执行 |
| 409 | `UPDATE_CONFLICT` | `expected_file_hash` 与当前文件不一致 |
| 413 / 400 | `FILE_TOO_LARGE` / `UNSUPPORTED_FILE` / `INVALID_FILE_NAME` | 文件校验失败 |

`upload-plan` 请求体：

```json
{
  "files": [
    { "client_id": "0", "relative_path": "specs/api.md", "size": 1024, "content_hash": "<md5>" }
  ]
}
```

`content_hash` 由浏览器用与服务端一致的 MD5 计算（`frontend/src/utils/md5.ts`，分块读取，
不占满内存）。响应：

```json
{
  "data": {
    "items": [
      { "client_id": "0", "action": "unchanged", "verification": "hash", "size_matches": true, "document": { "id": "…" } },
      { "client_id": "1", "action": "replace", "verification": "hash", "document": { "id": "…" }, "can_replace": true },
      { "client_id": "2", "action": "create", "verification": "no_match" },
      { "client_id": "3", "action": "ambiguous", "reason": "multiple_documents_match", "candidates": [ … ] }
    ],
    "counts": { "create": 1, "replace": 1, "unchanged": 1, "ambiguous": 1 },
    "document_update_granted": false
  }
}
```

分类规则：

| 条件 | 动作 |
|---|---|
| 同目录 + 同文件名 + 同 Hash | `unchanged`（不上传、不解析） |
| 同目录 + 同文件名 + 不同 Hash | `replace`（原位更新） |
| 同目录同名文档多于一个 | `ambiguous`（必须由用户选择目标，禁止静默覆盖） |
| 仅大小写不同的同名文档 | `ambiguous`（`case_insensitive_name_match`） |
| 无匹配 | `create` |

`verification` 说明判定依据：`hash`（哈希一致）、`hash_missing`（浏览器无法计算哈希，按更新
处理并在服务端再比对）、`hash_size_conflict`（哈希相同但大小不同，按更新处理）、`no_match`。

### 4.2 原生 WeKnora 接口

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/v1/knowledge/:id/replace-file` | 与嵌入接口共用同一个 `DocumentReplaceService` |
| POST | `/api/v1/knowledge-bases/:id/knowledge/upload-plan` | 同一套预检逻辑 |

原生模式保留官方语义：内容完全一致时返回 **409 `duplicate_file`** 并带回已存在文档；嵌入
模式则返回 200 + `changed:false`，因为更新弹窗必须可以安全重试。两种行为由
`TreatUnchangedAsSuccess` 参数选择，底层替换逻辑只有一份。

## 5. 一致性、并发与失败恢复

| 风险 | 处理 |
|---|---|
| 同一文档并发更新 | 每文档更新锁：Redis `SET NX PX 90s`（多实例）+ 进程内互斥（单实例/Redis 故障回退）。占用时返回 409 `UPDATE_IN_PROGRESS`，可重试 |
| 覆盖他人刚落地的更新 | 可选 `expected_file_hash` 前置条件，不一致返回 409 `UPDATE_CONFLICT` |
| 重复提交同一文件 | Hash + 名称 + 目录一致时官方方法不重新解析；嵌入接口返回 `changed:false`，可安全重放 |
| 旧解析任务覆盖新结果 | 官方方法在切换文件前摘除旧任务，并递增解析 attempt，旧 worker 的结果被判定为过期 |
| 旧索引继续参与检索 | 官方方法在 `tasksDequeued=true` 路径同步清理旧 chunk / 向量 / 图片 / 图谱，再入队新解析 |
| 文件已换但解析失败 | 行被标记 `failed` 并保留错误信息，工作台展示原因并允许“重试”（重新解析同一文件）；不会回退到旧文件 |
| 更新失败后恢复 | 官方补偿逻辑丢弃新文件并恢复原 source 列；只在确认行未指向新文件时才删除新文件 |
| 历史对话引用 | 引用按 `knowledge_id` + `chunk_id` 记录；更新后旧 chunk 被清理，旧引用打开时按现有 chunk 规则降级，不会返回新文件内容冒充旧引用 |
| 跨用户/项目/平台越权 | 绑定知识库校验 + 逐文档归属/授权 + 宿主 capability；跨项目返回 404 |
| 更新期间检索一致性 | 文件替换后行立即 `pending` 且旧索引已清理，检索不会混用新旧索引 |

## 6. 前端流程

- **入口**：文档卡片、列表行的操作菜单新增“更新文档”。是否显示由服务端 `can_update`
  决定（原生模式回退为知识库编辑权限）。
- **单文件更新弹窗**：拖拽或选择新版文件，显示当前文件信息与旧 Hash；提交时带上
  `expected_file_hash`；上传进度、失败原因、重试、处理轨迹入口、更新记录都在同一弹窗内。
- **批量上传冲突确认**：选择多个文件后先做本地 MD5 → 调用 `upload-plan`；只有存在
  `replace` / `unchanged` / `ambiguous` 时才弹出确认框（全部为新增时保持原有一步上传）。
  未变化文件默认不勾选；歧义文件必须选择目标文档，未选择即跳过，绝不静默覆盖。
- **状态展示**：确认后的新增与更新进入同一个上传任务面板，复用等待 / 上传中 / 保存中 /
  解析中 / 可检索 / 失败阶段与“重试失败项”。
- **失败提示**：`UPDATE_CONFLICT`、`UPDATE_IN_PROGRESS` 有独立文案；其他错误直接展示服务端
  消息。

## 7. 数据库迁移

本阶段**不需要数据库迁移**：

- 更新记录写入现有 `audit_logs`（`action = knowledge.file_replaced`，`scope_type =
  knowledge_base`，`scope_id = <kb>`，`target_id = <knowledge>`，`details` 保存新旧 Hash/大小、
  宿主、项目、结果）；
- 宿主归属写入文档现有 `metadata` JSON；
- 未新增表、未修改列，降低与官方后续合并的冲突面。

## 8. 验收

自动化：

```bash
# Go：共享替换服务与工作台处理器
docker exec -w /src wk-go go test -count=1 ./internal/application/service/ -run TestDocumentReplace
docker exec -w /src wk-go go test -count=1 ./internal/handler/ -run TestPixLabWorkbench

# 前端：MD5、冲突确认逻辑、i18n
cd frontend && npx tsx --test src/utils/md5.test.ts src/views/knowledge/documentUpdate.test.ts
npm run check-i18n

# 三模式端到端（含更新、冲突预检、越权、审计）
cd e2e/upstream-sync && python run_e2e.py
```

端到端必须同时包含：

| 类型 | 断言 |
|---|---|
| 正向 | 更新后文档 ID 不变、Hash/大小更新、`parse_status` 回到 pending/completed |
| 正向 | 内容未变化时重复提交不重新解析（`changed:false`） |
| 正向 | 宿主授予 `document:update` 后可以更新他人文档 |
| 正向 | 审计记录包含宿主、项目、新旧 Hash |
| 反向 | 仅 `upload` 的用户更新他人文档返回 403 |
| 反向 | 过期 `expected_file_hash` 返回 409 |
| 反向 | 用 PixLab 项目路径更新 MemoryLab 绑定知识库的文档返回 404 |
| 反向 | 缺少 CSRF / 外来 Origin 的更新请求被拒绝 |

手工：在嵌入 iframe 中上传 A 文件 → 用同名不同内容文件触发“原位更新” → 确认列表只有一条
文档、处理轨迹出现新一轮解析、问答能引用新内容；再用另一个项目成员账号确认看不到
“更新文档”入口（未授予 `document:update` 且不是上传者）。
