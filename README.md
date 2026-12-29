# MusicHub

网页音乐播放器：发现/聚合搜索 + 本地音乐 + OpenList 云端 + Subsonic 接口。Go 单二进制（前端 embed），酷狗式发现页排版。

> ⚠️ **安全须知（先读）**
>
> - **Web 界面为多用户登录**：首个注册用户自动成为管理员，之后注册为普通用户（管理员可在后台关闭注册）。游客只能浏览发现/搜索/歌词/封面，播放解析、下载、歌单、收藏、历史与云端歌曲需登录；系统设置、扫描、上传 OpenList 与用户管理仅管理员。仍建议放在 **HTTPS 反向代理**之后（session cookie 在 HTTPS 下自动带 `Secure`）。
> - **LX 音源脚本在服务端执行**（上传的脚本内容或 `LX_SOURCE_URL` 拉取的脚本都会在 MusicHub 进程里运行）。只使用你完全信任的音源脚本，不要填来历不明的 URL。
> - OpenList Token、Subsonic 密码等保存在 `data` 目录的 SQLite 里，备份/分享 `data` 时注意保密。

## 功能

- **多用户**：邮箱注册/登录（邮箱大小写不敏感，昵称选填、默认取邮箱 @ 前部分）/退出、改昵称/改密码、个人设置与播放历史；歌单与收藏按用户隔离，旧单用户数据在首个管理员注册时自动归其所有。密码以 PBKDF2-HMAC-SHA256（60 万次迭代、随机盐）存储，session cookie 为 HttpOnly + SameSite=Lax、30 天过期，服务端只存 token 的 SHA256；禁用用户或改密立即吊销 session。写接口校验 Origin/Referer 同源，登录/注册与公开接口限速
- **发现**：Apple 风发现页（推荐/歌手/分类），首页横幅 + 快捷入口（最新发布/热门榜单/歌手/分类电台）+ 热门单曲（热歌/新歌/飙升榜单同列表切换）+ 两级分类树（语种/风格/场景/情感/主题，可展开）
- **音质 / 均衡器**：标准 128k / 高品 320k / 无损 FLAC（源不支持自动降档）；5 段均衡器 + 预设（原声/流行/低音/人声/古典/自定义），开启后在线歌走同源代理防跨域无声
- **歌单导入**：粘贴网易云 / QQ 音乐公开歌单链接或 ID 导入为自己的歌单（上限 1000 首）
- **分享**：歌曲/歌单生成不可猜链接（可设有效期、可撤销），游客打开只可看/播分享内容
- **离线缓存**：歌曲/歌单缓存音频到浏览器 IndexedDB，断网可播，可查看大小与清除
- **聚合搜索**：网易云、QQ音乐、酷狗、酷我、咪咕五平台元数据聚合去重；歌曲与 MV 分开搜索（`type=song|mv`，MV 带封面图）
- **歌词 / MV**：在线歌曲可看歌词（网易云歌词接口）、播放 MV（有 MV 的歌曲）
- **收藏 / 歌单**：收藏喜欢的歌曲；创建/删除歌单、加歌/移除，本地、云端、搜索结果都可加入
- **下载 / 上传 OpenList**：在线歌曲可下载到浏览器，也可一键上传到 OpenList 云端（上传到 OpenList 根目录设置下）
- **HTTP 音频代理**：解析出的 http 直链在 https 页面会被浏览器拦截，MusicHub 通过 `/api/proxy` 服务端转发（支持 Range），https 部署下也能播
- **网页播放器**：底部播放栏（进度/音量/顺序/随机/单曲循环），手机端底部标签栏 + 迷你播放器；Media Session API 支持锁屏/通知栏显示封面、歌名、歌手与上一首/下一首/播放暂停，切后台、锁屏继续播放；播放队列、进度、音量、模式存 localStorage，刷新恢复
- **PWA**：可添加到主屏幕，像 App 一样打开（需 HTTPS，见下）
- **本地音乐**：扫描音乐目录，支持 **mp3 / flac / m4a / ogg / wav / aac / opus**；其中**只有 MP3（ID3v2）和 FLAC 会解析标签与封面**，其余格式用文件名展示。列表/搜索/流式播放（Range）
- **OpenList 云端**：管理员在后台设置 OpenList 地址、Token、根目录（root）和音频扩展名（exts）；登录用户看到的是递归扫描后的**扁平歌曲列表**（不显示云端文件夹与路径，播放走不透明 ID 的 `/api/cloud/stream/{id}`），原始目录列表接口仅管理员可用
- **Subsonic 接口**：`/rest/*.view`，供第三方 Subsonic 客户端连接。支持方法：`ping`、`getLicense`、`getMusicFolders`、`getIndexes`、`getArtists`、`getArtist`、`getAlbum`、`getAlbumList2`、`getSong`、`search3`、`stream`、`download`、`getCoverArt`、`getPlaylists`、`getPlaylist`。**只索引本地音乐**（不包含 OpenList 云端和在线搜索结果）。认证优先使用注册邮箱账号（`u` 填邮箱、`p` 填密码， 明文或 `enc:hex`，按用户隔离歌单；因注册密码只存哈希，**注册用户不支持 `t`/`s`**），旧配置的 Subsonic 用户名密码仍兼容 `u`/`p` 与 `t`/`s`，并视为管理员数据

### 在线播放解析（LX / 解析模板）

聚合搜索和发现页的歌曲元数据来自各平台，播放直链按以下**优先级**解析：

1. **上传的 LX 音源脚本**（设置里上传/粘贴的脚本内容）
2. **LX 音源脚本 URL**（设置里填写，或环境变量 `LX_SOURCE_URL`）
3. **解析接口 URL 模板**（设置里填写，或环境变量 `RESOLVE_URL_TEMPLATE`；含 `{source}` / `{id}` 占位，接口返回 JSON `{"url":"..."}` 或纯文本 URL）

