# WeKnora 原生工作台嵌入文档

本目录描述的是 WeKnora 面向多个业务平台的“受限原生项目工作台”集成方式。它不是
PixLab 专属功能，也不是把一个公开聊天 Widget 复制到不同系统中。每个宿主平台使用
自己的身份、权限和安全桥，WeKnora 再按服务端项目绑定选择该平台获准使用的知识库与
Agent。

## 阅读顺序

| 文档 | 适用场景 |
|---|---|
| [多平台嵌入架构](./03-multi-platform-embedding.md) | 先理解宿主、项目、知识库、用户命名空间和安全边界 |
| [宿主 iframe 接入指南](./06-host-iframe-integration.md) | **新平台接入必读**：同源代理、postMessage 握手、宿主要实现的两个 HMAC 端点、验收清单 |
| [原生项目工作台能力矩阵](./02-native-project-capabilities.md) | 确认复用的 WeKnora 原生页面、受限 API 和已知限制 |
| [项目知识空间](./05-knowledge-spaces.md) | 项目私有库 + 组织公共库的联合检索、引用与撤权重鉴权 |
| [文档原位更新](./04-document-update.md) | 已有文档的内容更新、批量冲突检测、更新记录与一致性约束 |
| [PixLab 部署](./01-pixlab-deployment.md) | 部署或验收 PixLab/CIS 项目知识服务 |
| [MemoryLab 部署](./02-memorylab-deployment.md) | 部署或验收 MemoryLab/MRA 项目知识服务 |
| [前期技术侦察](./00-phase0-recon.md) | 查看方案形成前的代码、协议和安全分析，仅作历史依据 |

新平台接入分两步：先按 [iframe 接入指南](./06-host-iframe-integration.md) 打通单私有库
工作台，再补 principal 的 `scope_revision`/`public_sources`/`features` 启用
[联合检索](./05-knowledge-spaces.md)。两者都没有新增第二套 UI 或第二套替换逻辑。

## 当前支持范围

| 宿主平台 | 服务端项目 | 用户命名空间 | 独立授权桥 | 平台部署文档 |
|---|---|---|---|---|
| PixLab | 由 PixLab 项目目录决定，例如 `WK-E2E-20261005` | `pixlab:` | `X-PixLab-*` | [01-pixlab-deployment.md](./01-pixlab-deployment.md) |
| MemoryLab | `MEMORYLAB_MRA` | `memorylab:` | `X-MemoryLab-*` | [02-memorylab-deployment.md](./02-memorylab-deployment.md) |

新增第三个平台时，不能复用另一个平台的项目代码、HMAC 密钥、用户前缀或 Docker
网络。必须按照[多平台嵌入架构](./03-multi-platform-embedding.md)增加受信任宿主适配器，
建立独立项目绑定，并按[宿主 iframe 接入指南](./06-host-iframe-integration.md)完成
同源代理、postMessage 握手和背通道实现，最后完成正向检索和反向越界两类验收。

宿主下发的 capability 至少包含 `read`；需要写入时增加 `upload`，需要覆盖他人文档时再增加
`document:update`。三者互相独立：`upload` 只覆盖本人上传的文档，`document:update` 才允许
更新项目内其他人的文档，详见[文档原位更新](./04-document-update.md)。

> 当前 `/api/v1/pixlab-workbench/`、`pixlab_project_bindings` 以及部分 `PixLab*` 代码名
> 是首个实现留下的兼容 wire contract。名称不代表能力只属于 PixLab，也不能作为跨
> 平台共享身份或知识范围的理由。变更这些兼容名称需要单独的版本化迁移。
