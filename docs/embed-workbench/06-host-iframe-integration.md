# 宿主 iframe 接入指南（第二个、第三个平台怎么接）

本文是给**新宿主平台**（除 PixLab、MemoryLab 之外的项目）的接入手册：宿主前端如何用
iframe 承载 WeKnora 原生项目工作台、iframe 与宿主页面如何握手、宿主要实现哪两个后端
端点、代理怎么配、以及上线前必须验收什么。

协议本身与平台无关：PixLab 和 MemoryLab 的差别只在环境变量（请求头前缀、用户前缀、
channel、密钥），`postMessage` 消息、受限 API 路径、Cookie 与 CSRF 语义完全一致。读完
[多平台嵌入架构](./03-multi-platform-embedding.md) 后再读本文；工作台能力清单见
[原生项目工作台能力矩阵](./02-native-project-capabilities.md)。

> 兼容命名提醒：页面 bundle 路径 `/weknora-workbench/`、受限 API 前缀
> `/api/v1/pixlab-workbench/`、Cookie 名 `wk_pixlab`、以及 `pixlab.bootstrap` /
> `wk-pixlab.*` 等消息别名，都是首个实现留下的**兼容 wire contract**。新宿主直接复用
> 这些名字，不要改名，也不要据此认为能力只属于 PixLab。

## 0. 先分清两种“嵌入”

WeKnora 有两条互不相关的嵌入通道，选错会白做：

| | 公开问答挂件（Embed Channel） | 原生项目工作台（本文） |
|---|---|---|
| 面向 | 官网、帮助中心里的访客问答 | 宿主平台**已登录用户**的项目知识服务 |
| 身份 | 渠道 publish token / 短效 `ems_` token | 宿主登录态 + 一次性 ticket + HMAC 背通道 |
| 跨域 | 支持，iframe 指向 WeKnora 域名，`weknora-widget.js` 负责跨域 | **不支持**，必须由宿主同源代理 |
| 权限范围 | 渠道绑定 Agent，访客无角色概念 | 服务端项目绑定 + capability（`read/upload/chat/document:update`） |
| 文档 | [网页嵌入（Embed Channel）](../../website-docs/03-features/13-embed-channel.md) | 本文 |

本文只讲第二种。若你的需求是“官网右下角一个问答气泡”，不要去接工作台。

## 1. 宿主必须做的三件事

1. **同源反向代理**两条路径：`/weknora-workbench/` → WeKnora frontend，
   `/api/v1/pixlab-workbench/` → WeKnora app。**不能**代理普通 `/api/v1/*`。
2. **宿主后端实现两个 HMAC 端点**，供 WeKnora 反向调用：
   `POST /api/v1/internal/weknora/tickets/redeem`（兑换一次性 ticket）与
   `POST /api/v1/internal/weknora/principals/validate`（持续复核权限）。
3. **宿主页面放一个 iframe 并完成握手**：iframe 发 `ready`，宿主回
   `bootstrap(ticket, project_code, nonce)`，收到 `authenticated` 后才认为可用。

缺任何一件都无法工作：只做 1 会卡在“正在连接项目知识服务”；只做 2 而没有 iframe 则
没有任何浏览器端入口；只做 3 而没有代理会因同源校验被浏览器和服务端同时拒绝。

## 2. 页面拓扑与 URL 契约

### 2.1 iframe 地址

宿主必须从**自己的 origin**加载工作台，形如：

```text
https://<宿主 origin>/weknora-workbench/projects/<project_code>
```

`project_code` 必须 `encodeURIComponent`。允许的项目内深链（宿主可直接写进 `src`，
刷新也返回 HTML）：

| 路径 | 页面 |
|---|---|
| `/weknora-workbench/projects/<code>` | 项目知识库（默认页） |
| `/weknora-workbench/projects/<code>/knowledge` | 知识库文档与目录 |
| `/weknora-workbench/projects/<code>/chat/new` | 新对话 |
| `/weknora-workbench/projects/<code>/chat/<session_id>` | 指定会话 |

