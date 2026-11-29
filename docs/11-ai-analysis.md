# 可选分析模块（连拍选优 / 人脸 / 标签）

## 目标

家庭相册里最常见的两种「重复」是不同问题，必须分开解决：

1. **字节重复**：同一份文件被上传两次。已由 [`04-photo-dedup.md`](./04-photo-dedup.md) 的字
   节级 SHA-256 解决。
2. **连拍重复**：同一个角度连拍几十张，字节全都不同。字节去重一张也拦不住，需要**分组
   后组内选优**。

本文定义的是第二个问题，外加两个同源的派生能力：人脸归类与标签。

## 定位：可选模块，默认关闭

本模块**不改变**产品的默认行为：

| 开关 | 未设置时 |
| --- | --- |
| `INTEGRATION_TOKEN` | 不注册 `/api/v1/integrations/*`，本模块的接口整个不存在 |
| `FACE_ENABLED` | 前端不显示「人物」导航项与人脸筛选 |

关闭时，主库的新表保持为空且不参与任何查询，行为与接入前完全一致。这也意味着本节
所述的「主项目不是 AI 相册」这一产品定位并未改变：它仍然是一个相册，只是多了两个可
以整体移除的派生视图。

## 三条判据：什么进主库，什么留 worker

整套设计的核心是**一个事实源 + 一个可丢缓存**。

| 类别 | 内容 | 大小 | 可否重建 | 归属 |
| --- | --- | --- | --- | --- |
| **A. 人的决定** | 人物是谁、叫什么、合并、撤销、确认、改选最佳张 | 几十 KB | **不能**（用户劳动） | 主库，唯一 |
| **B. 小的可见结果** | 质量分、连拍分组、标签、人脸归属结论、人脸框 | < 10 MB | 能 | 主库（一份副本） |
| **C. 大的算法状态** | 512 维 embedding、centroid、检测明细、灰区队列 | 20–100 MB | 能 | worker，可丢 |

判断标准只有一句话：**人做的决定必须进主库，算法算出来的东西都可以丢。**

## 架构

```mermaid
flowchart LR
  UI["浏览器"] -->|cookie| API["主服务 API"]
  API --- DB[("SQLite 主库")]
  API -->|"① 清单 + 签名 URL"| W["worker（独立机器）"]
  W -->|"② 直连 GET preview"| S3[("S3 / Garage")]
  W -->|"③ UPSERT 结果"| API
```

- **依赖方向是 worker → 主服务**。主服务不知道 worker 是否存在，也不需要主动推送任务。
- **图片字节不经过主服务**。主服务只签名 `previews/<uuid>.webp`（1600px，约 250 KB），
  worker 直连 `S3_PUBLIC_ENDPOINT` 读取。
- 5000 张照片时主服务承担的流量约 10 MB（清单 + 结果），不是图片量级。

## 接口契约

所有接口挂在 `/api/v1/integrations`，使用 `Authorization: Bearer <INTEGRATION_TOKEN>`，
**必须注册在 `familyAuth` 路由块之外**，否则会被 Cookie 鉴权拦掉。服务端到服务端的请求
不带 `Origin`，因此不会触发 `ORIGIN_REJECTED`。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/photos?cursor=&limit=` | 增量清单，游标是 `(created_at, id)` |
| POST | `/media/sign-read` | 批量换 preview 签名 URL（≤200 个） |
| GET | `/people` | 人物全量列表（含 `merged_into` / `deleted_at`）。家规模只有几十个，全量比增量更安全 |
| GET | `/photo-people?cursor=` | 归属变更（含 `rejected` 与 `locked`），游标 `(updated_at, photo_id)` |
| POST | `/people` | **申领**人物 id（worker 不能自造 id） |
| POST | `/results` | 批量 UPSERT：标签 / 连拍组 / 人脸归属 |

### 游标为什么是 `created_at`

`taken_at` 来自 EXIF。晚上传的老照片会带着 2019 年的时间戳插到游标中间，被永久跳过。
`created_at` 是入库时刻，单调递增，才是正确的增量位点。

### 写入规则（服务端强制）

1. 所有写入带 `producer` + `version`，落在 `photo_analysis.analyzer_version` 等列上。
2. **只允许覆盖 `origin='ai' AND locked=0` 的行**。人工确认、人工改选、人工否定永不被
   重算冲掉。
3. 同一 `(photo_id, person_id)` 重复提交按 UPSERT 处理，重放安全。

## 家庭侧接口（`/api/v1/people`，Cookie 会话）

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/people` | 家庭 | 人物列表：名字、封面、照片数。封面由 `cover_photo_id` 或综合分最高的归属推出 |
| GET | `/people/{id}/portrait` | 家庭 | 方图头像，服务端从原图裁好并缓存（见下） |
| PATCH | `/people/{id}` | 家庭 | 改名字 / 指定封面照。两个字段互相独立，缺省即不改动 |
| POST | `/people/{id}/merge` | 家庭 | 合并到 `into`。迁移归属、写墓碑与合并日志 |
| DELETE | `/people/{id}` | admin | 删除人物与它的归属行；照片本身不动 |

