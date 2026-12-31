# 从旧版 Content-Service 迁移

本文面向仍运行旧版 Go CS 的部署。旧版以 `DATA_DIR/ns-{namespace}/blob/aa/bb/{sha256}` 保存原件、`cache.db` 保存缓存，并用 `URL_SIGNATURE_KEY` 与 `POST /sign` 签发资源 URL。当前接口与配置以 [README.md](README.md) 为准。更早的无 namespace Go 版本或归档的 .NET 版本缺少 namespace 映射，数据迁移需额外指定归属，缓存全部重建。

## 1. 设计差异

| 主题 | 旧版 | 新版 |
| --- | --- | --- |
| 原件存储 | 本地 `DATA_DIR` | 单个 S3 桶，键 `{namespace}/{sha256}` |
| 缩略图 | 与 `cache.db` 缓存 | S3 `_cache/{namespace}/{sha256}/thumbnail/{width}x{height}@{quality}.webp` |
| 资源鉴权 | token 只在 `POST /sign` 使用；资源 URL 带 `expires`、`sign` | 每个资源请求直接使用 `Authorization: Bearer` |
| 读取 | CS 校验签名后直接返回字节，处理 Range 与条件请求 | `GET` 返回 307，Location 为 S3 预签名 GET；Range 与条件请求交给 S3 |
| 存在性与元信息 | `GET .../metadata` 返回 JSON；`HEAD` 只返回头部 | 只保留 `HEAD .../{sha}`，返回 `Content-Type`、`Content-Length`、`ETag` |
| 缩略图读取 | `.../thumbnail/{w}x{h}q{q}` 返回 WebP 字节 | `.../thumbnail/{w}x{h}@{q}`，返回 307；缓存缺失时先经 MS 生成 |
| 上传 | 已存在返回 200 且不读请求体；响应带 JSON | 每次读取并校验请求体；新建 201、已存在 204，无响应体；摘要不符 422 |
| 属性 | `.../computed/{sha1,md5,phash,ahash}` | 无此路由，业务直接调用 MS |
| 媒体回源 | CS 签发 `/raw` | MS 使用 `S3_INTERNAL_ENDPOINT` 的预签名 GET |
| 缓存 | bbolt `cache.db`，含永久失败标记 | 仅成功的缩略图 WebP；不缓存失败 |

CS 只负责鉴权、摘要校验、MS 编排与签名；文件字节、Range、条件响应、下载错误均由 S3 提供。

## 2. 前置条件

1. 准备私有 S3 桶，开启 path-style 与 SigV4。CS 凭据需要 `HeadBucket`、对象 `HEAD`/`GET`、条件 `PUT`；不需要删除权限。确认匿名访问被拒、不存在的对象返回 404、`If-None-Match: *` 能阻止覆盖，且各主机时间同步。部分存储需要额外授予 `ListBucket` 才能得到 404。
2. 先部署新版 MS。它必须提供 `POST /file/type`、图片与视频缩略图 GET，并安装 ffmpeg/ffprobe。MS 的 `ALLOWED_ORIGINS` 必须放行 `S3_INTERNAL_ENDPOINT`（未设置时即 `S3_ENDPOINT`）；CS 的 `ALLOWED_ORIGINS` 只控制浏览器访问 CS。
3. 确认浏览器可达 `S3_ENDPOINT`、CS 与 MS 可达 `S3_INTERNAL_ENDPOINT` 以及 `MEDIA_SERVICE_URL`。S3 前面若有反向代理，必须保留签名时的 Host、路径与查询串。
4. 冻结旧版写入或安排增量同步，备份 `DATA_DIR/config.json` 与旧版二进制。旧数据目录保持原样，供回滚使用；`cache.db` 不迁移。
5. 浏览器需要直接访问 S3 时，配置 S3 CORS，建议使用不带 Cookie 的独立下载域名。缓存生命周期规则只作用于 `_cache/`；清理原件时也必须清理 `_cache/{namespace}/{sha256}/`，否则已缓存的缩略图仍可取。

## 3. 配置与令牌

### 3.1 环境变量与参数

| 项目 | 旧版 | 新版 |
| --- | --- | --- |
| 签名 | `URL_SIGNATURE_KEY` 必填 | 移除 |
| 数据目录 | `DATA_DIR` 保存 blob、temp、cache.db、config.json | `DATA_DIR` 只读取 `config.json`；上传暂存于系统临时目录 |
| S3 | 无 | `S3_ENDPOINT` 必填；`S3_INTERNAL_ENDPOINT` 默认同前者；`S3_ACCESS_KEY`、`S3_SECRET_KEY` 必填；`S3_REGION` 默认 `us-east-1`；`S3_BUCKET` 默认 `content-blob` |
| 监听 | `HOST`、`PORT`；更早已废弃的 `ADDR`、`ASPNETCORE_URLS` | 仅 `HOST`、`PORT` |
| MS | MS 放行 CS 的对外来源 | MS 放行 `S3_INTERNAL_ENDPOINT` 的来源；`MEDIA_SERVICE_URL` 不变 |
| CORS | `ALLOWED_ORIGINS` | CS 的 `ALLOWED_ORIGINS` 不变；S3 下载所需的 CORS 单独在 S3 配置 |
| 其它 | `MAX_BLOB_SIZE`、`TRUSTED_PROXIES` | 不变 |