其它子路径一律落到“无效地址”页，宿主不要自己拼接未列出的路由。

### 2.2 为什么必须同源

这不是部署偏好，是三重硬约束：

1. 工作台 HTML 带 `X-Frame-Options: SAMEORIGIN`，跨域 iframe 会被浏览器直接拦成空白；
2. iframe 内 `bridge.ts` 只接受 `event.origin === window.location.origin` 且
   `event.source === window.parent` 的 `bootstrap`；
3. iframe 回发消息时 `targetOrigin` 固定为自身 origin，不接受 `*`。

因此“把 iframe 指向 WeKnora 域名、跨域 postMessage”的方案**不可行**。宿主网关必须把
两条前缀代理到自己的域名下，浏览器看到的始终是宿主 origin。

### 2.3 代理配置参考（nginx）

```nginx
# 1) 工作台页面：必须保留 HTML 的安全头，try_files 回退到 workbench.html
location ^~ /weknora-workbench/ {
    proxy_pass http://weknora-frontend/weknora-workbench/;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Proto $scheme;
    # 不要删除上游的 X-Frame-Options: SAMEORIGIN —— 同源代理下它是允许的
}

# 2) 受限工作台 API：Cookie 透传、Origin 透传、SSE 不缓冲
location ^~ /api/v1/pixlab-workbench/ {
    proxy_pass http://weknora-app:8080/api/v1/pixlab-workbench/;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header Origin $http_origin;                  # 服务端按 PUBLIC_ORIGIN 精确校验
    proxy_set_header Sec-Fetch-Site $http_sec_fetch_site;  # GET 无 Origin 时用于同源判定
    proxy_buffering off;                                   # 流式回答必须
    proxy_cache off;
    proxy_read_timeout 3600s;
    client_max_body_size 256m;                             # 与 MAX_FILE_SIZE 对齐
}

# 3) 普通 WeKnora 接口一律不暴露
location ^~ /api/v1/ { return 404; }
```

要点：

- **不要改写 `Set-Cookie`**：工作台 Cookie 的 `Path=/api/v1/pixlab-workbench/`、无
  `Domain`，代理改成别的 path 会导致刷新后会话丢失。
- **不要剥掉 `Origin` / `Sec-Fetch-*`**：服务端对非安全方法要求 `Origin` 精确等于
  `PUBLIC_ORIGIN`；GET 允许无 `Origin`，但要求 `Sec-Fetch-Site` 为空或 `same-origin`。
- **流式回答（SSE）不能开 `proxy_buffering`**，也不能用会聚合响应的网关/FaaS 中间层。
- 上传接口与文档预览走同一前缀，`client_max_body_size` 要与 WeKnora 的
  `MAX_FILE_SIZE_MB` 一致，否则会在网关层得到 413 而不是业务错误。
- WeKnora frontend 镜像必须包含 `dist/weknora-workbench/workbench.html` 和
  `/weknora-workbench/assets/`。官方 `npm run build` 已包含 `build:workbench`，手工构建时
  不要只跑 `build:main`，否则页面 200 但资源 404。

## 3. 握手时序

```text
宿主页面                         iframe（工作台 bundle）              WeKnora app              宿主后端
   │                                  │                                  │                      │
   │ ① 渲染 iframe(src=.../projects/P)│                                  │                      │
   │                                  │ ② 无本地会话提示：                │                      │
   │                                  │    postMessage(wk-workbench.ready)│                      │
   │                                  │    {version:1, nonce}             │                      │
   │ ③ 校验 origin/source/nonce        │                                  │                      │
   │ ④ 校验登录 + 项目权限              │                                  │                      │
   │    签发一次性 ticket（TTL≈60s）    │                                  │                      │
   │ ⑤ postMessage(workbench.bootstrap)│                                  │                      │
   │    {nonce, ticket, project_code}  │                                  │                      │
   │                                  │ ⑥ POST /api/v1/pixlab-workbench/session                   │
   │                                  │    {ticket, project_code}         │                      │
   │                                  │                                  │ ⑦ HMAC redeem ──────▶│
   │                                  │                                  │ ◀── principal ───────│
   │                                  │ ◀── 200 {data:{csrf_token}} ─────│                      │
   │                                  │ ⑧ GET /projects/P/context         │                      │
   │                                  │ ⑨ postMessage(wk-workbench.authenticated)                 │
   │ ⑩ 隐藏 loading，展示工作台          │                                  │                      │
```

