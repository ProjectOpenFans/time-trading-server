# 接口联调台（API Console）

使用 `/api-console` 在浏览器中测试账号、资料、日历、预约、报价和单次模型调用。调整 Agent 的场景、Skill 和多轮试聊请使用独立工作台。[Agent Portal 使用说明](agent-portal.md)

## 启动

在仓库根目录运行以下命令。验证文件上传时，先执行 `. ./.env.local` 加载下文的 COS 配置。Go 版本见 [go.mod](../go.mod)。

```sh
go run ./cmd/server -api-console
```

保持终端运行，浏览器打开 [本地接口联调台](http://127.0.0.1:8080/api-console)。端口被占用时可在命令后加 `-addr 127.0.0.1:8082`，改用新地址的 `/api-console`。按 `Ctrl+C` 停止服务。

测试模式使用内存 SQLite，启动时载入示例账号、开放时段和预约。重启会恢复初始数据，`-db` 参数仅用于常规服务模式。[联调数据](../internal/apiconsole/test-seed.json)

文件、头像和周重复日历依赖当前表结构。常规服务可用 `go run ./cmd/server -db data/time-trading-media.db` 指定尚不存在的文件路径，服务会在该路径初始化新库。

## 测试业务接口

1. 点击页面上的示例账号即可登录，也可以在「选择接口」中手动注册或登录。选择「查询当前用户」发送 `GET /api/auth/me` 可确认身份。测试买卖双方时，在普通窗口和无痕窗口分别登录，各自使用独立的会话 Cookie。
2. 选择接口，填写字段，再点「发送请求」。表单的日期时间统一按北京时间（UTC+08:00）输入。开放时段、预约和报价可以从任意整分钟开始，起止都精确到分钟，最短 5 分钟。金额字段的单位为分。
3. 在「最近一次请求」查看实际路径、HTTP 状态和响应正文。有请求体时可展开「查看请求体」。列表返回下一页游标时，点「下一页」继续。
4. 以预约参与者身份点击示例预约，或通过预约 ID 查询详情。页面会回填当前版本号和报价信息，供追加报价、接受、拒绝或取消时使用。遇到版本冲突，重新查询详情再操作。

## 联调文件上传与读取

本项目使用上海（`ap-shanghai`）的独立私有桶 `time-trading-media-1304190584`。服务端从环境变量读取 `COS_BUCKET`、`COS_REGION`、`COS_SECRET_ID`、`COS_SECRET_KEY`，使用临时凭证时还需设置 `COS_SESSION_TOKEN`。本地在仓库根目录加载自己的配置后启动。应用账号的对象读写和删除权限限定在桶内的 `files/` 和 `console/` 前缀。[环境变量模板](../.env.local.example)

```sh
. ./.env.local
go run ./cmd/server -api-console
```

1. 在「示例账号」登录，展开「文件上传与读取」，选用途和文件，点「上传并读取」。图片会显示缩略图，点击「下载」可取回原文件。选择 PDF 可直接验证下载。
2. 在「保存基础资料」「首次上架」「更新上架资料」「创建委托草稿」「编辑委托草稿」或「发出合同新版」选择文件，发送表单即可上传并绑定。注册时可选头像，控制台会在账号创建成功后上传并保存头像。游客可直接创建带文件的委托草稿，控制台会先建草稿，再凭当前浏览器的草稿 Cookie 上传。
3. 复制响应中稳定的 `url` 到无痕窗口验证读取。绑定到资料的头像和已上架的作品可公开读取。草稿附件归草稿持有人，认领后归买家。附件进入某笔交易的合同版本后，该笔交易的双方都可以读取，无关账号得到 `404 file_not_found`。再约原卖家可沿用定稿附件，改约其他卖家时仅保留买家可分享的文件。

| 用途 | 上传时的 `purpose` | 格式 | 单文件上限 | 每处数量 |
| --- | --- | --- | --- | --- |
| 头像 | `avatar` | JPEG、PNG、WebP | 5 MiB | 1 |
| 上架作品 | `portfolio` | JPEG、PNG、WebP、PDF | 20 MiB | 10 |
| 委托、合同附件 | `trade` | JPEG、PNG、WebP、PDF | 20 MiB | 9 |

### 前端接口契约

1. 登录后向 `POST /api/uploads` 发送 `{"purpose":"avatar","name":"photo.png","content_type":"image/png","size_bytes":382}`，其中字节数取实际文件的 `File.size`。游客使用 `POST /api/buy-requests/{id}/uploads`，仅可为自己创建的可编辑草稿申请交易附件，每份游客草稿每 10 分钟最多申请 9 次。
2. 响应含 `file_id`、`upload_url`、`headers`、`expires_at`。用 `fetch(upload_url, {method: "PUT", headers, body: file, credentials: "omit"})` 发送原始文件。签名绑定单个对象、字节长度、类型和禁止覆盖请求头，有效期 10 分钟。浏览器按请求体自动设置长度。[腾讯云预签名上传](https://cloud.tencent.com/document/product/436/14114)
3. PUT 成功后向申请路径下的 `/{file_id}/complete` 发送 POST。服务端核对实际长度、对象声明的类型和文件头。成功返回 `file`，包含 `file_id`、`name`、`size_bytes`、`content_type` 和 `url`。可重复确认。文件未到达返回 `409 upload_incomplete`，过期返回 `410 upload_expired`，格式或大小不符返回 `400 invalid_file`。未配置 COS 或存储暂不可用时，接口返回 `503 file_storage_unavailable`。
4. 保存基础资料使用 `avatar_file_id`，读取头像使用 `profile.avatar`。上架、委托和合同条款写入有顺序的 `attachment_file_ids`，响应的 `attachments` 提供文件元数据。清空附件传 `[]`。此前上架写入的 `attachment_urls`、委托及合同写入的 `attachments` 和自定义头像地址均已替换。上架字段校验错误码为 `invalid_listing_attachment_file_ids`。
5. 展示或下载时使用业务响应的 `url`。图片由同源接口鉴权后流式返回，可直接用于 `<img>`。在 URL 后加 `?download=1` 或直接打开 PDF，服务端会在鉴权后返回 307，跳转到有效期 5 分钟的 COS 下载地址。

桶已允许 `http://127.0.0.1:8080` 和 `http://localhost:8080` 跨域上传。切换控制台端口、使用独立前端开发地址或启用正式域名时，将浏览器的实际来源加入桶 CORS，允许 `PUT/GET/HEAD` 及 `Content-Type`、`Content-Length`、`x-cos-forbid-overwrite`。桶保持私有，版本控制保持关闭，以支持单次写入。

常规服务存储在 `files/`。后台每小时清理创建超过 24 小时且无业务引用的文件，保留已绑定的资料、合同版本和会话引用。联调台使用独立的 `console/` 前缀和内存数据库，重启会重置文件记录，桶生命周期规则会在联调对象满 1 天后清理它们。

## 联调周重复时段

1. 以卖家身份选择「创建开放时段」，输入第一个周五的 18:00 和 22:00，重复方式选「每周重复」。服务端从这一天起每周开放同一段北京时间，也支持跨午夜。创建和更新接口使用 `start_at`、`end_at` 指定首段，传 `"repeat": "weekly"` 创建周规则，省略 `repeat` 表示单次。接口接受带时区偏移的 RFC3339 时间戳，响应以 UTC 表示。
2. 在「查看公开日历」中填写卖家 ID，将查询范围设到下一个周五。若该周有一笔 19:00～20:00 的已接受预约，`available_slots` 会返回 18:00～19:00 和 20:00～22:00。相邻或重叠的开放时段合并后扣除占用，只展示查询窗口内可预约的完整分钟，最短 5 分钟。待处理预约仍可议价。卖家报价时，系统只为该次日期补齐缺少的开放时间，买家可以连同相邻时段一起预约。
3. 在「查看我的日历」中点「编辑整组」，可从任意一次出现的日期回填首段。各次开放共用一个 `id`，`start_at` 和 `end_at` 是该次的时间，`first_slot` 是整组的首段。使用这个 ID 更新或删除时作用于整组。已接受的预约仍在双方日历中，待处理报价在接受时校验双方日程占用。

## 从前端接入

前端使用相对路径 `/api/...` 发请求。本地开发可用 Vite 将 `/api` 代理到 `http://127.0.0.1:8080`，登录后浏览器会在同源请求中携带会话 Cookie。要核对权限、错误码或请求字段，可查对应处理函数和测试。[HTTP 接口与测试](../internal/httpapi/)

## 单次模型调用

联调台通过 `POST /api-console/llm/complete` 请求业务服务配置的模型。先配置 `LLM_API_KEY`，按需设置 `LLM_BASE_URL` 和 `LLM_MODEL`。使用本地配置文件时，可将仓库根目录的 `.env.local.example` 复制为 `.env.local` 并填写密钥。已有该文件时直接编辑，然后在 Bash 或 Zsh 中启动或重启联调服务。[配置模板](../.env.local.example)

```sh
. ./.env.local
go run ./cmd/server -api-console
```

登录后选择「LLM 单次调用」，载入样例或填写用户输入，按需添加图片、函数工具和输出格式，再点「发送请求」。若模型发起工具调用，为每个调用填写模拟结果，点「发送工具结果」继续当前请求链。再次点「发送请求」会从表单输入重新开始。
