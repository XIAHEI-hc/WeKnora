# 数据库升级与回滚

## 1. 迁移架构

WeKnora 有两条上游迁移链，都用 golang-migrate，版本记录在同一张
`schema_migrations`（version + dirty，无校验和）：

| 链 | 目录 | 部署形态 |
|---|---|---|
| PostgreSQL | `migrations/versioned/` | docker compose / k8s 标准部署 |
| SQLite（Lite） | `migrations/sqlite/` | 桌面 Lite、单机跑 |

魔改 schema **不再写入这两条链**，而是放在独立的扩展链：

| 链 | 目录 | 版本表 |
|---|---|---|
| PostgreSQL 扩展 | `migrations/ext/versioned/` | `schema_migrations_ext` |
| SQLite 扩展 | `migrations/ext/sqlite/` | `schema_migrations_ext` |

扩展链只包含魔改自有对象（当前为 `pixlab_project_bindings` 与
`sessions.pixlab_project_code`），并**总在上游链到达头部之后执行**：
`internal/database/migration_ext.go`。

### 为什么必须分离

v0.9.1 之前，魔改把工作台 schema 追加进上游链，占用了 `000115/000116`
（PostgreSQL）和 `000034/000035`（SQLite）。上游随后把同样的编号用于：

| 编号 | 上游内容 | 被跳过后的后果 |
|---|---|---|
| PG 000115 | `pg_search` / `vector` 扩展版本升级 | ParadeDB 目录与镜像版本不一致，调用扩展函数时可能整库崩溃 |
| PG 000116 | 把 `allowed_tools = []` 的 smart-reasoning Agent 写回默认工具 | Agent 升级后失去全部工具 |
| SQLite 000034 | `mcp_services.usage_instructions` + `mcp_metadata` 表 | MCP 工具目录不可用 |
| SQLite 000035 | 同 PG 000116 的 SQLite 版本 | 同上 |

因为 golang-migrate 只按版本号判断“是否已执行”，旧魔改库会把这些迁移**当成
已执行而永久跳过**，且没有任何报错。扩展链 + 版本回退修复了这一点。

## 2. 旧库升级的自动处理

`adoptForkLegacyVersions`（`internal/database/migration_ext.go`）在上游链
`Up()` 之前运行，逻辑如下：

```text
当前版本 ∈ {PG 115,116} 或 {SQLite 34,35} ？
  ├─ 否 → 正常迁移
  └─ 是 → 检查 pixlab_project_bindings 是否存在
        ├─ 不存在 → 该库只是恰好停在这个版本（上游库/测试库），不回退，正常迁移
        └─ 存在   → 判定为旧魔改库：
                   1. 扩展链版本表写入 1（现有魔改 schema 视为已应用，不重建）
                   2. 主链 Force 回退到 114（PG）/ 33（SQLite）
                   3. Up() 重放 115..137 / 34..53，再执行扩展链
```

判定同时看“版本号 + 魔改表是否存在”，避免把恰好停留在 115/116 的上游库
（测试、灰度机）误判成旧魔改库并触发重复 DDL。

## 3. 被改造的上游迁移

| 文件 | 改动 | 原因 |
|---|---|---|
| `migrations/versioned/000135_audit_log_actor_width.up.sql` | `VARCHAR(64)` → `VARCHAR(512)` | 宿主编排的 principal 形如 `memorylab:<宿主用户ID>`，长度不受 64 约束；上游 `ALTER` 无 `USING`，只要旧库里存在超过 64 字符的行，升级就会在 135 处失败并把库置为 dirty。放宽到 512 是上游修复（#4829）的超集，且不会收窄已有列 |

该改动必须长期保留；上游若某天修改 000135，同步时按
[02-conflict-playbook.md](./02-conflict-playbook.md) 的规则重新评估。

## 4. 升级步骤（生产）

> 以下步骤假设从 v0.8.2/旧魔改版本升级到含本合并的版本。