### 封面选哪张：正脸 + 清晰度 + 面积

早期版本按**匹配分数**选封面，那回答的是另一个问题：匹配器有多确定，而不是这张照片
有多适合当头像。于是名册里满是后脑勺、肩膀和侧脸——它们的匹配分数都很高。

三个属性的权重（`internal/analysis/cover.go`）：

| 属性 | 权重 | 来源 |
| --- | --- | --- |
| 正脸度 | 0.55 | 人脸服务的五个关键点：鼻子相对眼线的横向偏移（偏航）为主，眼线倾斜为辅 |
| 清晰度 | 0.30 | `photo_analysis.quality`，连拍功能已经算过，不额外做工作 |
| 面积 | 0.15 | 人脸框占画面的比例，取几何平均后归一化 |

加权和而不是乘积：一个略模糊的正脸应该赢过完美清晰的侧脸，乘积会让任一项为零
直接否决。正脸度为 `0` 视为**未上报**（提供方还没升级），代入中性先验 0.5，
否则一次升级会把整张名册的顺序推翻。

存储上 `photo_people` 分两列：`frontal` 与 `cover_score`。拆开是因为正脸度无法从
库里的任何其他数据算出来，留下它之后要调权重只需改查询，不必重跑全库。
正脸度需要人脸模型，所以这两个字段靠一次重算回填：`WORKER_ANALYZER_VERSION` 从
`burst-quality-v1` 升到 `burst-quality-v2` 就会让 worker 重新测一遍所有照片。

顺带修的一处：重算时 worker 现在会**重新上报已有归属**（以前当作噪声跳过），否则
老行永远带着 `cover_score=0`。为此 upsert 里 `confirmed` 与 `rejected` 一样被保护，
自动化的一轮不能把人工确认降回"建议"。

### 头像为什么由服务端裁

人脸只占画面几个百分点。把 480px 缩略图放大去填卡片，脸上只剩几十个真实像素；
把 1600px 预览交给浏览器裁，也只是勉强够用。而直接把原图发给浏览器，等于让手机解码
几十张全分辨率照片——几千兆像素缓冲，标签页会被系统杀掉。

所以 `GET /people/{id}/portrait` 在服务端做一次：

1. 按 `cover_photo_id` 优先、`cover_score` 次优先取一个 `照片|人脸框`；
2. 读**原图**（HEIC 等 Go 解码不了的原图回落到 1600px 预览）；
3. 以人脸框中心为心、最长边 ×1.6 取正方形，滑进画面内而不是缩小；
4. Catmull-Rom 缩放到 480×480，JPEG 落盘缓存到数据库同目录的 `portraits/`。

URL 带 `?c=<渲染版本+照片+框的哈希>`，换封面就换 URL，因此可以 `immutable` 长缓存；
缓存文件按同一哈希命名，重启不清、换封面自然换新文件。哈希里含一个渲染版本号：
改了裁剪/缩放/编码就必须 +1，否则浏览器会把旧图按一年有效期一直用下去（空白图
修好之后仍然停留在屏幕上的原因就是这个）。任何一步失败都返回 404，
界面回落到已有的缩略图——缺一张头像不该让整页报错。


照片筛选走同一个列表接口，`value` 对照片查询是不透明字符串：

```
GET /api/v1/photos?facet=people&value=p_7f3a
GET /api/v1/photos?facet=tag&value=beach
GET /api/v1/photos?facet=burst&value=<group_id>
GET /api/v1/photos?facet=best      # 组外照片 + 每组被选中的那张
GET /api/v1/photos?facet=dropped   # 组内落选的照片，仅作视图，不删除
```

