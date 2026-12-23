# Content-Service（Go）

本服务负责内容的存储与读取：内容以 sha256 寻址，按路径提供原文件、指定档位的缩略图、元信息与按内容计算的属性。

> 当前实现是 Go 服务，本文件是它的对外契约与运行说明。[ContentService.NET](../ContentService.NET/README.md) 已归档，仅保留历史实现与行为对照，不再作为规范来源。

## 1. 签名算法（用于对接）

- key：`URL_SIGNATURE_KEY` 原文的 ASCII 字节，不做 base64 解码；非 ASCII 字符按 .NET `Encoding.ASCII` 的规则替换为 `?`。
- 被签串：`v1|{method}|{path}|{expiresAt}`，其中 `path` 是请求 URL 的路径，`expiresAt` 是 Unix 秒。
- sig：`base64url(HMAC-SHA256(key, 被签串))`，不带 `=` padding。

除 `/livez`、`/readyz` 外，资源端点的查询参数 `expires` 和 `sign` 必须携带有效签名。`expires` 必须严格晚于当前时间；缺失或错误的签名返回 403，`expires` 不是十进制整数返回 400。主机名不进入被签串，验签不依赖请求的 scheme/host。

## 2. 约定

### 2.1 路由

| 方法 | 路由 | 说明 |
| --- | --- | --- |
| GET / HEAD | `/livez`、`/readyz` | 探活，无认证 |
| GET | `/{sha256}` | 原文件 |
| HEAD | `/{sha256}` | 原文件的预检 |
| GET | `/{sha256}/raw` | 媒体服务回源的原始字节 |
| GET | `/{sha256}/metadata` | 元信息（大小、类型） |
| GET | `/{sha256}/thumbnail/{spec}` | 缩略图，语法见第 4 节 |
| GET | `/{sha256}/computed/{property}` | 按内容算出的属性，见第 8 节 |
| PUT | `/{sha256}` | 登记一份内容 |

除探活外，所有资源端点都只在被签 URL 上可达。

`HEAD` 只在原文件与探活路由上提供；其他资源路由上的 `HEAD` 返回 405。`/{sha256}/raw` 是媒体服务回源专用的签名路径：只验签并返回原始字节（`application/octet-stream`），不触发嗅探，避免“读文件 → 嗅探类型 → 读文件”的递归；它忽略 Range 和条件请求；内容存在且签名有效时总是返回 200 与完整 `Content-Length`，不提供 `ETag`。

### 2.2 判定顺序

判定顺序固定为 **形状 → 签名 → 存在性 → 条件请求 → 业务**：

1. **形状**：路径参数（`sha256`、`spec`、`property`）与查询参数（`expires`、`fileName`）的形式不合法时返回 **400**。形状判定不依赖秘密，先于验签。
2. **签名**：签名缺失、与请求方法 / 路径 / 失效时刻不符，或已过期，返回 **403**。
3. **存在性**：内容不存在时返回 **404**，先于条件请求与缓存。
4. **条件请求**：条件头命中时返回 **304**；`Range` 场景见第 3 节。
5. **业务**：其余情况进入各端点自身的逻辑。

### 2.3 响应约定

