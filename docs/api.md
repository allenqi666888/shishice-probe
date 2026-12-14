# HTTP API

所有时间为 RFC 3339，所有耗时为毫秒。看板与结果接口的响应包含 `Cache-Control: no-store`。

## GET /healthz

返回 `{"status":"ok"}`。仅表示 HTTP 服务可响应，不表示各检测目标正常或磁盘可写。

## GET /api/v1/state

若配置了 `PROBE_DASHBOARD_TOKEN`，需 `Authorization: Bearer <看板令牌>`。

返回 `entries`、`nodes`、`checks`、`interval_seconds`、`retention`、`observations` 和 `server_time`。每个 entry 对应一个检测项与节点，包含：

| 字段 | 含义 |
| --- | --- |
| `check` | 检测配置 |
| `node` | 节点 ID |
| `latest` | 按 `started_at` 选出的最新结果；未收到结果为 null |
| `stale` | 未收到结果，或数据超过 `3 × interval_seconds + 该项 timeout_seconds` |
| `samples` | 当前保留窗口内、目标和类型匹配的样本数 |
| `success_rate` | 通过数 / 样本数 × 100；样本为 0 时为 0，请结合 samples 使用 |

## GET /api/v1/results

使用看板令牌。查询参数：

- `limit`：1–500，默认 100。
- `node`：可选节点 ID。
- `check_id`：可选检测 ID。

返回结果数组，按**接收/写入顺序倒序**。断线补传会造成写入顺序与检测时刻不同；需要时间序列时按 `started_at` 排序。旧配置记录可能仍在保留窗口内，展示时应核对 `target` 与 `kind`。

## POST /api/v1/results

用于可信 agent，上报并不触发服务器执行用户指定的目标。

请求头：

```http
Authorization: Bearer <该节点专用令牌>
X-Probe-Node: tokyo
Content-Type: application/json
```

请求为 1–128 个结果组成的 JSON 数组，最大 1 MiB。字段结构见 [types.go](../internal/probe/types.go)。必填示例（时间需要换成实际当前时间）：

```json
[
  {
    "id": "0123456789abcdef0123456789abcdef",
    "node": "tokyo",
    "check_id": "website",
    "kind": "http",
    "target": "https://example.com",
    "started_at": "2026-12-14T00:00:00Z",
    "success": true,
    "duration_ms": 42.5,
    "status_code": 200,
    "timings": {"ttfb_ms": 42.1}
  }
]
```

- `id` 为每次检测独立生成的 16 字节随机值的十六进制编码。
- node 必须匹配凭据，check_id / kind / target 必须匹配控制端配置。
- started_at 必须在过去 30 天内、最多超前 5 分钟。
- `success: false` 时必须有非空 `error`；成功时 error 为空或省略。
- `received_at` 由控制端重写；不能把它当成检测开始时刻。
- HTTP 200 返回 `{"accepted":1}`，包括已存在的重复记录；表示整批已处理，不等于永久归档。
- HTTP 400 表示批次、字段或配置不匹配；401 为凭据错误；500 为持久化失败。整批先校验，再保存。
- 相同 `(node, id)` 在当前保留窗口内幂等；已被淘汰的 ID 不再保证去重。

本版本没有公网任意目标即时检测接口、用户管理接口或动态配置接口。API 不支持跨域浏览器访问。