合并时会迁移归属行：同一张照片两边都有时保留分数更高的一条，`locked=1` 的一律优先；
被合并的人物写 `merged_into` 而不是删除，worker 下一轮增量同步读到后迁移自己的
centroid。合并日志落 `people_merge_log`，为后续撤销留数据。

## 数据模型（全部为加法迁移）

```sql
-- 人物实体。id 由主库分配；label 永远由用户填写。
CREATE TABLE IF NOT EXISTS people (
  id TEXT PRIMARY KEY, label TEXT NOT NULL DEFAULT '',
  cover_photo_id TEXT NOT NULL DEFAULT '',
  merged_into TEXT NOT NULL DEFAULT '',   -- 墓碑：合并后仍保留此行
  deleted_at TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);

-- 照片 ↔ 人。state 三态让「否定」可被记住。
CREATE TABLE IF NOT EXISTS photo_people (
  photo_id TEXT NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
  person_id TEXT NOT NULL REFERENCES people(id),
  origin TEXT NOT NULL DEFAULT 'ai',      -- ai | user
  state TEXT NOT NULL DEFAULT 'suggested', -- suggested | confirmed | rejected
  score REAL NOT NULL DEFAULT 0,
  bbox TEXT NOT NULL DEFAULT '',          -- "x,y,w,h" 百分比，不存像素
  locked INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (photo_id, person_id));

CREATE TABLE IF NOT EXISTS burst_groups (
  id TEXT PRIMARY KEY,
  album_id TEXT NOT NULL REFERENCES albums(id),
  group_key TEXT NOT NULL,                -- worker 的稳定分组键
  size INTEGER NOT NULL DEFAULT 0,
  best_photo_id TEXT NOT NULL DEFAULT '',
  best_score REAL,
  manual INTEGER NOT NULL DEFAULT 0,      -- 用户改选过最佳张
  updated_at TEXT NOT NULL, created_at TEXT NOT NULL,
  UNIQUE (album_id, group_key));

CREATE TABLE IF NOT EXISTS photo_burst (
  photo_id TEXT PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
  group_id TEXT NOT NULL REFERENCES burst_groups(id),
  rank INTEGER NOT NULL DEFAULT 0);

CREATE TABLE IF NOT EXISTS photo_tags (
  photo_id TEXT NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
  tag TEXT NOT NULL, origin TEXT NOT NULL DEFAULT 'ai',
  confidence REAL NOT NULL DEFAULT 0, created_at TEXT NOT NULL,
  PRIMARY KEY (photo_id, tag));

CREATE TABLE IF NOT EXISTS photo_analysis (
  photo_id TEXT PRIMARY KEY REFERENCES photos(id) ON DELETE CASCADE,
  analyzer_version TEXT NOT NULL,
  face_count INTEGER NOT NULL DEFAULT 0,
  quality REAL, analyzed_at TEXT NOT NULL);

-- 禁止合并的两人。长得像时把「静默错误」变成「一次提问」。
CREATE TABLE IF NOT EXISTS people_links (
  a TEXT NOT NULL, b TEXT NOT NULL, kind TEXT NOT NULL,
  created_at TEXT NOT NULL, PRIMARY KEY (a, b, kind));

-- 合并日志，支持撤销。moved_ids 记录被重指向的人物 id。
CREATE TABLE IF NOT EXISTS people_merge_log (
  id TEXT PRIMARY KEY, merged_id TEXT NOT NULL, into_id TEXT NOT NULL,
  moved_rows INTEGER NOT NULL DEFAULT 0, moved_ids TEXT NOT NULL DEFAULT '[]',
  created_at TEXT NOT NULL);

-- 单写者保护：两个 worker 同时在线时只有一个能写。
CREATE TABLE IF NOT EXISTS worker_lease (
  id TEXT PRIMARY KEY, owner TEXT NOT NULL DEFAULT '',
  expires_at TEXT NOT NULL, updated_at TEXT NOT NULL);
```

`bbox` 存百分比而不是像素，因此同一份数据在预览图和原图上都成立：worker 只送比例，
主进程决定用哪个分辨率的源图去裁（当前用原图，见「头像为什么由服务端裁」）。

## worker：`cmd/worker`

worker 就在本仓库里（`cmd/worker`），只依赖标准库与 `golang.org/x/image`（WebP 解码）。
它和主服务共用模块但**单独部署**：同一台小机器上跑主服务，另一台机器上跑 worker。