- 错误体统一为 `application/problem+json`（`type` / `title` / `status` / `detail`，必要时 `errors`），文案按 `Accept-Language` 在 `en-us` / `zh-cn` 间协商。
- 内容读取的成功响应带 `ETag`、长缓存指令 `Cache-Control: private, max-age=31536000, immutable`；二进制响应带 `Content-Length`。失败响应不带该缓存指令。
- 支持 `If-None-Match`（弱比较与 `*`）：命中时返回 304 且不带响应体，仍带 `ETag` 与缓存指令。
- 仅原文件与缩略图的 GET 支持 `Range`：至多处理一个区间；多段或非法 Range 被忽略并返回 200 全文；合法但无法满足的 Range 返回无响应体的 416，带 `Content-Range: bytes */N`、`Content-Length: 0` 与 `Accept-Ranges: bytes`；`If-Range` 为弱 ETag 或不匹配的 ETag 时忽略 Range（实现不提供 `Last-Modified`，日期或非法值不阻断 Range）；`If-Match` 强比较不匹配返回 412。
- **存在性先于条件请求**：内容已不存在时，携带旧 `ETag` 的请求仍返回 404 而非 304。`ETag` 由内容标识推导、不含秘密；若允许它越过存在性判定，将使“内容已删除”与“内容未变更”无法区分。
- `HEAD /{sha256}` 忽略 `Range`（见第 6 节）。所有响应带 `X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`X-Frame-Options: DENY`，并带 `Content-Language` 与 `Vary: Accept-Language`。
- CORS 只对 `ALLOWED_ORIGINS` 中精确匹配的 `Origin` 回显 `Access-Control-Allow-Origin`；预检返回 204，允许 `GET, HEAD, PUT` 与 `Content-Type, If-None-Match, Range` 请求头。

### 2.4 媒体服务与回源地址

媒体类型嗅探、缩略图与 pHash/aHash 由 `MEDIA_SERVICE_URL` 指向的同级 [media-service](../media-service/README.md) 提供。本服务为每次媒体调用签发一个有效期 5 分钟的 `/{sha256}/raw?expires=…&sign=…` 回源 URL。回源 URL 的 scheme/host 取自请求：`X-Forwarded-Proto` 与 `X-Forwarded-Host` 的首个值优先，否则按 TLS 与 `Host` 推导。media-service 的 `ALLOWED_ORIGINS` 必须允许该来源，否则媒体调用会失败并返回 503。本服务的 `ALLOWED_ORIGINS` 则只控制浏览器 CORS。

## 3. `GET /{sha256}`

取原文件的字节。

**路径参数**：`sha256` 为目标内容的 sha256。

**查询参数**：`expires`（Unix 秒整数，必需）与 `sign`（base64url 签名，必需），要求见第 1 节。

**语义**：判定内容存在性后，条件头命中则返回 304，否则流式返回字节；支持 `Range` 分段获取。

**响应**：

- 200：响应体为文件字节；响应头含 `Content-Type`（内容的类型）、`Content-Length`、`ETag`（该 sha256 的带引号强标签）与 `Cache-Control: private, max-age=31536000, immutable`；
- 206：带有效单段 `Range` 时返回对应分段，带 `Content-Range`、该分段的 `Content-Length` 与 `Accept-Ranges: bytes`；
- 304：`If-None-Match` 命中时不返回响应体，仍带 `ETag` 与缓存指令；
- 416：合法但无法满足的 Range（包括空文件带 Range）时返回无响应体的 416；多段或语法非法的 Range 会被忽略并返回 200 全文。

**状态码**：200 / 206 / 304 / 412 / 416；400（`sha256` 或 `expires` 形式不合法）/ 403（签名缺失、不符或已过期）/ 404（内容不存在）。

## 4. `GET /{sha256}/thumbnail/{spec}`

按需生成的缩略图。

**路径参数**：

- `sha256`：源内容的 sha256；
- `spec`：`{宽}x{高}q{质量}`，三段合并在同一路径段内，均不可省略，例如 `384x216q45`。宽与高为**精确输出尺寸**，各自落在 `[1, 2048]`；质量为编码质量，落在 `[1, 100]`；数字不允许前导零。生成时按目标宽高比取源图的最大内接矩形（横图与方图居中、竖图取顶部）后缩放到该尺寸。

**查询参数**：同第 1 节。凭证与原文件的不通用（路径不同）。

**语义**：判定源内容存在性后（不存在则 404，且先于缓存——缓存中已有该档也不返回），条件头命中则返回 304；其后按缓存命中情况直接返回，或生成一次并记入缓存。

**响应**：

- 200：响应体为缩略图字节，`Content-Type: image/webp`；`ETag` 由内容标识与档位共同决定（不同档位互不影响条件请求）；
- 206 / 304 / 412 / 416：条件与 Range 语义同第 3 节；
- 422：该档无法生成；503：生成超时，可重试。

**状态码**：200 / 206 / 304 / 412 / 416；400（`spec` 形式不合法）/ 403 / 404（源内容不存在）/ 422 / 503。

## 5. `GET /{sha256}/metadata`

查一份内容的大小与类型。

**路径参数**：`sha256` 为目标内容的 sha256。**查询参数**：同第 1 节，凭证与取字节的不通用（路径不同）。

**语义**：判定存在性后，条件头命中则返回 304，否则返回 200。

**响应**：

- 200：`Content-Type: application/json; charset=utf-8`，`ETag` 取该 sha256，响应体与上传登记的响应**形状一致**：

```json
{
  "sha256": "368dea203e436197d292b66f9e33005cb81300a16c761bb1aa90372c77e043df0",
  "sizeInBytes": 32768,
  "contentType": "image/jpeg"
}
```

- 304：不返回响应体，仍带 `ETag` 与缓存指令。

**状态码**：200 / 304；400 / 403 / 404。

## 6. `HEAD /{sha256}`

原文件的预检，供先查询后获取的场景使用。

**路径参数**：`sha256` 为目标内容的 sha256。**查询参数**：同第 1 节；方法固定为 `HEAD`，凭证与读取的不通用。

**语义**：判定存在性后，条件头命中则返回 304，否则返回 200。仅处理 `If-None-Match`，不处理 `Range` 或 `If-Range`。

**响应**：

- 200：无响应体；`Content-Length`、`Content-Type` 与 `ETag` 和同一文件的原文件读取一致，但不带 `Accept-Ranges`；
- 304：不返回响应体，仍带 `ETag` 与缓存指令。

**状态码**：200 / 304；400 / 403 / 404。

缩略图、元数据、computed 与 raw 路径上的 `HEAD` 返回 405（带 `Allow: GET`）。

## 7. `PUT /{sha256}`

按内容寻址登记一份内容。请求体为裸字节，路径上的 sha256 是登记方的**声明**。

**路径参数**：`sha256` 为所声明的内容 sha256。

**查询参数**：`expires`、`sign` 见第 1 节；另有：

| 参数名 | 类型 | 必需 | 说明 | 示例 |
| --- | --- | --- | --- | --- |
| `fileName` | 字符串 | 否 | 原始文件名，含扩展名、不含目录；空串、纯空白、含斜杠/反斜线或控制字符非法；不参与签名 | `?fileName=a.png` |

`fileName` 仅在文件头无法判定类型时用于按扩展名推断。

**请求体**：裸字节，上限由 `MAX_BLOB_SIZE` 配置（默认 256 MiB），超过则返回 413。

**语义**：

- 该 sha256 已登记时返回 **200**，直接给出既有元信息，不重复写入、也不读取本次请求体——同一份内容重传是幂等的；
- 未登记时先落暂存并重新计算 sha256：与声明不符返回 **422**，并在响应中给出实算值；相符才移入正式位置；
- 并发登记同一份内容时合并为一次落盘，**仅实际执行落盘的一次返回 201**，其余返回 200；
- 任何路径下已存在的字节都不会被覆盖：同一 sha256 按定义即同一份内容；
- 类型判定优先读取文件头，其次按 `fileName` 的扩展名推断，两者皆不可得时使用兜底类型；
- 新建时的 `Location` 是这份内容的绝对地址（按请求的 scheme 与 host 拼出，不含签名）；已存在时返回 200 不带 `Location`。

**响应**：201（新建）/ 200（已存在），两者响应体相同：

```json
{
  "sha256": "368dea203e436197d292b66f9e33005cb81300a16c761bb1aa90372c77e043df0",
  "sizeInBytes": 32768,
  "contentType": "image/jpeg"
}
```

**状态码**：201 / 200；400（`sha256` 或 `fileName` 形式不合法）/ 403 / 413（请求体超过上限）/ 422（声明与实算不符）/ 503（等待落盘超时）。

## 8. `GET /{sha256}/computed/{property}`

按内容算出的附加信息。此类值不在登记时计算，而在首次请求时计算并缓存，因此不应视为无代价的元数据字段。

**路径参数**：`sha256` 为目标内容的 sha256；`property` 为长度 `[1, 255]` 的单行文本，无效路径返回 400。名称是否被支持由服务端判定：不支持的属性返回 **422**（而非 400），因为支持范围随实现演进，属语义范畴。

**查询参数**：同第 1 节。`property` 进入被签路径，不同属性的凭证不通用。

**支持的属性**：

| 属性 | 含义 | 取值形式 |
| --- | --- | --- |
| `sha1` | 内容摘要 | 小写十六进制 |
| `md5` | 内容摘要 | 小写十六进制 |
| `phash` | 图像的感知哈希 | 16 位小写十六进制，左补 0 |
| `ahash` | 图像的均值哈希 | 16 位小写十六进制，左补 0 |

感知哈希仅对图片有效：非图片内容返回 422，且该结果会被缓存，同一内容不再重算——“该属性无法从这份内容得出”是内容自身的性质，而非暂时状态。

**语义**：判定存在性后，缓存命中则直接返回，未命中则计算一次并写入；属性名不支持时返回 422 且不记入缓存；计算得出“无法得到”时返回 422 并记入缓存。

**响应**：200 带 `ETag`（由内容标识与属性名共同决定，与其它端点互不影响）及如下 JSON；304 不返回响应体，仍带 `ETag` 与缓存指令。

```json
{
  "sha256": "368dea203e436197d292b66f9e33005cb81300a16c761bb1aa90372c77e043df0",
  "property": "md5",
  "value": "5f498e09299af6e948c61b750b29118f"
}
```

**状态码**：200 / 304；400（`sha256` 或 `property` 形式不合法）/ 403 / 404；422（属性名不被支持，或该属性无法从这份内容得出）。

## 9. 内容的语义

- **内容寻址**：定位只认 sha256，不认文件名与登记方。同一份内容全局仅存一份，写入天然幂等；
- **不可变**：已写入的字节不会被修改或覆盖，也没有删除端点。数据只增不减，回收属于运维职责；
- **档位**：缩略图由尺寸与质量三段共同定位。该档位既在被签串中，也是缓存键的一半，客户端只能原样使用签发方给出的取值；
- **缓存与失败记录**：生成结果按（内容，档位）与（内容，属性）记入缓存，命中即返回，不重新计算。“内容本身不可处理”的结论会被永久缓存，此后同一请求直接失败，直至缓存被清理——此类失败重试只会重复消耗资源，而该入口可被反复触发。“暂时未成功”（超时、资源不足）不记入缓存，可以重试；
- **并发与背压**：同一档位的并发请求合并为一次生成，跨档位生成与计算共享 32 个并发名额，取帧等子进程数量由 media-service 另行限制；过载时明确拒绝或超时，不做无界排队；
- **缓存指令**：内容不可变且 URL 固定，故成功响应给予长缓存与 `immutable`。取 `private` 而非 `public`：URL 上带有签名，共享缓存会将其留存并在签名失效后继续发出。

## 10. 数据布局与缓存

- `DATA_DIR/blob/aa/bb/{sha256}`：内容，按 sha256 前四个十六进制字符分两层存放；
- `DATA_DIR/temp`：上传时的暂存文件；
- `DATA_DIR/cache.db`：bbolt 缓存库，保存元信息、缩略图、computed 属性与失败标记；
- 启动时递归收紧 `DATA_DIR` 下目录为 `0700`、普通文件为 `0600`，`cache.db` 为 `0600`。

Go 实现使用 bbolt 单文件 `cache.db`（bucket `cache`，键带一个 `0x00` 前缀以表示空键），没有 TTL 或淘汰逻辑。它与归档 .NET 实现的 RocksDB 目录或 SQLite `cache.db` 都不兼容，不能混用缓存文件。

## 11. 构建、运行与配置

先启动同级 [media-service](../media-service/README.md)。它的 `ALLOWED_ORIGINS` 是回源白名单，必须允许本服务生成的回源 URL 来源；本服务的 `ALLOWED_ORIGINS` 是浏览器 CORS 白名单。

```powershell
.\scripts\build.ps1
go run ./cmd/content-service --data-dir ./data --url-signature-key replace-me --allowed-origins http://127.0.0.1:5173 --media-service-url http://127.0.0.1:18200 --addr 127.0.0.1:8080
```

`scripts/build.ps1` 生成四个 `dist/content-service-<platform>-<arch>` 目标（Windows 产物带 `.exe`），固定 `CGO_ENABLED=0`、`-trimpath` 与 `-ldflags "-s -w"`，并通过 `-X main.version` 注入版本；`-Version` 默认 `dev`，启动日志的 `version` 字段会显示该值。根目录 [Dockerfile](Dockerfile) 使用 `golang:1.27.5-alpine` 构建、`gcr.io/distroless/static-debian13` 运行，支持 `VERSION` 与 `GOPROXY` 构建参数。

所有环境变量都有对应的 CLI 参数；优先级为 CLI 参数 > 环境变量 > 默认值。`--help` 列出完整参数。`URL_SIGNATURE_KEY` 也可以用 `--url-signature-key` 传入，但会出现在进程参数中；生产环境建议使用环境变量。配置加载成功后，`URL_SIGNATURE_KEY` 会立即从进程环境移除，避免被后续子进程继承。

| 环境变量 | CLI 参数 | 说明 | 默认值 |
| --- | --- | --- | --- |
| `DATA_DIR` | `--data-dir` | 数据目录：blob、temp 与 cache.db 的根 | `/data` |
| `URL_SIGNATURE_KEY` | `--url-signature-key` | 签名密钥原文，按 ASCII 取字节，不做 base64 解码；不可为空 | 无，必填 |
| `ALLOWED_ORIGINS` | `--allowed-origins` | 浏览器跨源放行来源，逗号分隔并精确匹配 `Origin`；留空表示同源部署 | 空 |
| `MAX_BLOB_SIZE` | `--max-blob-size` | 请求体上限（字节） | 268435456（256 MiB） |
| `MEDIA_SERVICE_URL` | `--media-service-url` | 媒体服务基地址；必须是绝对 http(s) URL | `http://127.0.0.1:18200` |
| `ADDR` | `--addr` | 监听地址（host:port）；非空时优先 | 空 |
| `ASPNETCORE_URLS` | `--aspnetcore-urls` | 分号分隔的监听 URL；`ADDR` 为空时取首个可解析 URL 的 host:port | 空 |
| `HOST` | `--host` | 监听主机；前两项都为空时与 `PORT` 组合 | 空 |
| `PORT` | `--port` | 监听端口；前两项都为空时与 `HOST` 组合 | `8080` |
| `TRUSTED_PROXIES` | `--trusted-proxies` | 只用于解析访问日志 `client_ip` 的可信代理，逗号分隔的 IP 或 CIDR | `127.0.0.1/32,::1/128` |