**刷新/恢复分支**（重要，宿主容易判断错）：

```text
iframe 挂载
  ├─ 有本地会话提示（sessionStorage，按 project_code 记）
  │    → POST /api/v1/pixlab-workbench/session/resume
  │        ├─ 200 {resumed:true, csrf_token} → GET /context → 直接发 authenticated
  │        └─ 失败/{resumed:false} → 清提示 → 退回 ready 循环重新换 ticket
  └─ 无提示 → 立即发 ready，并每 1000ms 重播，直到兑换成功
```

由此得到两条宿主必须遵守的规则：

1. **不能把“收到 `ready`”当作 iframe 就绪的唯一信号**：刷新且会话可恢复时，iframe
   直接发 `authenticated`，不会发 `ready`。
2. **`ready` 会重复**（同一 nonce，每秒一次）：宿主要对 nonce 幂等，不要并发签发多张
   ticket，也不要重发已经兑换过的 ticket。可以每次重播都换一张新票（最稳），也可以
   缓存尚未兑换的那一张直到兑换成功。

登录失效分支：WeKnora 兑换或复核失败时，iframe 发 `wk-workbench.error`（带
`code`）并显示“登录状态已失效，请返回宿主重新进入”。注意 iframe 的 ready 重播定时器
在失败后**不会停止**，因此它会继续每秒重试；宿主必须对不可恢复的错误（如
`PROJECT_FORBIDDEN`、`BINDING_NOT_READY`）停止签发新 ticket，否则会形成无意义的重试风暴。
恢复权限或配置后，让用户重新加载 iframe 即可。

## 4. postMessage 协议参考

### 4.1 iframe → 宿主

| type（兼容别名） | 字段 | 触发时机 |
|---|---|---|
| `wk-workbench.ready`<br>`wk-pixlab.ready` | `version:1`, `nonce` | 无本地会话提示时立即发一次，之后每 1s 重播，直到兑换成功；兑换失败后仍会继续重播 |
| `wk-workbench.authenticated`<br>`wk-pixlab.authenticated` | `version:1`, `nonce` | ticket 兑换 + `/context` 成功，或 resume 成功 |
| `wk-workbench.error`<br>`wk-pixlab.error` | `version:1`, `nonce`, `code?` | 兑换/复核/context 失败；`code` 见第 8 节，缺省 `WORKBENCH_FAILED` |

`nonce` 是 iframe 本次加载随机生成的 UUID，在**同一页面生命周期内不变**；iframe
重新加载（包括宿主改 `src` 或用户刷新）会换新 nonce。

### 4.2 宿主 → iframe

| type（兼容别名） | 字段 | 说明 |
|---|---|---|
| `workbench.bootstrap`<br>`pixlab.bootstrap` | `version:1`, `nonce`, `ticket`, `project_code` | 用一次性 ticket 换取工作台会话 |

`targetOrigin` 必须是 iframe 的 origin（同源即宿主自身 origin），**禁止 `*`**。

### 4.3 不变量（双方都要校验）

- `version` 必须等于 `1`；未知版本丢弃。
- 宿主回包的 `nonce` 必须等于**最近一次收到的 `ready` 的 nonce**。
- 宿主回包的 `project_code` 必须等于 iframe URL 里的 project code；iframe 端不匹配
  直接忽略。
- `ticket` 非空字符串；一次性、短 TTL；**绝不能出现在 URL、日志或前端存储中**。
- 宿主接收时：`event.origin === window.location.origin` 且
  `event.source === iframe.contentWindow`。
