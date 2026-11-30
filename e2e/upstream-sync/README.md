# 三模式端到端验收（upstream-sync）

本目录是 `docs/upstream-sync` 的可执行验收套件：一套 throwaway 部署，验证

- 独立运行模式（注册 / 登录 / 租户 / 知识库 / 手工知识 / 模型 / 默认设置）
- PixLab 嵌入模式（票据兑换、受限 API、SSE 问答、CSRF/Origin/跨项目/跨用户/撤销）
- MemoryLab 嵌入模式（独立密钥与命名空间、跨平台隔离）
- 同源网关（SPA、`/weknora-workbench/`、`/api/` 代理）

## 组成

| 文件 | 作用 |
|---|---|
| `docker-compose.yml` | ParadeDB + Redis + 应用容器 + nginx + 两个 mock 宿主 + mock 模型 |
| `mock-host/server.py` | 宿主后端契约：`tickets/redeem`、`principals/validate`，校验 HMAC 信封与 nonce 重放；另带测试用签票/撤销接口 |
| `mock-llm/server.py` | OpenAI 兼容的 chat/embeddings 端点 |
| `nginx.conf` | 同源网关（工作台页面 + 受限 API 代理 + 不缓冲 SSE） |
| `run_e2e.py` | 断言集合，输出 PASS/FAIL 并以退出码表示结果 |

## 前置

1. Docker 可用；镜像 `paradedb/paradedb:v0.25.11-pg17`、`redis:7.0-alpine`、
   `nginx:alpine`、`python:3.12-slim` 可拉取；
2. 仓库已构建出 `.local-build/WeKnora`：

```bash
docker run --rm -v "$PWD:/src" -w /src golang:1.26-bookworm \
  bash -lc "apt-get update -qq && apt-get install -y -qq libsqlite3-dev >/dev/null && \
            go build -buildvcs=false -o /src/.local-build/WeKnora ./cmd/server"
```

3. gojieba 词典（镜像外运行时需要）：把构建容器里的
   `/go/pkg/mod/github.com/yanyiwu/gojieba@v1.4.7/deps/cppjieba/dict`
   复制到 `.local-build/jieba-dict`（compose 已挂载该目录）。
4. 前端产物 `frontend/dist`（`npm run build`）。

## 运行

```bash
cd e2e/upstream-sync
docker compose down -v          # 从干净卷开始
docker compose up -d
docker compose up -d app        # 冷启动偶发抢跑，补一次
python run_e2e.py
```

Windows 上 `docker` 是 `.cmd` 转发壳，脚本已做兼容；`run_e2e.py` 需要 Python 3.8+。

## 说明

- 这套部署**不复用**生产 compose 的容器名、网络和卷，不会碰到已有数据。
- 生产 compose 用 `container_name: WeKnora-*`，与本目录的 `weknora-e2e-*` 不冲突。
- 模型目录缺失时，API 创建的模型会被标记为不可用；本套件因此只断言 SSE 到达
  QA 流水线并正常终止，见 `docs/upstream-sync/05-verification.md` 的已知限制。
- 修改断言时保持“正向 + 越界”成对出现：只加正向断言会让隔离回归失去保护。