监听地址依次取 `ADDR`、`ASPNETCORE_URLS` 中首个 URL 的 host:port、`HOST:PORT`。`client_ip` 只在直连对端属于 `TRUSTED_PROXIES` 时才读取 `X-Forwarded-For`：从右向左跳过可信代理，第一个不可信地址即客户端；没有该头时再使用 `X-Real-IP`，否则使用直连地址。该设置不改变回源 URL 使用的 scheme/host 规则。`HOST` 非空时必须是合法 IP 字面量，`PORT` 必须是 1–65535 的整数；两者只在 `ADDR` 与 `ASPNETCORE_URLS` 均未指定时校验。

## 12. 日志、语言与就绪

- 日志为 JSON，输出到 stdout，每条记录带 `timestamp`（RFC 3339）与 `service`。访问日志一行请求一条，含 `client_ip`、`method`、`path`、`status`、`duration_ms`；`/livez` 不记录。
- 启停日志为 `server started`、`shutdown signal received` 与 `server shutdown`。优雅关闭等待 5 秒，超时以退出码 254 结束；关闭缓存失败时退出码为 255。`server started` 的 `version` 来自构建注入，默认 `dev`。
- 响应默认语言为 `en-us`，按 `Accept-Language` 在 `en-us` / `zh-cn` 间协商；所有响应带 `Content-Language` 与 `Vary: Accept-Language`。problem detail 的 `title` 和 `detail` 按所选语言输出。
- `GET /livez` 始终返回 200 且不写访问日志；`GET /readyz` 校验 `DATA_DIR` 权限、探针文件的创建/写入/读回/删除，以及 bbolt 缓存的写入、读回与删除。任一步失败返回 503，详细错误只写日志。