三者都未配置时，点击播放会提示先配置。再次提醒：LX 脚本在服务端执行，只用可信源。

## 使用说明

部署完成后浏览器打开（默认端口 9528）：

```
http://IP或域名:9528/
```

1. **本地音乐**：把音乐文件放进 `music` 目录，管理员在后台点「扫描音乐库」（启动时也会自动扫描）
2. **注册/登录**：首个注册用户为管理员；管理员在后台设置里填 OpenList 地址、Token，可选填根目录（root，默认 `/`）和扩展名过滤（exts，默认 `mp3,flac,m4a,ogg,wav,aac,opus`），登录用户在曲库直接看到扁平云端歌曲列表播放，前台不显示文件夹与路径
3. **聚合搜索 / 发现**：直接搜索或从发现页点歌；播放需先按上文配置 LX 音源或解析模板
4. **Subsonic**：客户端用注册邮箱与密码连接（`u` 填邮箱）（服务器地址 `http://IP:9528`，只包含本地音乐；客户端需支持 `u`/`p` 认证），或继续用设置里的旧 Subsonic 用户名密码
5. **后台播放**：播放后切到其他 App 或锁屏，音乐继续播放；锁屏/通知栏可控制上一首/下一首/暂停。注意 iOS Safari 需添加到主屏幕后后台播放更稳定，且不要手动杀掉浏览器
6. **添加到主屏幕（PWA）**：**PWA/Service Worker 需要 HTTPS**（或 localhost），纯 http 的 IP 访问无法安装、离线缓存也不生效。配好 HTTPS 反代后：手机浏览器打开页面 → 分享/菜单 → 「添加到主屏幕」；桌面 Chrome 点地址栏右侧安装图标。添加后从桌面图标打开，全屏运行

## 部署

官方发布的是 **Docker 多架构镜像（linux/amd64、linux/arm64）**，推送到 GHCR，标签为 `latest` 和提交 SHA；**不发布预编译二进制**，二进制需自行从源码构建（见下）。默认端口 **9528**。

### 1. Docker Compose（推荐）

仓库根目录的 `docker-compose.yml` 即可直接用；改端口只需改一个变量（宿主机映射端口与容器监听端口同步）：

```bash
mkdir -p data music
docker compose up -d            # 默认 9528
PORT=8080 docker compose up -d  # 改端口
```

compose 要点：`music` 只读挂载（`:ro`）、`data` 卷可写、根文件系统只读 + tmpfs `/tmp`、`cap_drop: ALL`、`no-new-privileges`、内置 healthcheck（`musichub healthcheck`）、日志轮转（10m × 3）。

### 2. Docker 单命令

```bash
docker run -d --name MusicHub --restart unless-stopped \
  -p 9528:9528 -v ./data:/data -v ./music:/music:ro \
  ghcr.io/gugetang/musichub:latest
```

### 3. 源码构建

需要 **Go 1.26**（以 `go.mod` 为准）：

```bash
CGO_ENABLED=0 go build -o musichub .
PORT=9528 DATA_DIR=./data MUSIC_DIR=./music ./musichub
```

### 健康检查

```bash
curl http://127.0.0.1:9528/api/health
# {"service":"MusicHub","status":"ok"}
docker compose ps   # STATUS 显示 (healthy)
```

镜像和 compose 的 healthcheck 使用内置子命令 `musichub healthcheck`（请求本机 `/api/health`，按 `PORT` 环境变量）。

### 备份与回滚

- **备份**：停掉容器后整体备份 `data` 目录（SQLite 主文件连同 `-wal` / `-shm` 一起，运行中直接拷单个 `.db` 可能丢未落盘数据）；`music` 按你自己的音乐库备份即可。
  ```bash
  docker compose down
  tar czf musichub-data-$(date +%F).tar.gz data
  docker compose up -d
  ```
- **回滚**：镜像除 `latest` 外还有每个提交的 SHA 标签，把 compose 里的 `image:` 改成旧版本再拉取即可：
  ```yaml
  image: ghcr.io/gugetang/musichub:<旧提交的完整SHA>
  ```
  ```bash
  docker compose pull && docker compose up -d
  ```
  回滚前建议先备份 `data`，避免新版本的数据格式与旧版本不兼容。

## 环境变量

设置页里保存的值优先于环境变量（环境变量作为初始默认）。

| 变量 | 默认 | 说明 |
|---|---|---|
| `PORT` | `9528` | 监听端口（compose 中同时决定宿主机映射端口） |
| `DATA_DIR` | `./data`（镜像内 `/data`） | 数据目录（SQLite，含设置/歌单/收藏） |
| `MUSIC_DIR` | `./music`（镜像内 `/music`） | 本地音乐目录 |
| `SUBSONIC_USERNAME` | `admin` | Subsonic 用户名 |
| `SUBSONIC_PASSWORD` | 空 | Subsonic 密码，不设接口不可用 |
| `OPENLIST_URL` | 空 | OpenList 地址 |
| `OPENLIST_TOKEN` | 空 | OpenList Token（直连，不用用户名密码登录） |
| `OPENLIST_ROOT` | `/` | OpenList 浏览根目录 |
| `LX_SOURCE_URL` | 空 | LX 音源脚本 URL（服务端执行，只填可信源） |
| `RESOLVE_URL_TEMPLATE` | 空 | 聚合搜索播放解析接口模板，含 `{source}` `{id}` |

OpenList 的 exts（扩展名过滤）在设置页配置，无对应环境变量。
