# Agent 执行规范（上游同步）

本文件是给未来执行同步的 Agent 的**操作契约**。目标：同一份流程可以重复执行，
结果可审计，不依赖上一次的临时判断。

## 1. 允许与禁止

| 允许 | 禁止 |
|---|---|
| 在 `main` 上合并上游，或临时建 `sync/<version>` 分支并以 `main` 为 base 提 PR | 直接修改或强推长期分支而不经构建/测试 |
| 修改 `migrations/ext/**`、`docs/upstream-sync/**`、`e2e/**` | 修改生产 `.env`、删除 volume、清空数据库 |
| 以官方实现替换被上游超越的魔改实现（须登记） | 为通过测试而关闭鉴权/CSRF/隔离、跳过测试 |
| 在容器内执行构建与测试 | 在宿主机安装或升级全局工具链（除非用户明确要求） |
| 推送 `main`、备份 tag、创建临时评审 PR | 合并未验收的 PR、触发生产部署 |

## 2. 阶段与检查点

每个阶段结束必须产出可核对的结果；检查点不通过就停下来，不要带病前进。

```text
P0 版本核实
   - GitHub Releases 取最新非 draft、非 prerelease 的 tag
   - git ls-remote 核对 tag 指向的提交
   - 产出：目标版本号 + commit id

P1 备份
   - 确认工作区干净（git status --porcelain 为空）
   - 为当前 main 打注释 tag：backup/pre-<version>-<date>
   - 产出：备份 tag

P2 预检
   - 计算“双方都改过”的文件集合
   - 检查 migrations/versioned 与 migrations/sqlite 的编号是否与 migrations/ext 冲突
   - 产出：风险文件清单（写入 07 报告）

P3 合并
   - git merge --no-commit --no-ff <tag>
   - 记录冲突文件与每个文件的 hunk 数
   - 产出：冲突清单

P4 解冲突（逐文件）
   - 官方为基，魔改重新表达
   - 每解决一个文件，立即 git add
   - 产出：每个文件的决策理由（提交信息里逐条写）

P5 迁移
   - 魔改 schema 只进 migrations/ext
   - 若上游占用了魔改曾用的编号，实现/复用旧库回退逻辑
   - 产出：迁移编号对照表

P6 构建
   - go build ./... ；npm run type-check ；npm run build（主 + workbench）
   - 产出：三条命令的退出码

P7 测试
   - go test ./internal/database/（含 PG 演练）
   - go test ./internal/handler/ ./internal/application/service/ ./internal/types/
   - e2e/upstream-sync/run_e2e.py
   - 产出：通过数/总数 + 失败项

P8 文档
   - 更新 03（官方继承）、04（魔改保留）、05（验收）、07（本次报告）
   - 产出：文档 diff

P9 交付
   - 一个 merge commit（信息含冲突决策摘要）
   - git push origin main 与备份 tag
   - 可选：需要评审时用临时 sync/<version> 分支提 PR（base=main），合并后立即删除
   - 产出：main 的新头部（或 PR 链接）
```

## 3. 失败处理

| 情况 | 处理 |
|---|---|
| 构建失败 | 修复后重跑 P6；不得注释掉代码或加 build tag 绕过 |
| 迁移演练失败 | 停止，检查是否破坏已有数据；修复迁移或回退方案后再继续 |
| E2E 失败 | 判定是实现缺陷还是测试环境限制；实现缺陷必须修，环境限制要在 05 里写明并给出替代验证 |
| 上游 tag 与 main 不一致 | 以 tag 为准；main 上的未发布提交不合并 |
| 发现魔改能力与官方实现重复 | 优先官方实现，删除魔改重复代码，并更新 04 清单 |

## 4. 提交信息模板

```text
merge: upgrade to Tencent WeKnora <version> and keep host-bridge embedding

Merges <version> (<N> commits since <base>) into main.

Conflict resolution (<M> content conflicts)
- <file>: <官方带来的变化> + <魔改如何重新表达>

Database
- <迁移编号/扩展链变化>

Tests
- <新增/修改的测试与命令>

Verified: <命令与结果>
```

## 5. 判定“完成”的标准

1. P0–P9 全部检查点通过，且产出物齐备；
2. `docs/upstream-sync/05-verification.md` 的数字与实际命令输出一致；
3. `main` 上 `git log` 只有一个语义完整的 merge commit（允许后续 fixup 提交，
   但每个都要说明原因）；
4. 若使用了临时评审分支，已在合并后删除，仓库仍只有一个分支；
5. 生产环境未被改动，备份 tag 存在且指向合并前头部。