- `authenticated` / `error` 的 `nonce` 在 resume 分支可能是宿主**没见过**的（该分支不发
  `ready`）：宿主只应把它当页面实例标识，不要强求与已记录的 ready nonce 匹配。
- iframe 在 `loading`/`ready` 之后会忽略重复 `bootstrap`；宿主重复发送是安全但无意义的。
- 兑换失败后 iframe 仍会每秒重播 `ready`（同一 nonce），这是内建的自动重试：宿主可以
  在每次重播时签发新 ticket 以恢复瞬时故障；但遇到不可恢复的权限/配置错误时应停止响应，
  等用户重新进入。

## 5. 宿主页面参考实现

下面是最小可用实现（TypeScript/原生 JS 均可照抄）。要点：同一 nonce 的并发请求合并、
只接受自己的 iframe、不可恢复错误停止重试、错误可观测。

```html
<div class="wk-shell">
  <iframe
    id="weknora-workbench"
    title="项目知识服务"
    src="/weknora-workbench/projects/WK-E2E-20261005"
    style="width:100%;height:calc(100vh - 56px);border:0"
  ></iframe>
</div>

<script>
  const PROJECT_CODE = 'WK-E2E-20261005'          // 必须来自服务端授权结果，不能由用户输入
  const HOST_ORIGIN = window.location.origin
  const iframe = document.getElementById('weknora-workbench')

  let stopped = false        // 遇到不可恢复错误后停止响应 ready，避免重试风暴
  const inflight = new Map() // nonce -> Promise<string>

  // ticket 是一次性的：每次 ready 重播都换新票，旧票兑换后即作废。
  // 同一 nonce 的并发请求合并，避免每秒打爆宿主的 ticket 端点。
  async function mintTicket(nonce) {
    if (!inflight.has(nonce)) {
      const job = fetch('/api/workbench/ticket', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ project_code: PROJECT_CODE }),
      })
        .then((res) => {
          if (!res.ok) throw new Error(`ticket ${res.status}`)
          return res.json()
        })
        .then((body) => body.data.ticket)
        .finally(() => inflight.delete(nonce))
      inflight.set(nonce, job)
    }
    return inflight.get(nonce)
  }

  window.addEventListener('message', async (event) => {
    // 只接受同源、且确实来自这个 iframe 的消息
    if (event.origin !== HOST_ORIGIN) return
    if (event.source !== iframe.contentWindow) return
    const msg = event.data
    if (!msg || typeof msg !== 'object' || msg.version !== 1) return

    if (msg.type === 'wk-workbench.ready') {
      if (stopped) return
      try {
        const ticket = await mintTicket(msg.nonce)
        iframe.contentWindow.postMessage(
          { type: 'workbench.bootstrap', version: 1, nonce: msg.nonce, ticket, project_code: PROJECT_CODE },
          HOST_ORIGIN,
        )
      } catch (err) {
        // 宿主自身签发失败：降级提示，不要让 iframe 永远转圈
        console.error('[workbench] ticket failed', err)
      }
      return
    }

    if (msg.type === 'wk-workbench.authenticated') {
      document.querySelector('.wk-shell')?.classList.add('is-ready')
      return
    }

    if (msg.type === 'wk-workbench.error') {
      console.error('[workbench] bootstrap failed', msg.code)
      // 不可恢复错误：停止回包，等用户重新进入；权限恢复后重载 iframe 即可
      if (msg.code === 'PROJECT_FORBIDDEN' || msg.code === 'BINDING_NOT_READY' ||
          msg.code === 'ORIGIN_FORBIDDEN' || msg.code === 'CSRF_FAILED') {
        stopped = true
      }
      // UNAUTHENTICATED 时引导重新登录
    }
  })
</script>
```

