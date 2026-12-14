# 时时测 · Shishice Probe

轻量、可自部署的多节点网络拨测工具。用自己的服务器检测 **HTTP、DNS、TCP 和 TLS 证书**，在一个网页中查看不同节点的结果与耗时趋势。

Go 标准库实现，无第三方 Go 依赖；看板嵌入单个二进制，不需要 Node.js、Redis 或外部数据库。

**当前阶段：早期可运行版本。** 适合个人站长、开发者和小规模运维团队。项目不附带公共检测节点，不提供压测、代理转发或第三方网络扫描服务。

## 可以做什么

| 检测类型 | 检测内容 |
| --- | --- |
| HTTP / HTTPS | GET 请求、状态码、DNS / TCP / TLS / 首字节耗时，最多跟随 5 次重定向 |
| DNS | A、AAAA、CNAME、MX、NS、TXT，支持指定 DNS 服务器与预期返回值 |
| TCP | 指定主机与端口的连接是否成功 |
| TLS | 证书链和主机名验证、有效期与到期阈值 |

- 单次命令行检测，支持 JSON 输出。
- 周期检测、中文网页看板、节点筛选、最近结果与耗时曲线。
- 远程节点使用各自的凭据上报；看板令牌与节点令牌分离。
- 节点独立读取本地配置，控制端断线时继续检测，结果进入有界本地队列，恢复后补传。
- 结果保存为原子替换的 JSON 文件，重启后可恢复；最近窗口内按 `(node, id)` 去重。

## 立即运行

需要 **Go 1.25 或更新版本**，支持 macOS / Linux。

```sh
git clone https://github.com/allenqi666888/shishice-probe.git
cd shishice-probe

# 执行一轮示例检测；示例目标是 example.com
go run ./cmd/probe run --config examples/checks.json

# 启动本地看板与周期检测
go run ./cmd/probe serve --config examples/checks.json
```

打开 <http://127.0.0.1:8080>。默认监听本机地址，没有账号注册步骤。检查结果来自实际请求；网络限制可能导致示例检测失败。

编译并使用独立程序：

```sh
make build
./bin/probe run --config examples/checks.json --json
./bin/probe serve --config examples/checks.json --data data/results.json
```

`run` 的退出码：`0` 全部通过，`1` 存在失败，`2` 参数或配置错误。`agent --once` 的成功仅表示结果已上传，不代表检测目标全部正常。

## 配置

复制 [examples/checks.json](examples/checks.json)，把目标改成自己的域名。修改配置后重启对应进程。

```json
{
  "interval_seconds": 60,
  "timeout_seconds": 8,
  "concurrency": 4,
  "retention": 2000,
  "allow_private": false,
  "checks": [
    {"id": "website", "name": "网站首页", "kind": "http", "target": "https://example.com", "expected_status": 200},
    {"id": "dns", "name": "域名解析", "kind": "dns", "target": "example.com", "dns_record": "A"},
    {"id": "port", "name": "HTTPS 端口", "kind": "tcp", "target": "example.com:443"},
    {"id": "cert", "name": "TLS 证书", "kind": "tls", "target": "example.com:443", "tls_min_days": 14}
  ]
}
```

| 全局字段 | 默认值 | 说明 |
| --- | --- | --- |
| `interval_seconds` | 60 | 5–86400 秒；一轮未完成时不会重叠启动下一轮 |
| `timeout_seconds` | 8 | 单项检测超时，1–60 秒；检测项可单独覆盖 |
| `concurrency` | 4 | 每个节点的并行检测数，1–32 |
| `retention` | 2000 | 每个状态文件最多保留 100–10000 条结果；agent 中表示未确认上传的队列容量 |
| `allow_private` | false | 开启后允许检测内网、回环等地址，仅用于自己管理的可信网络 |

检测项 `id` 必须唯一，由字母、数字、下划线和短横线组成，首字符为字母或数字，最长 64 字符。每份配置最多 128 项，配置文件不超过 1 MiB。

- HTTP：默认最终状态为 200–399 时通过；`expected_status` 可指定精确状态码。目标不能带 URL 用户密码或片段。**仅测量至响应头，不下载响应正文，不代表完整页面加载或浏览器渲染速度。** 跨重定向的 DNS、连接、TLS 阶段时间累加；TTFB 从请求开始至首个响应首字节，可能包含重定向响应，不能把这些值直接相加当成总耗时。HTTP 检测不使用环境 HTTP 代理。
- DNS：`dns_server` 可填 `1.1.1.1:53` 等 IP 与端口，省略使用系统解析器。`expected_value` 必须匹配一条返回值（忽略末尾点）；MX 格式为 `优先级 主机名`。CNAME 使用系统规范名解析语义，并不证明域名一定配置了独立 CNAME 记录。
- TCP / TLS：`target` 必须包含端口；IPv6 使用 `[地址]:端口`。TLS 默认阈值为 14 个完整天，`tls_min_days` 范围 1–3650；不提供跳过证书校验的开关。
- 默认在建立实际目标连接时拒绝内网、回环、链路本地和部分特殊用途地址，重定向也会检查。系统 DNS 服务器本身可以是内网地址。该检查是辅助保护，部署时仍应结合出口网络策略。

## 部署远程节点