`S3_ENDPOINT` 是返回给客户端的下载源，按该 Host 签名；`S3_INTERNAL_ENDPOINT` 供 CS 访问存储与 MS 回源。两者可以是同一地址。

若曾部署过工作区里的双桶 S3 版本，迁移时把 `S3_BLOB_BUCKET` 的值改配到 `S3_BUCKET`；旧 `S3_ENDPOINT` 改配到 `S3_INTERNAL_ENDPOINT`，旧 `S3_PUBLIC_ENDPOINT` 改配到 `S3_ENDPOINT`；删除 `S3_CACHE_BUCKET`、`S3_CACHE_ACCESS_KEY`、`S3_CACHE_SECRET_KEY`。缓存桶不迁移。

### 3.2 令牌配置

`DATA_DIR/config.json` 采用新结构：

```json
[
  {
    "token": "<保留原 token 值>",
    "namespaces": ["our-space"],
    "actions": ["read", "put"]
  }
]
```

1. 删除每个条目的 `id`；日志的 `token_id` 改为 token 的 SHA-256 小写十六进制摘要最短唯一前缀（至少 6 位），使用配置 `id` 的日志筛选或告警需要同步调整。
2. 从 `actions` 删除 `delete`；只含 `delete` 的条目整体删除。`delete` 不是合法 action，没有删除接口。
3. 保留原 `token` 字符串可避免下游更换凭据。空 token、含空白 token、重复 token、空 namespaces/actions、非法或重复 namespace、重复 action、未知字段都会导致启动失败。
4. namespace 只允许小写字母、数字和短横线，长度 1–63，首尾为字母或数字；读取权限（`read`）覆盖 GET 与 HEAD，`put` 覆盖 PUT。
5. 新 CS 与旧 CS 的 `config.json` 结构不兼容。建议为新 CS 单独准备 `DATA_DIR`（只需 `config.json`），不要原地修改旧目录，以便旧版重启与回滚。配置仅在启动时加载。

## 4. 切换顺序

1. 部署新版 MS，确认 `/functions` 中存在 `POST /file/type` 与图片、视频缩略图 GET；用合法 `S3_INTERNAL_ENDPOINT` 来源实测一次回源。
2. 准备 S3 桶、凭据、CORS 与 `_cache/` 生命周期。
3. 用单独端口与独立 `DATA_DIR` 启动新 CS，确认 `/livez`、`/readyz` 为 200。此时旧 CS 继续提供旧接口。
4. 暂停旧版写入，按第 5 节迁移原件并在新 CS 上验证；再处理迁移窗口内的增量。
5. 部署下游调用方改造（第 6 节），把流量切到新 CS。新旧资源 URL 路径相同但语义不兼容，不能在同一入口按请求混跑；应使用不同端口/域名并整体切换，或由网关按版本分流。
6. 稳定后归档旧服务与旧 `DATA_DIR`。确认新数据已备份且缩略图可重建前，不删除旧数据。

## 5. 数据迁移

旧版原件位置与新版 S3 键：

```text
DATA_DIR/ns-{namespace}/blob/aa/bb/{sha256}   ->   s3://{S3_BUCKET}/{namespace}/{sha256}
```

1. 枚举 `DATA_DIR/ns-{namespace}/blob/aa/bb/{sha256}`。只迁移满足以下条件的文件：所在目录的 namespace 合法；文件名为 64 位小写十六进制；文件实际 SHA-256 与文件名一致。不合格的文件列出并人工处理，不进入新桶。
2. 忽略 `temp/`、`cache.db` 以及旧缩略图、computed 结果和失败标记。旧缓存与新格式不兼容，缩略图由新服务按新规格重新生成。旧 `cache.db` 中的元信息也不迁移，内容类型在上传时由 MS 重新探测。
3. 若来源是更早的无 namespace 版本或 .NET 版本，先为每份数据指定 namespace；新版路径必须带 namespace。同一 SHA 在多个 namespace 可见时，每个 namespace 都要写入各自的对象。
4. 推荐通过新 CS 的 `PUT /n/{namespace}/{sha256}` 上传：使用对该 namespace 有 `put` 权限的 Bearer token，请求体为原始字节，可按需带 `fileName`。201 与 204 均表示成功；每份请求体都会校验 SHA-256，摘要不符返回 422。`MAX_BLOB_SIZE` 必须不小于最大的旧文件。并发上传由 CS 限制为每实例 8 个；迁移工具应控制并发并记录结果。
5. 若自行直接写 S3，键必须是 `{namespace}/{sha256}`，必须写入正确的 `Content-Type` 并带上 `If-None-Match: *`。新 CS 对已存在的键先做 HEAD 并返回 204，不会重新嗅探类型，因此错误类型不会被 CS 自动修正。
6. 冻结旧版写入后做一次增量扫描，确认迁移窗口内新增的文件已全部处理。按 namespace 核对文件数量与总字节数，并抽样用新 CS HEAD 比对大小、类型，用 GET 下载核对 SHA-256。可对新规格请求缩略图，确认 MS 生成成功。
7. 新 CS 与 MS 没有删除接口；运维清理原件时同时删除 `_cache/{namespace}/{sha256}/`。缓存命中发生在检查原件之前，只删原件会留下仍可获取的缩略图。

