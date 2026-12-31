# Go CS 迁移交接

本次修改涉及 Go content-service 和 media-service。保留原工作区中新增的 Token 配置和 namespace 隔离，替换了其签名入口。没有修改归档的 .NET 服务、旧数据或任何部署。`internal/auth`、`internal/namespace` 及新增测试随本次提交一并纳入。当前接口和配置以 [README.md](README.md) 为准，迁移步骤见 [MIGRATION.md](MIGRATION.md)。

## 下游迁移

| 旧行为 | 新行为 |
| --- | --- |
| POST /sign 或本地计算 HMAC | 业务后端带 Bearer 请求 GET，禁止自动跟随时从 307 Location 取链接 |
| 带 expires、sign 的 PUT | 业务后端直接 Bearer PUT，校验每次上传，成功返回 201 或 204，无 JSON 响应体 |
| GET /metadata | HEAD 原件，读取响应头 |
| 缩略图 320x180q80 | 320x180@80，无扩展名。生成成功后才开始计算签名有效期 |
| /raw 回源 | MS 读取 S3 内网预签名 GET |
| /computed | 调用方按需直接调用 MS。MS 有 MD5、aHash、pHash 等接口，暂无 SHA1 |
| CS 转发文件和处理 Range | S3 提供文件、Range 和最终响应头 |

- 永久保存 namespace 和 SHA-256。禁止将业务 Token 下发到浏览器。只向前端交付短期 Location。默认下载地址有 5 分钟有效期，视频后续 Range 请求过期需重新取地址。
- 移除 URL_SIGNATURE_KEY 和旧签名配置。所有资源统一使用 /n/{namespace}/{sha} 前缀，省略 namespace 的短路径返回 404。仅 read 和 put 有可调用路由。原先只持有上传签名的浏览器需要改走业务后端上传。
- 原文件 GET 不访问存储，307 不能证明对象存在。要确认存在性用 HEAD。缩略图请求可能等待 MS 处理，客户端与代理超时应覆盖生成时间。

迁移 `config.json` 时删除 `id` 字段及 `delete` 权限。仅有删除权限的条目应整体移除。旧字段和权限会导致启动校验失败。日志 `token_id` 取 SHA-256 小写十六进制摘要的最短唯一前缀（至少 6 位），不保证跨配置版本稳定。

## 代码入口

- cmd/content-service 和 internal/config 负责启动、S3 配置和客户端创建。DATA_DIR 只读取 config.json，系统临时目录仍需可写。
- internal/httpapi/server.go 负责授权、方法、参数、错误及 307。internal/blob/service.go 负责摘要校验、MS 编排、并发限制和同键合并。internal/repo/repo.go 负责 path-style S3、内部请求签名及内外网 GET 预签名。
- 原代码使用的本地仓库、bbolt、cache.db、自定义签名和 Range 实现已移除。仅在缓存对象 HEAD 得到 404 时尝试生成。对 403、超时和其他存储故障返回 503。未保留旧的失败负缓存。
- S3 实现已切换到 AWS SDK for Go v2（service/s3 v1.119.6）。使用静态凭据、path-style、独立 HeadBucket 和 HeadObject 操作。PutObject 复用已计算的 SHA-256，设置 If-None-Match: *，只启用协议要求的额外校验，不依赖可选的流式 CRC。SDK 签名失败返回 503。
- 原件与缓存共用一个桶和一组静态凭据，内部回源和外部下载分别使用对应源签名。两个端点相同时复用预签名客户端。MS 请求禁止自动跟随重定向。
- 上传先验证本地临时文件，再合并同键提交。探测前缀长度与 MS 的 SniffLength（512）一致。缩略图算法变化后，可清理 _cache/ 下的旧结果以触发重建。

## 单桶迁移

- 分离内外地址时，旧 S3_ENDPOINT 改为 S3_INTERNAL_ENDPOINT，旧 S3_PUBLIC_ENDPOINT 改为 S3_ENDPOINT。只用一个地址时保留 S3_ENDPOINT 即可。旧参数不会生效。下载链接由 S3_ENDPOINT 签出，CS 存储操作和 MS 回源使用内部地址。
- 把 `S3_BLOB_BUCKET` 的值移到 `S3_BUCKET`（CLI 改为 `--s3-bucket`，默认 `content-blob`）。移除 `S3_CACHE_BUCKET`、`S3_CACHE_ACCESS_KEY`、`S3_CACHE_SECRET_KEY` 及对应参数。旧环境变量不会生效。保留原件桶的 `S3_ACCESS_KEY` 和 `S3_SECRET_KEY`。
- 原件键仍为 `{namespace}/{sha}`。缩略图改为 `_cache/{namespace}/{sha}/thumbnail/{spec}.webp`。CS 不读取、迁移或删除旧缓存桶。缓存生命周期规则仅匹配 `_cache/`。
- 并发请求按完整缓存键合并。相同 SHA 和规格在不同 namespace 各生成一份 WebP。缓存命中只做一次 HEAD。外部删除原件时一并清理 `_cache/{namespace}/{sha}/`。`/readyz` 只检查一个桶。