```bash
go build -o worker ./cmd/worker

GALLERY_URL=http://gallery:8080 \
INTEGRATION_TOKEN=<32+ 字符> \
WORKER_CACHE_DIR=/var/lib/gallery-worker \
./worker            # 常驻轮询
./worker --once     # 只跑一轮（cron / 幂等验证）
```

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `GALLERY_URL` | `http://127.0.0.1:8080` | 主服务地址（走容器/内网） |
| `INTEGRATION_TOKEN` | 必填 | 与主服务一致 |
| `WORKER_OWNER` | 主机名 | 租约标识；只有拿到租约的 worker 才写 |
| `WORKER_CACHE_DIR` | `./worker-cache` | `state.json` 所在目录，**可随时删除** |
| `WORKER_POLL_INTERVAL` | `45s` | 轮询间隔 |
| `WORKER_BATCH` | `40` | 每批签名/下载的照片数 |
| `WORKER_ANALYZER_VERSION` | `burst-quality-v1` | 换模型时改这个值即可全量重算 |
| `WORKER_SIGN_VIA` | `public` | `internal` 让主服务按 `S3_ENDPOINT` 签名。签名包含 Host，所以内网 worker **不能**改 URL，必须让服务端签对应的 host |
| `FACE_PROVIDER_URL` | 空 | 人脸模型服务地址；空 = 只做连拍与质量 |

### 本地状态

`state.json` 只有三样东西：增量游标、每张照片的测量值（`dhash` / `quality` / 拍摄时间）、
每个人物的 centroid，以及已否决/已锁定配对的内存镜像。它**不是事实源**：删掉后 worker
从主库重新取清单，用「已有归属行」作种子重建 centroid（`syncPeople` 拉 `/photo-people`，
分析该照片时把新算出的 embedding 并入对应人物），因此不会重复建人。

### 流水线

1. 取租约（`POST /lease`）。**拿不到就什么都不做**，不是“只读”：分析会在本地记下
   `analyzer_version`，若这一轮的结果最终被拒绝，这些照片就会被当成已处理，
   以后再也不会被上报（2026-11-29 实测踩到）。
2. 拉清单（`GET /photos?cursor=`）与人物/归属（`GET /people`、`GET /photo-people`）。
3. `analyzer_version` 已一致的跳过；其余批量签名后直接下载 **preview**，解码一次算出：
   − dHash（64 位，用于连拍分组）；
   − 无参考质量（Laplacian 方差 → tanh 归一 + 过曝比例惩罚，0–100）。
4. 连拍分组在本地完成：按相册按拍摄时间排序，**时间间隔 ≤2s 且 dHash 汉明距离 ≤12** 才归为一组；
   组内按质量降序，第一名即 `best_photo_id`。组键锚定组内最早一张，追加帧不会换组。
5. 人脸：把签名 URL 交给 `FACE_PROVIDER_URL`，拿回 `{box, score, frontal, embedding}`；
   过滤 `score<0.6` 或短边 <4% 的小脸，L2 归一化后与新旧 centroid 比余弦；
   `≥0.45` 归属，`0.30–0.45` 作为建议提交，`<0.30` 向主库**申领**一个人物 id。
   每条归属同时算一个封面分（正脸 + 清晰度 + 面积），已有归属也会重报一遍以便回填。
6. 批量 `POST /results`（只提交本轮变化过的），清空本轮脏集合，落盘 `state.json`。

### 人脸服务契约（`FACE_PROVIDER_URL`）

```jsonc
// 请求
{ "photo_id": "…", "url": "<5 分钟有效的 preview 签名 URL>" }
// 响应
{ "faces": [ { "box": { "x": 0.2, "y": 0.2, "w": 0.3, "h": 0.3 },
               "score": 0.96, "frontal": 0.93,
               "embedding": [ /* 512 个 float */ ] } ] }
```

box 是相对比例，主库存 `"x,y,w,h"` 四个数，**不存人脸像素**。`frontal` 是 0–1 的正脸度，
由五个关键点（双眼、鼻尖、双嘴角）算出：鼻尖相对眼线的横向偏移为主，眼线倾斜为辅。
关键点只存在于人脸服务进程里，所以这一项在那边算；发原始关键点会是无谓的生物特征外泄。
模型跑在哪台机器由你决定，worker 只负责协议与聚类逻辑。

## 合并：完整链路

模型把一个人拆成好几个簇是常态，合并是本模块必须做对的功能。

