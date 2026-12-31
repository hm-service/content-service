# Content Service

Go 版 CS 按 namespace 和 SHA-256 管理不可变对象。业务服务持有 Bearer Token，客户端只接收短期有效的 S3 下载地址。从旧版迁移见 [MIGRATION.md](MIGRATION.md)，本轮迁移交接见 [HANDOFF.md](HANDOFF.md)。

## 接口

每个资源请求都需要 `Authorization: Bearer <token>`。资源路径必须显式指定 namespace，Token 只用于鉴权。SHA 为 64 位小写十六进制。

| 请求 | 权限 | 成功响应 |
| --- | --- | --- |
| GET /n/{namespace}/{sha} | read | 307，Location 为 S3 GET URL，不预查存在性 |
| HEAD /n/{namespace}/{sha} | read | 200，Content-Type、Content-Length、ETag（带引号的 SHA） |
| PUT /n/{namespace}/{sha}?fileName=pic.png | put | 二进制请求体，201 新建，204 已存在，fileName 可省略 |
| GET /n/{namespace}/{sha}/thumbnail/320x180@80 | read | 307，缓存缺失时先生成 WebP |
| GET 或 HEAD /livez | 无 | 200 |
| GET 或 HEAD /readyz | 无 | 3 秒内 HeadBucket 成功则 200，否则 503，不检查 MS |

宽高各 1–2048，质量 1–100，十进制且无前导零。图片和视频分别调用 MS 的 image/thumbnail 和 video/thumbnail。缩略图不支持 HEAD。

CS 错误采用 application/problem+json，支持中英文。400 参数非法，401 缺少有效凭据，403 权限不足，404 路由或源文件不存在，405 方法错误，413 上传过大，422 摘要不符或无法生成缩略图，503 依赖不可用。原件 GET 即便不存在也会先返回 307，最终状态由 S3 决定。

**下载时的凭据边界**：推荐业务后端关闭自动重定向，取 Location 返回给客户端。跟随 307 时不得把 CS 的 Authorization 转发给 S3，尤其注意同主机不同端口和子域名。URL 在 300 秒内可重复使用，不记录完整 URL，不永久保存。Range 由下载方发给 S3，最终 ETag、CORS、缓存策略和错误格式由 S3 决定。CS 的 HEAD ETag 不可用作 S3 If-Range。

## 部署

1. 启动支持 path-style 和 SigV4 的 S3 服务，创建一个私有桶。CS 需要该桶的 HeadBucket、对象 HEAD/GET、条件 PUT 权限，无需 DeleteObject 权限。确认不存在的对象返回 404，部分存储需要授予 ListBucket。仅让 CS 写入该桶。
2. 启动 MS，将其 ALLOWED_ORIGINS 设置为 S3_INTERNAL_ENDPOINT（未指定时用 S3_ENDPOINT）。CS 的 ALLOWED_ORIGINS 单独控制浏览器跨域。浏览器直接下载时另配 S3 CORS，建议使用独立的无 Cookie 下载域名。
3. 在 DATA_DIR 下创建只读 config.json，替换示例 Token。配置仅在启动时加载。

```json
[
  {"token":"replace-with-random-secret","namespaces":["album"],"actions":["read","put"]},
  {"token":"replace-with-another-secret","namespaces":["album","chat"],"actions":["read"]}
]
```

仅支持 `read` 和 `put` 权限。访问日志中的 `token_id` 取每个 Token 的 SHA-256 小写十六进制摘要的前 6 位。若有冲突，仅对冲突的 ID 延长至各自可区分的最短长度。配置顺序不影响 ID。增删 Token 后前缀可能变化。鉴权使用完整摘要。认证通过但权限不足时仍记录 ID，未认证时该字段为空字符串。

4. 设置环境变量并启动。以下 PowerShell 示例假定密钥已通过运行环境注入。

```powershell
$env:DATA_DIR = './config'
$env:S3_ENDPOINT = 'http://127.0.0.1:8333'
$env:MEDIA_SERVICE_URL = 'http://127.0.0.1:18200'
go run ./cmd/content-service --host 127.0.0.1 --port 8080
```

| 环境变量 | 默认值或用途 |
| --- | --- |
| S3_ENDPOINT | 必填，客户端可达的 HTTP(S) 下载源，不带路径，按此 Host 签名 |
| S3_INTERNAL_ENDPOINT | 默认同 S3_ENDPOINT，供 CS 访问存储和 MS 回源，两者均须可达 |
| S3_ACCESS_KEY / S3_SECRET_KEY | 必填，静态凭据 |
| S3_REGION | us-east-1 |
| S3_BUCKET | content-blob，原件与缓存共用 |
| MEDIA_SERVICE_URL | http://127.0.0.1:18200 |
| DATA_DIR | /data，仅存 config.json |
| MAX_BLOB_SIZE | 268435456 字节 |
| HOST / PORT | 所有接口 / 8080 |
| ALLOWED_ORIGINS | 默认空，逗号分隔的浏览器源 |
| TRUSTED_PROXIES | 127.0.0.1/32,::1/128，用于访问日志 |

S3 客户端使用 AWS SDK for Go v2，采用静态凭据和 path-style SigV4。PUT 使用已校验的 SHA-256 和 `If-None-Match: *`，存储返回 412 时按已存在处理。MS 地址应直接指向服务，CS 不跟随其重定向。

参数名可按大写转小写、下划线转连字符的方式转换为 CLI 参数，例 `--s3-internal-endpoint`。密钥优先用环境变量。反向代理须保留签名时的 Host、路径和查询参数。容器内使用服务网络地址，回环地址仅适用于同一网络命名空间。

## 存储与运行成本

- 原件键为 `{namespace}/{sha}`。上传在系统临时目录暂存并校验，每次 PUT 都验证实际字节。最多 8 个并发上传，默认上限下需预留约 2 GiB 临时空间，容器只读根文件系统需挂载可写临时目录。
- 新文件校验后将前 512 字节（不足时发全部）通过 `POST /file/type` 直接交给 MS，不向 S3 写入探测对象。空文件使用 application/octet-stream。升级时先部署支持 POST 的 MS，再部署 CS。
- 缩略图键为 `_cache/{namespace}/{sha}/thumbnail/{spec}.webp`。`_cache` 不能用作 namespace。命中时仅 HEAD 缓存对象，缺失时再检查原件并调用 MS。相同 SHA 在不同 namespace 下独立生成和缓存。
- 每实例最多并发生成 32 张缩略图。同键上传提交和缩略图生成分别在进程内合并，跨实例依赖 S3 条件创建。
- 备份原件和配置时可排除 `_cache/`。缓存过期规则仅应用到 `_cache/` 前缀。外部删除原件时一并清理 `_cache/{namespace}/{sha}/`，否则仍可通过 CS 获取已缓存的缩略图。

## 验证

常规检查运行 `go test ./...`、`go test -race ./...` 和 `go vet ./...`。默认跳过真实存储测试。Windows 下可执行 `.\scripts\test-seaweedfs.ps1`，默认访问回环地址的 S3 8333 和 MS 18200，可用 `-MediaServer` 和 `-MediaPort` 单独指定 MS。脚本使用单个专用测试桶 temp（可用 `-Bucket` 指定），每轮保留一份原件与缩略图。

单桶迁移、当前版本实机结果与复测步骤见 [HANDOFF.md](HANDOFF.md)。