## 6. 下游调用方改造

| 场景 | 旧版 | 新版 |
| --- | --- | --- |
| 获取下载地址 | `POST /sign`（Bearer token）返回签名 URL | 直接 `GET /n/{namespace}/{sha256}`，带 Bearer；返回 307 与 `Location` |
| 下载/分段 | GET 签名 URL，Range、条件头发给 CS | GET `Location`（S3），Range、条件头发给 S3；不要带 CS 的 Authorization |
| 上传 | 先 `/sign` 再 PUT 签名 URL；200/201 带 JSON | 直接 `PUT /n/{namespace}/{sha256}`，Bearer 鉴权，请求体为裸字节；201 新建、204 已存在，无响应体；可带 `fileName` |
| 元信息 | `GET .../metadata` 返回 JSON | `HEAD .../{sha256}`，读取 `Content-Type`、`Content-Length`、`ETag` |
| 缩略图 | `.../thumbnail/384x216q45` 返回字节 | `.../thumbnail/384x216@45`，返回 307 |
| 计算属性 | `GET .../computed/{property}` | 业务直接调用 MS |
| 媒体回源 | `/raw` | 无；MS 从 S3 预签名地址读取 |

- 下载地址默认 5 分钟内有效。调用方应关闭自动重定向，取 307 的 `Location` 返回给客户端，不得把 CS 的 `Authorization` 发给 S3。不要把 Bearer token 下发给浏览器。
- `GET` 原件不检查对象是否存在，307 不代表存在；存在性用 `HEAD`。过期后重取地址；视频后续 Range 请求过期同样需要重取。
- 缩略图冷请求可能等待 MS 处理完成后才返回 307，客户端与反向代理的超时必须覆盖生成时间。缩略图不支持 HEAD。
- 计算属性改为调用 MS：`GET /file/md5`、`GET /image/perceptual-hash`、`GET /image/average-hash`、`GET /image/difference-hash`。MS 没有 SHA-1 接口，需要时下载原件自行计算。MS 的 GET 接口以无 padding 的 base64url `src` 传源 URL，`src` 来源必须在 MS 的 `ALLOWED_ORIGINS` 内；图片接口也接受完整图片的二进制 POST。可用 CS 返回的 S3 预签名地址作为 `src`。
- 错误语义：401 为缺少或错误的 Token，403 为 Token 有效但无该 namespace 或 action 权限，400 为参数非法，404 为路由或对象不存在，422 为摘要不符或无法生成缩略图，413 为超过大小上限，503 为 S3/MS 依赖不可用。下载时的 403/404 及错误体由 S3 返回。
- 旧路由 `/sign`、`.../metadata`、`.../raw`、`.../computed/...` 返回 404；旧缩略图语法（如 `384x216q45`）不再被接受；旧签名查询参数 `expires`、`sign` 会被忽略。鉴权先于参数校验：未带 Token 的旧路径请求可能先返回 401。
- 浏览器调用 CS 时，CS 的 `ALLOWED_ORIGINS` 精确控制来源，响应通过 `Access-Control-Expose-Headers` 暴露 `Location`。S3 的 CORS 另行配置，建议下载域名独立且不带 Cookie。
- 新服务不再由 CS 发出长期 `immutable` 缓存头；需要缓存策略时在 S3 对象元数据或 CDN 配置。最终 `ETag` 由 S3 响应决定，CS HEAD 的 `ETag` 不能用作 S3 的 `If-Range`。

## 7. 验证与回滚

- 单元与静态检查：CS、MS 分别运行 `go test ./...`、`go test -race ./...`、`go vet ./...`。
- 真实联调：设置 `CS_INTEGRATION=1` 与专用测试桶后运行 `go test -race ./internal/httpapi -run '^TestS3Media$' -count=1 -v`。不要对生产桶运行写测试。
- 人工冒烟：无 Token 401，越权 403；新对象 PUT 201、重复 PUT 204、错误摘要 422；HEAD 200 且头正确、不存在 404；GET 307 的 Host 为 `S3_ENDPOINT`，下载 SHA-256 一致，Range 返回 206，匿名 S3 访问被拒；新规格缩略图能生成并返回 WebP；旧路由与旧签名不再工作。
- 回滚：切换完成前，旧服务、旧 `DATA_DIR` 与旧 `config.json` 保持可用。新服务不会修改旧数据目录。切换后若新系统已有新写入，回滚需要把这些对象导出回旧布局，或接受这部分丢失；回滚前已签出的 S3 URL 最长 5 分钟后失效。
