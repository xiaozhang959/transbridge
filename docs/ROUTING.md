# TransBridge：Vercel + Redis 与 Telegram 超管

## 授权与设置（仅 Telegram 私聊超管）

1. 私聊机器人 `/admin` →「🔐 授权与设置」。将权限提示整段粘入框内，或手动输入数字 ID。默认只授权指定用户在指定群使用；也可选择全局用户或全群，核对范围后确认。不会把普通用户变成超管。
2. 按 ID 搜索后点「取消授权」，确认后对下一条消息生效。多条规则取并集，取消一条不等于拉黑。取消最后一条不会开放给所有人。超管始终可本人私聊管理，在群里也要满足翻译规则。匿名身份仅按当前会话匹配，不继承代发身份在其他群的授权。
3. 回复设置支持 10–3600 秒清理延迟和未授权提示/静默。只改变需要清理的新回复；切换静默不会关闭授权检查。
4. 首次使用从部署白名单和清理秒数初始化。第一次保存（含回复设置）后，整套配置以同一机器人在 Redis 中的永久快照为准。请备份 Redis 并禁用键淘汰，避免状态丢失后回到环境默认。修改冲突请刷新；Redis 读取错误暂停本次翻译。超管账号和服务凭证仍通过部署配置管理。

## 提示词、代管开关和失败重试

- 超管私聊 `/admin` →「翻译提示词」。可查看、修改、重新读取，或「恢复默认」后保存。两位超管共用 Redis 配置，旧版本保存会被拒绝；新请求和试译即时生效。`{{from}}`、`{{to}}` 替换语言；自动检测时源语言为 auto。`{{input}}` / `{{text}}` 可选，未提供则另附原文与目标语要求。模板上限 8000 字，不要写密钥。修改提示词隔离翻译缓存。默认取 `config/default_prompt.txt`；`PROMPT_DEFAULT_SOURCE=builtin` 忽略旧环境模板，不覆盖已保存的 Redis 自定义版本。
- 超管在已授权的群内，回复普通成员的原消息发 `/auto on`、`/auto off`、`/auto toggle`、`/auto status`，或 `/auto 123456 on`（数字 ID）。只影响当前群，不授予管理权，也不绕过白名单。不回复、不带 ID 仍是管理自己。
- Telegram 翻译首选失败后，有可用备选时优先切换健康渠道，再尝试同渠道其他模型，保留软冷却兜底。无备选且发生临时故障时原路再试一次，上限共 3 次、总翻译预算 24 秒。首次失败且确实重试时才发进度。重试阶段支持 OpenAI SSE 和 Ollama NDJSON，普通 JSON 返回时直接显示最终结果。失败消息也安排清理，计时从最终结果开始；不追溯旧消息。


## 上线之前

不要沿用旧仓库的 .env。先在签发方轮换机器人 Token、上游 Key、翻译接口访问令牌，再更新部署环境和客户端。检查旧日志、Git 历史及构建产物。此版本不加载旧 .env；Docker Compose 仍可能按工具默认机制读取工作目录的 .env，因此请使用干净目录并显式指定 --env-file。不要让预览实例使用正式机器人、数据或密钥。

## Telegram 超管：同级管理员与个人会话

在与机器人的私聊中发送 `/get_user_id` 核对数字 user_id。不要使用用户名、群组 ID，也不要把 Key 发给机器人。将 `TELEGRAM_SUPER_ADMIN_IDS` 设置为 JSON 数组，例如 `[123456789,987654321]`。兼容旧版单人变量 `TELEGRAM_SUPER_ADMIN_ID`，两者不能同时设置。未设置不开放 Telegram 管理，格式错误拒绝启动。所有超管拥有相同管理权，共享模型和接口配置；私聊开关、表单票据和会话绑定各自的账号。变更名单后重新部署，已移除账号的会话不再有效。仅名单内的账号本人私聊可管理；用户/群白名单只控制翻译权限，不授予管理权。需要私用时，同时设置 `TELEGRAM_ALLOWED_USER_IDS=[你的数字ID]` 和 `TELEGRAM_ALLOWED_CHAT_IDS=[]`。

发送 `/admin`，在同一条消息内点按钮，不必记命令：