宿主自己的 `POST /api/workbench/ticket` 是**宿主后端**接口，职责：校验登录态、校验
该用户对 `project_code` 是否有权进入知识服务、生成随机 ticket 并写入宿主 Redis
（`SET ticket:{id} {user,project} EX 60`，兑换时 `GETDEL` 保证一次性），返回
`{"data":{"ticket":"..."}}`。ticket 里不要塞 WeKnora 的 KB/tenant。

若不想每秒签发新票，宿主后端也可以按 `(user, project, nonce)` 缓存一张**未被兑换**的
ticket；一旦兑换成功或校验失败就作废，下一次 ready 再重签。绝不能复用已兑换的 ticket。

## 6. 宿主后端契约（HMAC 背通道）

WeKnora 用配置里的 `*_INTERNAL_BASE_URL` 作为前缀，向宿主后端发两个 POST。**路径固定**，
不能自定义：

```text
POST {INTERNAL_BASE_URL}/api/v1/internal/weknora/tickets/redeem
POST {INTERNAL_BASE_URL}/api/v1/internal/weknora/principals/validate
```

### 6.1 请求体

兑换 ticket：

```json
{ "ticket": "一次性票据", "project_code": "PROJECT_P" }
```

持续复核 principal：

```json
{
  "user_id": "u-123",
  "project_code": "PROJECT_P",
  "pixlab_session_id": "宿主自己的会话 ID",
  "permission_version": 7,
  "binding_revision": 1,
  "scope_revision": 12
}
```

`scope_revision` 是流式问答期间判断知识范围是否变化的快照；宿主返回新值时由 WeKnora
比对，宿主**不要**因为不一致直接拒绝。

### 6.2 请求头与签名

| Header | 取值 |
|---|---|
| `X-<Host>-Key-Id` | 与 WeKnora 侧 `*_BACKCHANNEL_KEY_ID` 相同的 key id |
| `X-<Host>-Timestamp` | Unix 秒 |
| `X-<Host>-Nonce` | 每次请求随机，至少 16 字节（base64url/hex 均可） |
| `X-<Host>-Signature` | 下式结果的 hex |

```text
canonical = timestamp + "\n" + nonce + "\n" + "POST" + "\n" + request_path + "\n" + sha256_hex(raw_body)
signature = hmac_sha256_hex(secret, canonical)
```

`request_path` 是**不带 query 的请求路径**。`<Host>` 由宿主适配器决定：PixLab 用
`X-PixLab`，MemoryLab 用 `X-MemoryLab`，新平台按
[多平台嵌入架构](./03-multi-platform-embedding.md) 第 5 节的接入清单注册自己的前缀。

宿主必须：

- 校验时间戳在 ±60s 内（拒绝过期/未来请求）；
- 在非重放缓存（Redis）中按 nonce 去重，TTL ≥ 120s；
- 用常量时间比较签名；
- 日志脱敏 secret、ticket、会话 token。

### 6.3 响应体：principal

2xx 返回 `{"data": <principal>}`；字段名是冻结的 wire contract：

| 字段 | 必填 | 含义 |
|---|---|---|
| `user_id` | 是 | 宿主用户 ID；WeKnora 会加 `<host>:` 前缀写入会话，实现跨平台隔离 |
| `project_code` | 是 | 必须等于 ticket 兑换时的项目代码 |
| `pixlab_session_id` | 是 | 宿主侧会话/登录会话 ID（字段名是历史兼容名，所有宿主都用它） |
| `permission_version` | 是 | 宿主权限版本；变化即令旧 principal 失效 |
| `binding_revision` | 是 | 必须等于项目绑定的 `revision`，否则 `BINDING_CHANGED` |
| `capabilities` | 是 | `read` / `upload` / `chat` / `document:update` 的子集 |
| `display_name` / `uid` | 否 | 展示用 |
| `host` | 否 | 宿主标识，用于来源归属与审计 |
| `organization_id` | 否 | 公共库所属组织；参与跨租户共享判定 |
| `scope_revision` | 否 | 项目知识范围版本；不返回则视为 0 |
| `public_sources` | 否 | 授权给该项目的公共源，字符串或 `{source_ref,label,revision}` |
| `features` | 否 | 能力协商，当前只有 `public_project_knowledge` |
| `unavailable_public_sources` | 否 | 已授权但暂不可用的公共源，用于 `partial` 覆盖状态 |

