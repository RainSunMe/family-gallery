# 分享链接与家庭邀请链接

> 2026-11-29 起生效。本文替代了此前的「照片收集（collection）」模型。

## 1. 为什么只有一个权限位

早期实现里存在三种身份：admin、family、**收集参与者**（匿名但能上传）。第三种
身份最贵：

- 它需要自己的一条上传通道（session、parts sign、complete、pending…）；
- 上传队列要按作用域拆分，否则家庭会话过期会让访客队列卡在 401；
- 去重接口要再造一个裁剪版响应，因为原版会泄露缩略图与图库规模。

改成「分享只读 + 上传即家庭成员」后，**上传通道只剩一条**（`/api/v1/uploads`），
队列、去重、续传、清理全部复用同一份实现。

## 2. 两条入口

| 链接 | 身份 | 能看到 | 能上传 |
| --- | --- | --- | --- |
| 只读分享 `/guest/share/{token}` | 匿名，无会话 | 该相册 | ❌ |
| 家庭邀请 `/invite#{token}` | family | 全库 | ✅ |

分享永远是只读。想上传的人通过邀请成为家庭成员——这正是权限模型能保持两个
分支的原因。

## 3. 只读分享

- 表：`shares(id, album_id, token_hash, created_by, expires_at, revoked_at, view_count, created_at)`
- 分享 id 就是 URL 里的 token，创建时随机生成。
- 访客只能读这一本相册：`listPhotos`、`signRead`、`downloads` 都以
  `principal(r).ScopeID`（分享 id）作为过滤条件，相册 id 不从请求参数取。
- 相册页由同一个 `PhotosPage` 渲染，只是不带上传入口。

## 4. 家庭邀请链接

- 表：`invites(id, token_hash, created_by, expires_at, revoked_at, use_count, created_at)`
- 只有管理员能创建；默认 30 天（`INVITE_TTL`），可单独撤销，可重复使用。
- **token 放在 URL 片段里**（`/invite#<token>`）：片段不会发送给服务器，不进访问
  日志，不进 Referer。前端读到后立刻 `history.replaceState` 把地址栏抹干净。
- 接受邀请会签发一个普通的 `cg_session`（role=family），和口令登录得到的完全一致。
- 换家庭口令**不影响**已发出的邀请：两套凭据互相独立，所以「撤销」必须是一个
  独立操作，而不是靠改口令。

## 5. 升级路径

`MigrateLegacy`（`internal/httpapi/collections.go`）在每次启动时执行，全部幂等：

1. 每条 `collections` 记录 → 插入一条 `shares` 行，**id 复用 collection id**，所以
   已经发出去的 `/guest/collect/{id}` 链接仍然可用（前端把它重定向到同 id 的
   `/guest/share/{id}`）。
2. `submission_items` 里仍为 `pending` 的记录 → 复制到 `photos/` 并标记
   `imported`（重复则 `duplicate`）。失败会保留 pending，下次启动重试。
3. `upload_sessions` 里 `scope_type='collection' AND status='pending'` → 中止
   multipart 并删除对象，然后标记 `aborted`。
4. `collections`、`collection_sessions`、`submission_items` 三张表**保留不删**
   （schema 只做加法），代码不再读写。

## 6. 被否决的方案

- **读写分享（share with upload permission）**：会重新引入第三种身份，代价见第 1
  节。需要一个「只想往一本相册丢照片但不想看全家图库」的场景才值得，目前没有。
- **把家庭口令塞进 URL**：口令会进历史记录与日志，且改口令无法让旧链接失效。
- **纯 HMAC 签名 token（不落库）**：无法单独撤销。
- **邀请单次使用**：发到家庭群里会互相抢。