1. 首页显示 Redis、接口、启用和冷却数量、首选及当前私聊自动翻译。开关只影响自己的这段私聊，不会更改群里其他人。10 分钟后或状态变化后请刷新。模型与路由按优先级分页；点开可试译、启停、置顶、调整顺序、查看最近耗时、错误及请求编号。操作会立即保存，不能停用最后一个可用配置。旧版本按钮会提示刷新。
2. 「编辑模型配置」打开 Telegram 内嵌管理页，可批量添加、修改、移除模型或切换渠道，再点保存。配置超管后，独立 ADMIN_TOKEN 和旧登录 Cookie 均不能进入管理页；必须从机器人打开，签名验证通过后会话有效 15 分钟，退出即失效。不要复制表单 URL 到其他浏览器。
3. 「新增接口」打开独立的 Telegram Mini App 表单，填写 HTTPS 地址（域名、Base URL 或完整 /chat/completions）、Key 和模型 ID（逗号或换行分隔）。Key 不经过聊天消息，地址和密钥以 AES-256-GCM 加密存储在 Redis 的渠道目录中，不回显密钥。仅支持公网 HTTPS 443、OpenAI 兼容渠道，不跟随重定向。最多 32 个动态接口、48 条路由。新模型默认停用，回到面板刷新 → 试译 → 启用 → 按需设为首选。试译会消耗额度。没有自动获取模型列表，旧动态渠道需要换密钥时，新增替代渠道，试译成功后停用旧路由。
4. 两个页面均需要 Redis 和固定的 HTTPS 管理域名；入口票据一次有效，5 分钟内打开并提交。服务端核验 Telegram initData 签名、时间、用户 ID 和票据，不信任前端 ID。过期或重复提交请刷新控制台。新增接口还需要独立的 CHANNEL_MASTER_KEY（建议 `openssl rand -hex 32`），需持久备份；不要每次部署重新生成，否则已有动态接口无法解密。Redis 和密钥应分开保管。不要把生产凭证发给 Preview 部署。

## Vercel 环境变量

保留 Go 服务和 webhook。设置 Vercel 项目环境变量，部署只使用当前环境变量，不加载本地文件。使用独立的单节点 Redis，需支持 GET、SET、MSET、EVAL；不要与其它机器人共用同一 DB。托管 Redis 用 TLS 原生连接而不是 REST 地址。

```ini
STATE_BACKEND=redis
REDIS_HOST=你的Redis主机名
REDIS_CACHE_PORT=6379
REDIS_TLS=true
REDIS_PASSWORD=填写新密码
REDIS_DB=0
CACHE_TYPES=["memory"]
TELEGRAM_SUPER_ADMIN_IDS=[你的数字ID,另一位超管的数字ID]
TELEGRAM_ADMIN_ORIGIN=https://你的正式域名
CHANNEL_MASTER_KEY=单独生成的随机值，至少32字符
TELEGRAM_ENABLED=true
TELEGRAM_BOT_TOKEN=使用轮换后的令牌
TELEGRAM_BOT_USERNAME=你的机器人用户名
TELEGRAM_WEBHOOK_SECRET=独立的随机值
TELEGRAM_ALLOWED_USER_IDS=[填入你的数字ID]
PROVIDER_1_API_URL=https://relay.example/v1/chat/completions
PROVIDER_1_API_KEY=使用新密钥
PROVIDER_1_MODEL_1_NAME=你的首选模型
PROVIDER_1_MODEL_2_NAME=你的备用模型
TRANSAPI_TOKENS=["新的客户端访问令牌"]
```

密钥分别用 openssl rand -hex 32 生成。实际端口以服务商为准。TELEGRAM_ADMIN_ORIGIN 必须是 Mini App 可直接访问的 HTTPS 源，不要带路径。生产与预览使用不同数据库。配置只填入 Vercel Environment Variables，保存后重新部署。没有备用模型请显式留空 PROVIDER_1_MODEL_2_NAME，避免启用预设的备用模型。启动前设置 Telegram 允许的用户或群组；首次配置且尚无 Redis 快照时，两份白名单都为空代表公开使用。没有 TELEGRAM_WEBHOOK_SECRET 时不注册 webhook 路由。先测 /health、/admin/、无签名 POST 被拒绝，再用 setWebhook 配置 HTTPS /telegram/webhook、匹配的 secret_token、allowed_updates=["message","callback_query"]、drop_pending_updates=false；用 getWebhookInfo 回读。注意 Telegram 替换 bot token 后应复查注册状态。Telegram 群隐私模式可能阻止普通消息送达。用测试账号发送 /auto on、普通消息、/auto status、/auto off 验证；仅看 HTTP 200 不等于发信成功。

## 常驻部署（已有服务器，长轮询）