示例：

```json
{
  "data": {
    "user_id": "u-123",
    "project_code": "PROJECT_P",
    "pixlab_session_id": "host-session-abc",
    "permission_version": 7,
    "binding_revision": 1,
    "capabilities": ["read", "upload", "chat"],
    "display_name": "张三",
    "host": "pixlab",
    "organization_id": "org-1",
    "scope_revision": 12,
    "public_sources": [
      { "source_ref": "pub_ab12cd34ef56", "label": "公司制度", "revision": 3 }
    ],
    "features": ["public_project_knowledge"]
  }
}
```

失败时返回 4xx/5xx 和 `{"code": "...", "message": "..."}`（也接受
`{"detail":{"code","message"}}`）；WeKnora 把该 code 透传到浏览器，例如
`PROJECT_FORBIDDEN`。

### 6.4 两个端点的语义

- `tickets/redeem`：ticket 只兑换一次；返回的 principal 必须是**兑换时刻**的真实权限；
  同时校验 ticket 所属项目与请求的 `project_code` 一致。失败返回 401/403。
- `principals/validate`：WeKnora 每次请求、以及流式回答期间每 2 秒调用一次；返回
  principal 的 `user_id`、`project_code`、`pixlab_session_id`、`permission_version`、
  `binding_revision` 任一变化都会终止该会话（`UNAUTHENTICATED`），`read` 被撤销则
  `PROJECT_FORBIDDEN`。
- 宿主的 validate 响应是 scope 数据的**唯一权威**：`capabilities`、`scope_revision`、
  `public_sources`、`features` 都以 validate 返回值为准并刷新到会话。

### 6.5 宿主后端最小实现（伪代码）

```text
POST /api/workbench/ticket                      # 宿主自己的前端接口，不走 HMAC
  user = requireHostSession(req)                # 宿主登录态；不要看 body 里的 user
  project = req.body.project_code
  deny 403 unless user.canEnterProject(project)
  ticket = randomToken(32)
  redis.SET("host:ticket:" + ticket, {user: user.id, project}, EX 60)
  return 200 {"data": {"ticket": ticket}}

POST /api/v1/internal/weknora/tickets/redeem    # WeKnora → 宿主，必须验签
  verifyHmac(req)                               # 见 6.2；失败 401
  rec = redis.GETDEL("host:ticket:" + req.body.ticket)   # 单次消费
  deny 401 unless rec
  deny 403 unless rec.project == req.body.project_code
  return 200 {"data": principalFor(rec.user, rec.project)}

POST /api/v1/internal/weknora/principals/validate
  verifyHmac(req)
  user = loadUser(req.body.user_id)
  deny 401 unless user.active and user.sessionId == req.body.pixlab_session_id
  perm = permissionsFor(user, req.body.project_code)
  deny 403 unless perm.read                     # 撤权后读取方立即失败
  return 200 {"data": principalFor(user, req.body.project_code, perm)}

principalFor 至少包含：
  user_id / project_code / pixlab_session_id / permission_version /
  binding_revision / capabilities
启用知识空间时再加：
  scope_revision / public_sources / features / organization_id
```

关键点：身份与范围全部来自宿主自己的数据，**不要**从请求体里接受 `tenant_id`、
`knowledge_base_id`、`agent_id` 或 capability；WeKnora 也不接受浏览器传这些值。

## 7. 会话、Cookie、CSRF 与恢复

工作台会话是 WeKnora 自己签发的 HttpOnly 会话，不复用宿主的登录 Cookie，只通过
ticket 兑换和 principal 复核继承宿主身份：