```mermaid
flowchart LR
    A[节点 A：本地配置与检测] --> QA[本地待上传队列]
    B[节点 B：本地配置与检测] --> QB[本地待上传队列]
    QA -->|HTTPS + 节点令牌| S[结果接收服务]
    QB -->|HTTPS + 节点令牌| S
    S --> D[有界历史文件]
    U[浏览器看板] -->|看板令牌| S
```

每个节点持有同一份检测配置和独立令牌。控制端不会在每次检测前参与调度，也不会向 agent 下发远程命令。控制端中断会影响网页查询和结果接收，不影响节点本地检测。

1. 生成不同的随机令牌，每个至少 24 个字符：

```sh
openssl rand -hex 24
```

2. 在控制端配置令牌并启动（将下面示例占位值替换成刚生成的值）：

```sh
export PROBE_DASHBOARD_TOKEN='REPLACE_WITH_RANDOM_DASHBOARD_TOKEN'
export PROBE_AGENT_TOKENS='{"tokyo":"REPLACE_WITH_RANDOM_TOKYO_TOKEN","singapore":"REPLACE_WITH_RANDOM_SINGAPORE_TOKEN"}'
./bin/probe serve --config examples/checks.json --listen 127.0.0.1:8080 --no-local
```

用 Caddy / Nginx 等反向代理提供 HTTPS 域名，把请求转发至 `127.0.0.1:8080`。公网使用 HTTPS，并限制不需要的入口。若需要控制端也执行检测，去掉 `--no-local`，可用 `--node` 指定它的节点名。

3. 在东京节点部署二进制和配置：

```sh
export PROBE_AGENT_TOKEN='REPLACE_WITH_RANDOM_TOKYO_TOKEN'
./probe agent --config checks.json \
  --server https://probe.example.com \
  --node tokyo --spool data/tokyo-pending.json
```

新加坡节点使用自己的令牌、`--node singapore` 和状态文件。节点名、检测 ID、类型和目标必须与控制端配置匹配。允许节点只执行控制端配置的子集；尚未上报的检测会显示等待数据。请同步各机器时钟。

默认拒绝远程明文 HTTP；本机联调可使用 `http://127.0.0.1:8080`。`--allow-insecure-http` 只适用于可信隔离网络，公网不要启用。上报不跟随重定向。

### 队列与故障恢复

- 检测和上传分开执行；上传约每 5 秒重试，一次最多 4 批，每批最多 128 条。
- 接收端先保存再确认，节点收到匹配确认后才删除本地结果。确认丢失时允许重传，接收端在保留窗口内去重。
- 队列满时丢弃最旧记录并写日志。容量覆盖时长约为 `retention ÷ 每轮检测数 × interval_seconds`，例如 2000 条、4 项、60 秒约为 8.3 小时。它不是无限队列或永久归档。
- 单个状态文件最多 64 MiB，只能由**一个进程**写入；不支持多副本共用文件。磁盘持久化失败会报错并停止检测进程，避免伪装保存成功。
- 服务端只接受过去 30 天内、最多超前 5 分钟的结果。旧配置残留、错误节点名或严重时钟偏差可能使队列持续被拒绝。先修正原因；若需要换配置或丢弃无法接收的旧队列，停止 agent，备份旧文件，再指定新的 `--spool` 路径启动。

## Docker

仓库提供本地构建配置，没有预发布的公共镜像。

```sh
export PROBE_DASHBOARD_TOKEN="$(openssl rand -hex 24)"
docker compose up --build -d
```

Compose 默认只发布宿主机的 `127.0.0.1:8080`，历史写入命名卷。在网页中输入环境变量设置的看板令牌。远程使用仍需 HTTPS 反向代理。不要把令牌提交到仓库。

## API 与开发

- [API 说明](docs/api.md)
- [贡献指南](CONTRIBUTING.md)
- [安全说明](SECURITY.md)

```sh
make test       # go test -race ./... 与 go vet ./...
make build     # 当前平台二进制
make fmt       # Go 格式化
```

测试使用本地 HTTP、DNS 和 TLS 测试服务，不依赖第三方线上站点。CI 执行格式检查、race 测试、vet 和编译。

```text
cmd/probe/          命令行入口
internal/probe/     配置、检测引擎与结果模型
internal/service/   调度、API、远程节点与嵌入式网页
internal/storage/   有界原子文件存储
examples/           可运行的配置
docs/               接口说明
```

## 当前限制

这是检测工具的开源起点，尚未提供 ICMP / MTR、告警通知、浏览器自动化、配置热更新、多租户、计费和长期时序数据库。看板“通过率”按当前保留样本计算，**不等于固定时间段 SLA**；断线期间的实时全局结果不可用。节点凭据代表上报权限，系统无法证明已授权节点上报的数据一定真实。

后续方向：可插拔存储、告警规则、配置版本管理、指标导出与更多协议检测。具体实现以合并的代码为准。

## English overview

Shishice Probe is a self-hosted, multi-node synthetic monitoring tool written in Go, using only the standard library. It checks HTTP, DNS, TCP and TLS, includes an embedded dashboard, and supports independent agents with bounded persistent upload queues. Bring your own nodes. This early version is intended for small deployments, not large-scale historical analytics or contractual SLA reporting.

Run `go run ./cmd/probe serve --config examples/checks.json`, then open `http://127.0.0.1:8080`. Use `probe run --json` for one-shot checks and `probe agent --help` for remote agents. Remote ingestion requires node-specific tokens; use HTTPS. Contributions and issues in English or Chinese are welcome.

## License

[MIT](LICENSE) · Copyright (c) 2026 allenqi666888