### 入口

1. `/people` 勾选两个人物 → 「是同一个人」；
2. 系统提议（`centroid` 相似度 > 0.55 且无 `cannot_link`）；
3. 人物详情页把误归属的照片「移到…」。

### 主库事务（墓碑式，不搬行）

1. 选保留者（UI 默认：已有的名字 > 成员更多）。
2. 被合并者写 `merged_into=<保留者>`，**不动任何 `photo_people` 行**。
3. 已被合并进它的其他人也重指向保留者，保证合并链只有一层。被重指向的 id 记入 `moved_ids`。
4. 写入 `people_merge_log`。保留者若无名字则继承被合并者的名字。

不搬行带来三个好处：合并无损（分数、`locked`、`rejected` 全部保留）、撤销只需把
`merged_into` 清空（`POST /people/merges/{merge_id}/undo`）、冲突不需要取舍。
4. 合并 `cover_photo_id`，写 `people_merge_log`。
5. `people_links` 中涉及两者的 `cannot_link` 一并清理。

### 为什么是墓碑而不是删除

worker 库里还有 `centroid(旧 id)` 与一批 `embedding → 旧 id` 的映射。行删掉后新 worker
冷启动读到悬空 id 会出错。墓碑让「重定向」成为 worker 可观察的事件：下一轮增量同步读到
`merged_into` 后迁移自己的 centroid 并清掉旧记录。

### worker 必须跟随的四类变更

| 变更 | worker 动作 |
| --- | --- |
| 改名 | 无需动作（不关心名字） |
| 合并 | centroid 加权合并，迁移映射，删除旧 id |
| 否定（`state='rejected'`） | 永久排除该候选，不再提议 |
| 删除人物 | 丢弃 centroid 与映射 |

## 冷启动：worker 可以整个删掉

新机器、空库、同一个 `INTEGRATION_TOKEN`：

1. 拉全部 `people` 与 `photo-people`；
2. 用**该人的全部归属行**（不是只取 `locked=1`）做种子重算 centroid，`locked` 加权；
3. 拉清单，按 `analyzer_version` 跳过已算过的；
4. 只补新照片。

代价：**10–20 分钟重算 + 期间新照片暂不识别，无数据丢失**。已经入库的人名、归属、分组、
分数、标签全部保留在主库。

### 会被丢的四样

| 数据 | 处置 |
| --- | --- |
| 否定记录 | 进主库 `photo_people.state` |
| 人脸封面 / 框 | 进主库 `people.cover_photo_id` + `photo_people.bbox` |
| 连拍最佳张人工改选 | 进主库 `burst_groups.best_photo_id` + `manual=1` |
| 待确认灰区队列 | 可丢，重算即恢复 |

## 其他家庭侧接口

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/analysis/status` | 设置页用：已分析 / 总数、连拍组、人物、待确认、租约持有者 |
| GET | `/photos/{id}/burst` | 返回该片所属连拍组与全部成员（带缩略图签名） |
| PUT | `/photos/{id}/burst-best` | 人工改选最佳张，写 `manual=1`；此后任何重算都不会改它 |
| GET | `/tags` | 标签及其计数，供筛选栏使用 |
| PUT/DELETE | `/photos/{id}/tags` | 用户自己打的标签，`origin='user'`，worker 永不覆盖 |

## 配置

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `INTEGRATION_TOKEN` | 空 | 空 = 模块关闭。至少 32 字符 |
| `FACE_ENABLED` | `false` | 前端是否显示人物相关界面 |
| `ANALYSIS_BATCH` | `200` | 集成接口单次最多处理的 id 数 |
| `S3_WORKER_ENDPOINT` | 同 `S3_ENDPOINT` | `via: "internal"` 时按这个端点签名。生产上主服务走公网 hostname 访问桶，而 worker 在局域网内，因此这里要显式写内网地址 |

## 镜像与部署

一次 `v*` tag 会发布**三个**镜像，版本号一致但可各自升级：

| 镜像 | Dockerfile | 跑在哪 | 需要什么 |
| --- | --- | --- | --- |
| `family-gallery` | `Dockerfile` | 有公网的那台（现有部署） | 数据卷、S3 凭据 |
| `family-gallery-worker` | `Dockerfile.worker` | 与照片同网段的机器 | `GALLERY_URL`、`INTEGRATION_TOKEN` |
| `family-gallery-face` | `face/Dockerfile` | 与 worker 同机 | 首次启动要能下载模型 |

worker 与 face 的部署文件在仓库根：`compose.worker.yaml` + `worker.env.example`。

主服务的方图头像缓存在数据卷里的 `portraits/`（与 `gallery.db` 同目录）。它完全可丢弃：
删掉后下一次请求会重新从原图裁，唯一的代价是那一批请求慢一点，所以不需要纳入备份。

```bash
cp worker.env.example worker.env     # 填入 GALLERY_URL 与 INTEGRATION_TOKEN
docker compose -f compose.worker.yaml up -d
docker compose -f compose.worker.yaml logs -f worker
```

三条部署事实：

1. **worker 与 face 都不发布任何端口。** worker 只出站；face 只在 compose 网络内被
   worker 调用（`FACE_PROVIDER_URL=http://face:8099/detect`）。所以它既不需要防火墙规则，
   也不需要鉴权。