| 项 | 值 |
|---|---|
| Cookie 名 | `wk_pixlab`（兼容名，所有宿主共用） |
| Path | `/api/v1/pixlab-workbench/` |
| 属性 | `HttpOnly`、`SameSite=Lax`；`PUBLIC_ORIGIN` 为 https 时加 `Secure` |
| 生命周期 | `*_WORKBENCH_SESSION_TTL` 秒（参考值 3600），存在 Redis |
| 建立 | `POST /api/v1/pixlab-workbench/session`（ticket 兑换），响应 `data.csrf_token` |
| 恢复 | `POST /api/v1/pixlab-workbench/session/resume`；成功则旋转 CSRF，**不延长** TTL |
| 退出 | `DELETE /api/v1/pixlab-workbench/session`（需要 `X-CSRF-Token`） |
| 写请求 | 项目内写请求（非 GET/HEAD）必须带 `X-CSRF-Token`，否则 `CSRF_FAILED`；`POST /session` 本身不需要 CSRF，它凭 ticket |

“刷新不重新换票”依赖两点：iframe 用 `sessionStorage` 记住该 project 的会话提示，
宿主代理保留了 `Path` 正确的 Cookie。任何一边被破坏，表现都是“刷新后要求重新登录”。

**这套 Cookie 必须是 first-party**：浏览器地址栏是宿主 origin，iframe 也是宿主
origin，所以 `SameSite=Lax` 能正常工作；这也是“必须同源代理”的又一个原因。

## 8. 错误码与宿主侧处理

iframe 的 `wk-workbench.error` 与受限 API 使用同一套 code：

| HTTP | code | 含义 | 宿主/页面应该做什么 |
|---:|---|---|---|
| 403 | `ORIGIN_FORBIDDEN` | `Origin` 与 `PUBLIC_ORIGIN` 不一致 | 检查 scheme/端口/尾斜杠，确认代理透传 `Origin` |
| 401 | `UNAUTHENTICATED` | 工作台会话过期，或宿主 principal 变化（权限版本、绑定版本、会话 ID） | 引导重新进入，重新签发 ticket |
| 403 | `PROJECT_FORBIDDEN` | principal 没有 `read`，或 ticket 不属于该项目 | 提示无权限；不要重试换票 |
| 409 | `BINDING_NOT_READY` | 项目绑定缺失/未激活/知识库不可用 | 展示“知识服务待配置”，联系管理员开通 |
| 409 | `BINDING_CHANGED` | `binding_revision` 与绑定不一致 | 通知用户刷新；宿主需更新 revision |
| 403 | `CSRF_FAILED` | 写请求缺少/错误 `X-CSRF-Token` | 前端 bug；检查 resume 后是否用了旧 token |
| 404 | `SESSION_SCOPE_MISMATCH` | 会话项目与 URL 项目不一致 | 按跨项目访问处理，记录安全日志 |
| 400 | `TICKET_REQUIRED` / `INVALID_REQUEST` | 缺 ticket / 字段缺失 | 宿主侧 bug |
| 503 | `BACKCHANNEL_NOT_CONFIGURED` | WeKnora 侧未配置该宿主或 `PUBLIC_ORIGIN` | 部署问题，检查环境变量 |
| 502 | `PIXLAB_UNAVAILABLE` | 宿主背通道不可达、超时、签名失败或返回不完整 principal | 检查内网、密钥、时钟 |
| 503 | `SESSION_STORE_UNAVAILABLE` | Redis 不可用 | 运维处理 |
| 409 | `SCOPE_CHANGED` | 续流时知识范围已变化（或引用已收起） | 提示“请重新提问”，不要重放旧流 |
| — | `WORKBENCH_FAILED` | 前端未归类错误 | 看浏览器控制台与 WeKnora 日志 |

## 9. 新宿主接入验收清单

上线前逐项打勾（PixLab/MemoryLab 的验收记录可作对照）：

- [ ] 代理只开放 `/weknora-workbench/` 与 `/api/v1/pixlab-workbench/`，普通
      `/api/v1/*` 返回 404。
