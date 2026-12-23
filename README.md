# Content-Service（Go）

本目录是内容服务的 Go 实现，HTTP 契约见仓库根 [README.md](../README.md)。
媒体类型嗅探、缩略图与 pHash/aHash 由同级 `media-service` 计算；本服务负责内容存储与缓存，
并为媒体服务签发短期的 `/{sha256}/raw` 回源 URL。

## 构建与运行

先生成同级 [media-service](../media-service/README.md) 实例。它的 `ALLOWED_ORIGINS` 是回源白名单，
必须包含本服务对外可达的源地址（scheme、host、port）；本服务的 `ALLOWED_ORIGINS` 则是浏览器 CORS 白名单。

```powershell
cd S:\local\repos\content-service\content-service
.\scripts\build.ps1
$env:DATA_DIR = 'S:\local\repos\content-service\data_test_org\validator_out\content-service-webapi'
$env:URL_SIGNATURE_KEY = 'content-service-webapi-test-key!'
$env:ALLOWED_ORIGINS = 'http://127.0.0.1:5173'
$env:MEDIA_SERVICE_URL = 'http://127.0.0.1:18200'
$env:ADDR = '127.0.0.1:8080'
.\dist\content-service-windows-amd64.exe
```

`scripts\build.ps1` 生成四个 `dist/content-service-<platform>-<arch>` 目标（Windows 产物带 `.exe`），
固定 `CGO_ENABLED=0`、`-trimpath` 与 `-ldflags "-s -w"`，并通过 `-X main.version` 注入版本；
`-Version` 默认 `dev`，启动日志的 `version` 字段会显示该值。

本服务按请求的 scheme/host（支持 `X-Forwarded-Proto` 与 `X-Forwarded-Host`）拼出回源源地址，
并以 `URL_SIGNATURE_KEY` 为 `/{sha256}/raw` 签发有效期 5 分钟的 URL。媒体服务的 `ALLOWED_ORIGINS`
必须允许该源地址；否则媒体调用会因回源被拒而返回 503。

## 配置

所有环境变量都有对应的 CLI 参数；优先级为 CLI 参数 > 环境变量 > 默认值。`--help` 列出完整参数。
`URL_SIGNATURE_KEY` 也可以用 `--url-signature-key` 传入，但会出现在进程参数中；生产环境建议使用环境变量。
配置加载成功后，`URL_SIGNATURE_KEY` 会立即从进程环境移除，避免被后续子进程继承。

| 环境变量 | CLI 参数 | 说明 | 默认值 |
| --- | --- | --- | --- |
| `DATA_DIR` | `--data-dir` | 数据目录：blob、temp 与 cache.db 的根 | `/data` |
| `URL_SIGNATURE_KEY` | `--url-signature-key` | 签名密钥原文，按 ASCII 取字节，不做 base64 解码；不可为空 | 无，必填 |
| `ALLOWED_ORIGINS` | `--allowed-origins` | 浏览器跨源放行来源，逗号分隔；留空表示同源部署 | 空 |
| `MAX_BLOB_SIZE` | `--max-blob-size` | 请求体上限（字节） | 268435456（256 MiB） |
| `MEDIA_SERVICE_URL` | `--media-service-url` | 媒体服务基地址；必须是绝对 http(s) URL | `http://127.0.0.1:18200` |
| `ADDR` | `--addr` | 监听地址（host:port）；非空时优先 | 空 |
| `ASPNETCORE_URLS` | `--aspnetcore-urls` | 分号分隔的监听 URL；`ADDR` 为空时取首个非空 host | 空 |
| `HOST` | `--host` | 监听主机；前两项都为空时与 `PORT` 组合 | 空 |
| `PORT` | `--port` | 监听端口；前两项都为空时与 `HOST` 组合 | `8080` |
| `TRUSTED_PROXIES` | `--trusted-proxies` | 只用于解析访问日志 `client_ip` 的可信代理，逗号分隔的 IP 或 CIDR | `127.0.0.1/32,::1/128` |

