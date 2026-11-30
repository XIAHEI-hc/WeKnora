# 上游同步（Upstream Sync）

本目录是 WeKnora Fork 与腾讯官方上游长期同步的**唯一规范**。任何人或 Agent
在执行“把官方新版本合入魔改分支”时，按本目录执行，不要临时发挥。

## 1. 当前状态

| 项目 | 值 |
|---|---|
| Fork 仓库 | `XIAHEI-hc/WeKnora` |
| 魔改分支 | `feature/embedding` |
| 上游 | `Tencent/WeKnora` |
| 已合入版本 | **v0.9.1**（tag `71c32af92`，2026-11-24 发布） |
| 合并提交 | `1b245dee5` |
| 本次合并范围 | 883 个上游提交、3376 个文件、20 处内容冲突 |
| 升级分支 | `upgrade/v0.9.1-embedding` |
| 升级前备份 | 分支 `backup/feature-embedding-pre-v0.9.1`，tag `backup/pre-v0.9.1-20261130` |

上游 `main` 在 v0.9.1 之后还有提交（截至本次同步为 282 个），**不属于稳定版**，
不随本次合并进入魔改分支。下一次同步以新的官方 release tag 为准。

## 2. 文档索引

| 文档 | 用途 |
|---|---|
| [01-database-upgrade.md](./01-database-upgrade.md) | 迁移架构（ext 链）、升级步骤、回滚、演练结论 |
| [02-conflict-playbook.md](./02-conflict-playbook.md) | 冲突处理规则、魔改侵入点、被改造的上游文件 |
| [03-upstream-inheritance.md](./03-upstream-inheritance.md) | v0.9.1 官方能力继承清单 |
| [04-fork-capabilities.md](./04-fork-capabilities.md) | 魔改能力保留清单与验证点 |
| [05-verification.md](./05-verification.md) | 测试与验收报告（含命令、结果、已知限制） |
| [06-agent-runbook.md](./06-agent-runbook.md) | Agent 执行规范（可重复、可审计） |
| [07-v0.9.1-merge-report.md](./07-v0.9.1-merge-report.md) | 本次冲突解决与架构调整报告 |

## 3. 标准同步流程

```text
0. 前置：确认官方最新正式版本（GitHub Releases，排除 draft/prerelease）
1. 备份：为当前魔改分支打备份分支 + 注释 tag，并确认工作区干净
2. 拉取：git fetch upstream <tag>，核对 tag 指向的提交
3. 预检：对比“双方都改过”的文件（见第 4 节命令），估算冲突面
4. 合并：在新分支 upgrade/<version>-embedding 上 merge --no-commit
5. 解冲突：按 02 的规则，以官方架构为基础重新适配魔改，禁止整侧取舍
6. 迁移：核对上游新增 migration 编号是否与 migrations/ext 冲突（ext 链不应冲突）
7. 构建：后端 go build、前端 type-check + 两种 bundle 构建
8. 测试：数据库迁移测试（含 PG 演练）、handler/service 单测、E2E 三模式
9. 文档：更新 03/04/05/07 与 docs/embed-workbench（若接口有变化）
10. 提交：一个语义清晰的 merge commit，逐条记录冲突决策
11. 推送：推送升级分支 + 备份 tag，创建合并 PR，不直接改生产分支
12. 发布：由人评审 PR；生产环境升级前必须先跑数据库升级演练
```

## 4. 预检命令

```bash
# 双方都改过的文件：真正的冲突风险面
git diff --name-only <base>..feature/embedding > /tmp/fork.txt
git diff --name-only <base>..<tag>            > /tmp/up.txt
comm -12 <(sort /tmp/fork.txt) <(sort /tmp/up.txt)

# 上游新增的迁移编号（与 migrations/ext 比对，正常不应有交集）
git ls-tree --name-only <tag> migrations/versioned/ | tail
git ls-tree --name-only <tag> migrations/sqlite/    | tail
```

## 5. 不可违反的约束

1. 不删除官方功能来保住魔改；以官方新架构为准，把魔改重新实现成扩展。
2. 不整侧 `checkout --ours/--theirs` 解决语义冲突（构建产物级文件如 Dockerfile
   只有在确认上游已完全覆盖魔改诉求时才可整取，并要在报告里说明）。
3. 魔改 schema 只能进 `migrations/ext/**`，不得再占用上游的编号空间。
4. 不改动上游 migration 内容，除非它会在已有数据上失败；这类改动必须登记在
   [02-conflict-playbook.md](./02-conflict-playbook.md) 的“已改造上游迁移”表里。
5. 不通过删库、清空配置、关闭权限校验来“通过”测试。
6. 生产分支与生产环境不在同步流程内，只产出升级分支与 PR。