```bash
# 1. 停写：停 app（保留 pg/redis/minio/docreader）
docker compose stop app frontend

# 2. 备份数据库（必须，且验证备份可读）
docker compose exec -T postgres pg_dump -U postgres -Fc WeKnora > weknora-$(date +%F-%H%M).dump
docker compose exec -T postgres pg_restore -l /dev/stdin < weknora-$(date +%F-%H%M).dump | head

# 3. 记录当前版本基线
docker compose exec -T postgres psql -U postgres -d WeKnora -tAc "SELECT version, dirty FROM schema_migrations"
docker compose exec -T postgres psql -U postgres -d WeKnora -tAc \
  "SELECT to_regclass('pixlab_project_bindings'), (SELECT count(*) FROM audit_logs)"

# 4. 启动新版本（AUTO_MIGRATE=true, AUTO_RECOVER_DIRTY=true）
docker compose up -d app

# 5. 核对迁移结果
docker compose exec -T postgres psql -U postgres -d WeKnora -tAc "SELECT version, dirty FROM schema_migrations"        # 期望 137 / f
docker compose exec -T postgres psql -U postgres -d WeKnora -tAc "SELECT version, dirty FROM schema_migrations_ext"    # 期望 1 / f
docker compose exec -T postgres psql -U postgres -d WeKnora -tAc \
  "SELECT count(*) FROM pixlab_project_bindings; SELECT character_maximum_length FROM information_schema.columns
   WHERE table_name='audit_logs' AND column_name='actor_user_id'"                                                       # 数据仍在，宽度 512

# 6. 启动前端并做冒烟
docker compose up -d frontend
```

启动日志里应出现一行 WARNING 说明“检测到旧魔改库并回退到 114/33”，这属于预期。

## 5. 回滚

### 5.1 回滚应用（不回收 schema）

```bash
docker compose stop app
# 把 app/frontend 镜像标签改回升级前的 digest（见 07 报告的镜像表）
docker compose up -d app frontend
```

旧版本代码只认识 `schema_migrations`，多出来的 `schema_migrations_ext` 表与
`sessions.pixlab_project_code` 列对旧代码是**无害的**（旧代码不查询它们）。
因此“先回滚应用、后处理数据库”是安全顺序。

### 5.2 回滚魔改 schema（保留上游 schema）

```bash
# 仅回退扩展链（删除 pixlab_project_bindings 与 sessions.pixlab_project_code）
docker run --rm --network <compose网络> -v $PWD/migrations:/migrations \
  migrate/migrate -path /migrations/ext/versioned \
  -database "postgres://.../WeKnora?sslmode=disable&x-migrations-table=schema_migrations_ext" down 1
```

上游链保持 137 不回退：v0.9.1 的上游迁移没有破坏性 down（唯一有损的是
000135 的 down，会把列收窄回 36 并截断）。

### 5.3 全量回滚（灾难恢复）

用第 4 节的 dump 恢复，并同时回滚镜像。**不要在未恢复数据库的情况下把主链
`force` 到低版本**：`migrate force` 只改版本号，不撤销 DDL，会造成 schema 与
版本号不一致。

## 6. 演练结论（本次实测）

在 `paradedb/paradedb:v0.22.6-pg17` 与部署同款 `v0.25.11-pg17`（pg_search 0.25.11 /
vector 0.8.4）上分别跑过，两套镜像均 7/7 通过：

| 场景 | 结果 |
|---|---|
| 全新库 PostgreSQL `0 → 137` + ext `0 → 1` | 通过 |
| 旧魔改库 `116`（含 90 字符 actor principal、绑定、会话、空工具 Agent）升级 | 回退 114 → 重放到 137，数据保留，Agent 工具被正确写回，列宽 512 |
| 旧魔改库 SQLite `35` 升级 | 回退 33 → 重放到 53，`mcp_metadata` 与 `usage_instructions` 被补上 |
| 恰好停在 `35/116` 但无魔改表的上游库 | 不回退，正常升级（有单测守护） |
| 扩展链 `down 1` | 删除魔改对象，上游 `schema_migrations` 保持 137 |
| 扩展链重复执行 | 幂等（`ErrNoChange`） |

对应测试：

```bash
go test ./internal/database/ -run TestSQLiteForkLegacyUpgradeReplaysConsumedUpstreamMigrations
WEKNORA_MIGRATION_TEST_POSTGRES_DSN=postgres://... go test ./internal/database/ \
  -run TestPostgresForkLegacyUpgradeReplaysConsumedUpstreamMigrations
```