监听地址依次取 `ADDR`、`ASPNETCORE_URLS` 中首个 URL 的 host、`HOST:PORT`。`client_ip` 只在直连对端属于
`TRUSTED_PROXIES` 时才读取 `X-Forwarded-For`：从右向左跳过可信代理，第一个不可信地址即客户端；没有该头时
再使用 `X-Real-IP`，否则使用直连地址。该设置不改变回源 URL 使用的 scheme/host 规则。
`HOST` 非空时必须是合法 IP 字面量，`PORT` 必须是 1–65535 的整数；两者只在 `ADDR` 与 `ASPNETCORE_URLS` 均未指定时校验。

## 日志与语言

- 日志为 JSON，输出到 stdout，每条记录带 `timestamp`（RFC 3339）与 `service`。访问日志一行请求一条，含
  `client_ip`、`method`、`path`、`status`、`duration_ms`；`/livez` 不记录。
- 启停日志为 `server started`、`shutdown signal received` 与 `server shutdown`。优雅关闭等待 5 秒，
  超时以退出码 254 结束；关闭缓存失败时退出码为 255。`server started` 的 `version` 来自构建注入，默认 `dev`。
- 响应默认语言为 `en-us`，按 `Accept-Language` 在 `en-us` / `zh-cn` 间协商；所有响应带 `Content-Language`
  与 `Vary: Accept-Language`。problem detail 的 `title` 和 `detail` 按所选语言输出。

## 就绪与响应头

- `GET /livez` 始终返回 200 且不写访问日志；`GET /readyz` 校验 `DATA_DIR` 权限、探针文件的创建/写入/读回/删除，
  以及 bbolt 缓存的写入、读回与删除。任一步失败返回 503，详细错误只写日志。
- 启动时递归收紧 `DATA_DIR` 下的目录为 `0700`、普通文件为 `0600`；`cache.db` 为 `0600`。
- 所有响应带 `X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`X-Frame-Options: DENY`。

同键并发合并使用官方扩展库 [`golang.org/x/sync/singleflight`](https://pkg.go.dev/golang.org/x/sync/singleflight)：其 `DoChan` 配合每个调用方自己的等待超时/取消，工厂在脱离调用方取消的 context 上运行。

数据布局：`DATA_DIR/blob/aa/bb/{sha256}` 存内容，`DATA_DIR/temp` 存上传暂存文件，
`DATA_DIR/cache.db` 是 bbolt 缓存库（缩略图 WebP、计算属性与元信息）。

## 目录

| 路径                     | 职责                                                                          |
| ------------------------ | ----------------------------------------------------------------------------- |
| `cmd/content-service`    | 进程入口：配置加载、缓存/仓库/媒体客户端组装、HTTP 服务与优雅退出            |
| `internal/httpapi`       | 路由、CORS、签名校验顺序、problem details、ETag/If-None-Match、Range、回源 URL 签发 |
| `internal/blob`          | 探测/上传/缩略图/计算属性流程、x/sync/singleflight 单飞、32 路计算信号量与超时  |
| `internal/media`         | 媒体服务 HTTP 客户端：文件类型、图片/视频缩略图、pHash/aHash                   |
| `internal/repo`          | 内容寻址本地仓库、临时文件校验后改名、元信息缓存                               |
| `internal/cache`         | bbolt 持久化键值缓存                                                           |
| `internal/sign`          | v1 HMAC-SHA256 临时 URL 签名                                                   |
| `internal/config`        | 环境变量与 CLI 参数加载、校验                                                  |
| `internal/datadir`       | 数据目录权限收紧与就绪探测                                                     |
| `internal/logging`       | 带 `timestamp` 与 `service` 字段的 JSON logger                                |
| `i18n`                   | 内嵌中英文文案与 `Accept-Language` 协商                                       |
| `scripts/build.ps1`      | 四目标静态构建与版本注入                                                       |

## 测试

```powershell
cd S:\local\repos\content-service\content-service
go test ./...
go test -race ./...
golangci-lint run ./...
```

单元测试使用 `httptest` 模拟媒体服务与回源请求，不依赖外部进程。
黑盒套件位于 [ContentService.NET/tests_webapi/content](../ContentService.NET/tests_webapi/content/TEST_BRIEF.md)，启动方式与环境变量见该说明。