## 上线前检查

1. 准备独立私有桶。确认匿名访问被拒，条件 PUT 的 If-None-Match: * 能阻止覆盖，并且不存在对象 HEAD 返回 404。检查两端时间同步、反代 Host、端口、%40 编码，确保签名 URL 可用。
2. MS 的 ALLOWED_ORIGINS 放行 S3_INTERNAL_ENDPOINT，未设置时放行 S3_ENDPOINT。禁止记录签名查询串。
3. 本次未执行数据迁移。若需迁移旧文件，先保留原目录与配置，按 namespace 校验摘要，再通过 PUT 重新入库。核对数量、字节数、内容类型和抽样下载摘要。旧 cache.db 无须导入。切换前协调停写或增量同步。
4. 备份原件与授权配置，可排除 _cache/。缓存可重建。外部清理原件时同步删除对应缩略图，已签出的 URL 在有效期内仍可用，除非对象或其授权已失效。

## 当前单桶与 POST 实机验证（2026-12-31）

先部署新版 MS，再部署 CS。测试前 18020 未监听，18200 的旧 MS 没有 POST 路由，不能供新版 CS 使用。测试用本轮源码构建了独立 Windows 进程，监听随机回环端口。只使用 temp 身份和同名桶，未改动旧进程和已有对象。MS 详细结果见相邻仓库 media-service/TEST_HANDOFF.md。

- 使用 Go 1.27.5，在启用 CS_INTEGRATION=1 后执行 go test -race ./internal/httpapi -run '^TestS3Media$' -count=1 -v。分别省略内部地址（仅设 127.0.0.1:8333）和分离地址（外部 s3.example.com:8333，内部 127.0.0.1:8333）。修复 MS 超时后两种配置重新通过。CS 测试服务器通过 HTTP 请求真实 MS 和 SeaweedFS，MS 前的测试代理仅计数、检查请求并注入一次探测 503。
- TestS3Media 转发真实请求并统计 SDK 操作。一次 readiness 发出一次 HEAD。每轮只有三次签名 PUT，分别为原件、直接重复条件写入（412）和 WebP，未写入任何探测对象。检测到两次不含 src 的 512 字节 POST /file/type，注入 503 后原件 HEAD 为 404。错误摘要 422，新建 201，重复提交 204。已授权但无原件和缓存的缩略图请求 404，越权 403，短路径 404。
- 20 个并发冷请求只调用一次 MS GET /image/thumbnail，src 为内部地址的原件预签名 URL。后续每次命中只发出一次缓存 HEAD。外部签名下载的路径、主机、PNG 字节和 WebP 类型符合预期，匿名 GET 403，Range 返回 206 且前 8 字节正确。
- 另用独立 CS 可执行文件与本轮 MS 联调。两个独立 Token 在不同 namespace 上传同一张 PNG（274 字节），分别生成、读取各自的缓存，交叉访问均为 403。JPEG（1133 字节）、MP4（35373 字节）和空文件均验证了上传、重复提交、HEAD 类型、长度、ETag 和下载 SHA-256。四份非空原件各触发一次 POST 和一次缩略图 GET，WebP 均解码为 320×180。空文件为 application/octet-stream，未调用 MS。原件和缓存键与单桶设计一致。测试使用随机 cs-reg- 前缀的 namespace，原件和派生结果保留在测试桶。
- 自动 ID 至少 6 位，冲突延长至 7、8 位、顺序独立、拒绝显式 id 和 delete、拒绝省略 namespace 均有测试。独立 CS 日志验证 6 位 ID，未发现 Token 或完整摘要。
- 两仓库 gofmt -l .、go test ./... -count=1、go test -race ./... -count=1、go vet ./...、git diff --check 和 CGO_ENABLED=0 的 Windows/Linux amd64 构建通过。Linux 仅交叉编译。生产反向代理、跨实例并发和生命周期策略未验证。临时进程与临时配置已清理。

## 历史记录说明

以下两轮记录均早于单桶和 POST 改动，旧凭据、缓存及探测流程仅用于理解迁移背景。

## 首轮 S3 实机验证（2026-12-31）

在 Windows amd64 使用 Go 1.27.5 执行。首轮 workspace-write 沙箱出现 TCP 10013、DNS 解析失败和 WSL E_ACCESSDENIED。以下实测使用获准的沙箱外命令。未重启或更改 SeaweedFS 和 MS。