2. **`WORKER_SIGN_VIA=internal`** 让主服务按 `S3_ENDPOINT` 签名。签名覆盖 Host，改 URL
   会 403；这是内网部署唯一必须改的开关。
3. **资源必须设限。** 家庭核心上还跑着 WireGuard 服务端、反向代理和十几个容器，
   `cpus` / `mem_limit` / `oom_score_adj` 的作用是让推理先死、别人不死。

### 模型权重

镜像**不打包**模型。`insightface` 首次启动时下载 `buffalo_l`（约 183 MB）到
`/root/.insightface`，compose 里用命名卷 `face_models` 持久化。第一次启动因此需要能访问
外网，之后离线可跑。换 `FACE_PACK` 前要删掉这个卷。

## 验收

2026-11-29 实测（本地真图 13 张 = 3 组连拍 ×4 帧 + 1 张孤图，S3 走真实 Garage）：

- [x] 分组：3 组各 4 张，孤图未入组；最佳张均质量分 88.2
- [x] 三态筛选：全部 13 / 每组精选 4 / 落选 9
- [x] 人工改选精选后清空 worker 缓存重算，`manual=1` 仍保留
- [x] 两个人（7+6 张）合并后 1 人 10 张，墓碑与 `merge_log` 正确
- [x] 空缓存冷启动：从主库 13 条归属重建 2 个 centroid（7/6），**未重复建人**
- [x] 同缓存重跑：零输出零提交（幂等）
- [x] 租约被另一 worker 持有时正确闲待（并由此发现上面的持久化缺陷）
- [x] `via: internal` 与 `public` 两种签名均被 Garage 接受；零 `Invalid signature`
- [x] 关闭 `INTEGRATION_TOKEN` 时集成路由不注册

以下仍未自动化，需人工验证：

1. `worker --once` 连跑两次，主库状态逐行一致（幂等）。
2. 合并 A→B 后清空 worker 重启，A 不再出现，照片归属全在 B。
3. 合并后上传一张相似的新脸，自动归到保留者而不是新建人物。
4. 否定一张「不是外婆」，冷启动后不再提议同一张。
5. worker 失联期间上传 20 张，恢复后 1 分钟内补完，历史 5000 张零重算。
6. 关闭 `INTEGRATION_TOKEN` 后，所有原有接口行为与接入前一致。

## 被否决的做法

| 做法 | 否决理由 |
| --- | --- |
| 把 embedding 存进主库 | 生物特征不进主库备份；主库 20–100 MB 的算法状态没有收益 |
| worker 自己生成人物 id | 库丢失后主库出现无法解释的悬空引用 |
| 删除被合并的人物行 | worker 的 centroid 映射失去重定向依据 |
| 用 `taken_at` 当增量游标 | 晚上传的老照片会被永久跳过 |
| 每次全量重算 | 5000 张约 10 分钟；`analyzer_version` 短路可让日常只算新增 |
| 自动合并相似簇 | 两个真的不同的人会被粘死；人工点一次成本极低 |
| 服务端代理图片字节给 worker | 打满低带宽链路，违反「照片不经过应用服务器」 |
| 把「较差的连拍张」静默删除 | 用户会以为照片丢了；本模块只排序、不删不隐藏 |
| 租约失败后仍分析但只读 | 测量结果会写进本地 `analyzer_version`，被拒后这批照片永久丢失 |
| 在 UI 显示 0 张照片的未命名人物 | 申领 id 是即时写，被中断的一轮会留下空壳；界面过滤，集成接口保留 |