在干净目录按 .env.vercel.example 新建 .env.local，权限 600。配置上述业务变量，移除 VERCEL，留空 TELEGRAM_WEBHOOK_SECRET，Compose 内置 Redis AOF 与命名卷，覆盖 REDIS_HOST、端口、TLS、密码和 STATE_BACKEND。只在 127.0.0.1:8080 暴露应用，管理页使用 HTTPS 反代。不应将 Redis 暴露到公网。配置卷需定期备份，Redis 避免淘汰永久键。旧配置若含 .env，先人工迁移需要的非敏感选项。

```sh
docker compose --env-file .env.local config --quiet
docker compose --env-file .env.local up -d --build
```

首次预检先将 TELEGRAM_ENABLED=false，确认管理页和试译无误。正式切换时先通过 getMe 和 getWebhookInfo 核对目标、记录旧配置，解除 webhook 且保留待处理更新；再启用一个常驻轮询实例。不要两边同时消费同一个机器人。回滚先停轮询，再恢复原 webhook 与独立密钥。换 Redis 实例前需迁移状态；旧内存中已经丢失的数据无法恢复。长轮询仍采用现有同步处理，未实现持久消息队列。

## 状态、路由与调试

- /auto on、/auto off、/auto status；单独 /auto 仍切换。按 chat_id + 发送身份独立，匿名身份与个人不同。Redis 中对开关命令按 message_id 去重，永久保存布尔值。旧 Redis 键沿用原名，旧 TTL 在下一次明确执行 on/off 时消除。上一条文本单独保存 24 小时。未配置 Redis 时是临时模式，不能跨实例。此去重不涵盖普通消息的重复投递。
- 仅在未设置超管时，可用独立管理模式：/admin/ 需要至少 32 字符的 ADMIN_TOKEN。HTTPS 登录签发 1 小时 Secure、HttpOnly、SameSite=Strict Cookie；也可用独立 Bearer 凭证。写入有版本冲突保护。试译跳过翻译缓存并更新冷却状态，是一次真实上游请求，不验证译文语义。单独启用管理密钥不会启用 Redis。
- 可额外设置 PROVIDER_2_API_URL（HTTPS 完整路径）、PROVIDER_2_API_KEY、PROVIDER_2_MODELS（逗号分隔），最多至 PROVIDER_16；这些静态渠道在环境中维护，TG 新增的动态渠道另存 Redis。管理页可以在已登记渠道间切换、增改模型、排序、停用。初始按默认提供商优先、权重降序、同权重按配置顺序；负权重禁用。保存后按页面顺序生效。渠道地址、顺序或初始模型定义变更会创建新的配置命名空间，须重新核对路由；仅轮换 API Key 不改变命名空间。
- Telegram、/translate、/immersivel 共享翻译路由。最多尝试 3 个候选，单条总预算 24 秒；401/403/404 冷却 10 分钟，其他失败 60 秒。冷却只降低优先级：正常候选都不可用且还有预算时，额外尝试一个原本冷却中的候选（最早到期优先，同时间按配置顺序）。仍遵循启用状态和指定模型、渠道限制，除 Telegram 无备选时的一次临时故障重试外，不重复尝试本轮刚失败的模型。成功立即恢复，不做定时扣费探测。使用请求编号关联日志。Redis 不可读时不会绕过停用策略访问旧模型。/v1/chat/completions 和 /v1/models 仍使用静态目录，不受翻译面板控制；未知模型报错，不再静默改用默认模型。
- 真实翻译会消耗上游额度。免费 Redis 限额按命令计，不按消息计。服务不保证 serverless 返回后继续执行定时删消息。日志默认关闭，不要开启包含翻译原文的历史日志，除非明确需要。

## 本地验证

```sh
go test ./...
# 仅针对独立的本地测试 Redis，会写入测试键
TEST_REDIS_PORT=6379 go test -race -count=1 ./...
go vet ./...
CGO_ENABLED=0 go build -o transbridge ./cmd/api
```

## 自动清理译文

Vercel 部署使用 OIDC 和 Vercel Queues（iad1，tg-reply-delete）。生产需启用 OIDC、系统环境变量及独立队列消费者，保留 TELEGRAM_WEBHOOK_SECRET。先发译文，队列接受任务后才标记预计清理时间。无法确认时请手动清理。队列只传签名的会话、机器人回复 ID 和到期时间，不包含正文和机器人令牌。消费端验证签名、拒绝提前删除、忽略已删除消息，对限流和临时错误有限重试。时间为预计值，不追溯旧消息。非 Vercel 常驻进程仍使用本地计时器。运行 `node --test tests/delete.test.mjs` 及 `go test ./...` 检查。