- [ ] `/weknora-workbench/projects/<code>` 返回工作台 HTML；四个深链直接刷新均 200。
- [ ] iframe 能在宿主 origin 内显示；控制台无 `X-Frame-Options` 拒绝。
- [ ] 断网/未登录进入时显示明确错误，不白屏、不无限转圈。
- [ ] ticket 只能用一次；重放同一个 ticket 被拒绝。
- [ ] 伪造 `Origin` 的写请求返回 `ORIGIN_FORBIDDEN`。
- [ ] 无 `X-CSRF-Token` 的写请求返回 `CSRF_FAILED`。
- [ ] 刷新 iframe 走 `/session/resume`，不产生第二次 ticket 兑换；CSRF 已旋转。
- [ ] 用户 A 看不到同项目用户 B 的会话；改 URL 访问别的项目返回 404。
- [ ] 撤销用户权限后，下一次请求失败，正在流式生成的回答被取消。
- [ ] 同一台机器上的另一个已注册宿主仍可正常使用（互不影响）。
- [ ] 上传、原位更新、预览、引用均只走受限前缀；更新他人文档需要 `document:update`。
- [ ] 若接入知识空间：principal 返回 `features:["public_project_knowledge"]`、
      `scope_revision` 和 `public_sources` 后，`/context` 的 `sources`/`coverage`
      正确；关闭 feature 后回到单私有库行为。

## 10. 常见故障

| 现象 | 常见原因 |
|---|---|
| iframe 空白，控制台报拒绝 framing | 直接把 iframe 指向了 WeKnora 域名；改成同源代理 |
| 一直“正在连接项目知识服务” | 宿主没回 `bootstrap`；或 `nonce`/`project_code` 与 `ready` 不一致被 iframe 丢弃 |
| 一进入就 `ORIGIN_FORBIDDEN` | `PUBLIC_ORIGIN` 与浏览器实际 origin 不一致（scheme、端口、尾斜杠、`www`） |
| `PIXLAB_UNAVAILABLE` | 背通道 URL/内网不通、密钥不一致、签名规范串拼错、服务器时钟偏移 >60s |
| 刷新后要求重新登录 | Cookie `Path` 被代理改写、`PUBLIC_ORIGIN` 变了，或 sessionStorage 被清 |
| 流式回答“憋”到最后一次性出现 | 网关开了 `proxy_buffering`/压缩聚合，或经过了会缓冲响应的中间层 |
| 上传报 413 | 宿主的 `client_max_body_size` 小于 WeKnora `MAX_FILE_SIZE_MB` |
| 写请求 403 `CSRF_FAILED` | resume 后仍用旧 CSRF，或前端根本没带 `X-CSRF-Token` |
| 换宿主后出现越权 | 复用了另一个平台的 Key ID/secret/请求头前缀/用户前缀，或项目代码落到同一绑定 |

## 11. 与知识空间（联合检索）的关系

[项目知识空间](./05-knowledge-spaces.md) 把单个项目知识库扩展为
`PROJECT`（项目私有库，唯一可写）+ `PUBLIC`（组织授权公共库，只读）的联合范围。对
iframe 接入**没有新增协议**，只新增 principal 字段：

- 宿主在 `principals/validate` 里返回 `scope_revision`、`public_sources`，
  启用联合检索时还必须返回 `features: ["public_project_knowledge"]`
  （另可选 `organization_id`、`unavailable_public_sources`）；
- WeKnora 据此解析 scope，`/context` 返回 `sources[]`、`coverage`、`features`；
- 宿主不升级、不返回这些字段时，工作台自动退回旧的单私有库行为，既不会报错也不会
  读不到原有私有库；
- 撤权或范围变化时，宿主只需如实更新 validate 返回值；已生成答案的收起、流式取消、
  `SCOPE_CHANGED` 都由 WeKnora 负责。

也就是说，新宿主接入可以分两步走：先按本文打通单库工作台，再补 principal 的 scope
字段启用联合检索。