同键并发合并使用官方扩展库 [`golang.org/x/sync/singleflight`](https://pkg.go.dev/golang.org/x/sync/singleflight)：其 `DoChan` 配合每个调用方自己的等待超时/取消，工厂在脱离调用方取消的 context 上运行。

## 13. 目录

| 路径 | 职责 |
| --- | --- |
| `cmd/content-service` | 进程入口：配置加载、缓存/仓库/媒体客户端组装、HTTP 服务与优雅退出 |
| `internal/httpapi` | 路由、CORS、签名校验顺序、problem details、ETag/If-None-Match、Range、回源 URL 签发 |
| `internal/blob` | 探测/上传/缩略图/计算属性流程、singleflight 单飞、32 路计算信号量与超时 |
| `internal/media` | 媒体服务 HTTP 客户端：文件类型、图片/视频缩略图、pHash/aHash |
| `internal/repo` | 内容寻址本地仓库、临时文件校验后改名、元信息缓存 |
| `internal/cache` | bbolt 持久化键值缓存 |
| `internal/sign` | v1 HMAC-SHA256 临时 URL 签名 |
| `internal/config` | 环境变量与 CLI 参数加载、校验 |
| `internal/datadir` | 数据目录权限收紧与就绪探测 |
| `internal/logging` | 带 `timestamp` 与 `service` 字段的 JSON logger |
| `i18n` | 内嵌中英文文案与 `Accept-Language` 协商 |
| `scripts/build.ps1` | 四目标静态构建与版本注入 |
| `Dockerfile` | 多阶段静态镜像构建 |

## 14. 测试

```powershell
go test ./...
go test -race ./...
golangci-lint run ./...
```

单元测试使用 `httptest` 模拟媒体服务与回源请求，不依赖外部进程。

黑盒套件位于归档的 [ContentService.NET/tests_webapi/content](../ContentService.NET/tests_webapi/content/TEST_BRIEF.md)，启动方式与环境变量见该说明。编写用例须遵守一条约束：**成功路径必须使用每次运行都不同的字节或尺寸**。失败会被永久缓存，共享样本的某一档一旦被记为失败，该档即无法再测出成功，替换源文件亦无效；更换字节即更换内容标识，更换不了字节的样本（如视频）则更换档位。

`ContentService.NET/` 作为归档实现保留，仅供行为对照；当前运行与开发以本目录为准。