- 127.0.0.1 和 s3.example.com 的 8333 均返回匿名 403。MS 使用 http://127.0.0.1:18200，/readyz 返回 200。s3.example.com:18200 和两个地址的 18020 未连通。Go 官方模块代理返回 200。
- 使用 WSL 配置中的 temp 和 temp2 各自身份，分别绑定同名桶，区域 us-east-1。两个 HeadBucket 成功。用对方身份对已存在的原件和缩略图执行 HeadObject 均为 403，匿名 GET 也为 403。未测试跨桶写入。
- TestS3Media 通过真实 HTTP 访问测试进程内启动的 CS，实际存储和处理由运行中的 SeaweedFS 和 MS 完成。对比替换 SDK 前后的联调均成功。SDK 版追加了并发、异常和隔离检查，最终使用 go test -race ./internal/httpapi -run '^TestS3Media$' -count=1 -v 通过。
- 不存在的原件 HEAD 为 404。错误摘要在对象创建前后都返回 422。随机 PNG 首次 PUT 为 201，重复 PUT 为 204，直接对同键条件 PUT 为 412。HEAD 返回 image/png 和正确长度。签名下载内容一致，Range bytes=0-7 返回 206 和正确的 8 字节。
- MS 使用 127.0.0.1:8333 签名地址读取探测前缀和原件。外部下载分别验证过回环和 s3.example.com:8333。20 个并发冷缓存请求均返回 307，转发计数确认只调用一次 MS 图片缩略图接口。再次下载命中 WebP 缓存。测试代理注入一次 /file/type 503，CS 返回 503 且没有发布原件。失败和正常探测后分别 HEAD 对应 _sniff/ 对象，均为 404。
- 另用独立 Windows CS 可执行文件在随机回环端口验证合成 MP4。/readyz 为 200，PUT 为 201，HEAD 为 video/mp4。通过 307 下载的 35377 字节原件与输入完全相同，视频缩略图为 4554 字节 WebP。测试进程已退出。
- gofmt -l . 无输出，go test ./...、go test -race ./...、go vet ./... 和 CGO_ENABLED=0 下 windows/amd64、linux/amd64 构建通过。Linux 仅交叉编译。未验证反向代理、跨实例同时写入、桶生命周期规则和历史数据迁移。

## 显式 namespace 与自动 ID 增量回归（2026-12-31）

- 本轮已启用完整访问权限，直接使用 127.0.0.1 上的 SeaweedFS 8333 和 MS 18200，原件和缓存分别使用 temp、temp2 身份。
- 按最终规则验证 ID 最短 6 位，冲突时分别延长至 7、8 位的用例通过。每个摘要只编码一次，排序后按左右相邻摘要计算各自的最短唯一前缀。单条配置、不同配置顺序、不同长度的共享前缀均已验证。显式 id、delete 权限和重复 Token 均被拒绝。短 ID 本身不能用于鉴权，鉴权仍比较完整摘要。
- 单、多 namespace Token 的旧 GET、HEAD、PUT 和缩略图短路径均返回 404。非法 namespace 返回 400，越权和权限不足返回 403。JSON 日志中已认证的 307 和 403 带正确 token_id，401 为空字符串。测试检查了原始 Token、完整 Token 摘要、请求查询串和签名 Location 未出现在访问日志中。
- 使用 go test -race ./internal/httpapi -run '^TestS3Media$' -count=1 -v 通过真实回归。/n/cs-test/{sha} 的上传、重复上传、HEAD、预签名下载、Range、摘要校验和 412 条件写入均通过。20 个并发缩略图请求触发一次 MS 渲染，后续命中缓存。正常和注入 503 后的探测对象均已删除，两个方向跨桶 HEAD 与匿名 GET 均为 403。
- 临时 MP4 脚本已改用显式路径并启动独立 Windows CS。旧 GET 返回 404，新 PUT 返回 201，HEAD 返回 200 和 video/mp4。两个 GET 均返回 307，下载的 35377 字节原件与输入一致，WebP 为 4554 字节。最终 6 位 ID 规则另由 JSON 访问日志测试验证。进程已退出，临时配置和程序已清理。
- gofmt -l . 无输出，go test ./...、go test -race ./...、go vet ./...、git diff --check 和 CGO_ENABLED=0 的 Windows/Linux amd64 构建通过。Linux 仅做交叉编译。

## 复测

从 Go 仓库根目录运行下列命令之一。默认使用单桶 temp。脚本隐藏输入一组测试凭据，执行后恢复环境变量。MS 必须允许所选内部 S3 源。-Server 指定下载地址，-InternalServer 指定 CS 和 MS 使用的内部地址，默认与 -Server 相同。

~~~powershell
.\scripts\test-seaweedfs.ps1
.\scripts\test-seaweedfs.ps1 -Server s3.example.com -InternalServer 127.0.0.1 -MediaServer 127.0.0.1 -MediaPort 18200
~~~

直接执行集成测试需设置 CS_INTEGRATION=1。仅限专用测试桶。每次成功运行会在同一桶的 cs-test/ 和 _cache/cs-test/ 前缀分别留下一份随机原件及其缩略图供检查。首轮保留三组 PNG 和一组 MP4 及对应 WebP，增量回归另保留一组 PNG 和一组 MP4 及对应 WebP。测试不批量清桶。
