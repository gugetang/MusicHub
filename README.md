# MusicHub

网页音乐播放器：本地音乐 + OpenList 云端 + Subsonic 接口 + 聚合搜索。Go 单二进制，Apple Music 风格界面。

## 功能

- **网页播放器**：发现音乐、聚合搜索、本地音乐、OpenList 云端、我的歌单、设置；底部播放栏（进度/音量/顺序/随机/单曲循环），手机端底部标签栏 + 迷你播放器
- **后台播放**：Media Session API，锁屏/通知栏显示封面、歌名、歌手，可上一首/下一首/播放暂停；切后台、锁屏继续播放；播放队列、进度、音量、模式存 localStorage，刷新恢复
- **PWA**：可添加到主屏幕，像 App 一样打开（见下）
- **本地音乐**：扫描音乐目录（mp3/flac/m4a/ogg/wav），解析 ID3v2/FLAC 标签与封面，列表/搜索/流式播放（Range）
- **OpenList 云端**：配置 OpenList 地址账号后浏览云盘目录，直接流式播放
- **Subsonic 接口**：`/rest`，支持 ping、getArtists、getAlbum、getAlbumList2、search3、stream、getCoverArt、歌单等，第三方 Subsonic 客户端可连
- **聚合搜索**：网易云、QQ音乐、酷狗、酷我、咪咕五平台元数据聚合去重；播放链接由自定义解析源提供（设置里填解析接口 URL 模板，`{source}`/`{id}` 占位，接口返回 JSON `{"url":"..."}` 或纯文本 URL），未配置时点击提示
- **歌单**：创建/删除/加歌/移除，本地、云端、搜索结果都可加入

## 使用说明

部署完成后浏览器打开：

```
http://IP或域名:9528/
```

1. **本地音乐**：把音乐文件放进 `music` 目录，点「本地音乐」页的扫描按钮（启动时也会自动扫描）
2. **OpenList 云端**：在「设置」填 OpenList 地址、账号、密码，保存后到「OpenList云端」浏览播放
3. **聚合搜索**：输入歌名搜索五平台结果；播放需先在设置里配置解析接口模板
4. **Subsonic**：在设置里设 Subsonic 用户名密码，客户端服务器地址填 `http://IP:9528` 即可
5. **后台播放**：播放后切到其他 App 或锁屏，音乐继续播放；锁屏/通知栏可控制上一首/下一首/暂停。注意 iOS Safari 需添加到主屏幕后后台播放更稳定，且不要手动杀掉浏览器
6. **添加到主屏幕**：手机浏览器打开页面 → 分享/菜单 → 「添加到主屏幕」；桌面 Chrome 点地址栏右侧安装图标。添加后从桌面图标打开，全屏运行

## 部署

镜像与二进制支持 **linux/amd64、linux/arm64**，默认端口 **9528**。

### 1. Docker Compose（推荐）

```yaml
services:
  musichub:
    image: ghcr.io/gugetang/musichub:latest
    container_name: MusicHub
    restart: unless-stopped
    init: true
    ports:
      - "9528:9528"
    volumes:
      - ./data:/data
      - ./music:/music
    environment:
      # PORT: "9528"  # 监听端口，默认 9528
      # MUSIC_DIR: "/music"  # 本地音乐目录
      # OPENLIST_URL: "http://192.168.1.1:5244"  # OpenList 地址，也可在网页设置里填
      # OPENLIST_USERNAME: "admin"
      # OPENLIST_PASSWORD: "change-me"
      # SUBSONIC_USERNAME: "admin"  # Subsonic 用户名
      # SUBSONIC_PASSWORD: "change-me"  # Subsonic 密码，不设则 Subsonic 接口不可用
      # RESOLVE_URL_TEMPLATE: "https://example.com/resolve?source={source}&id={id}"  # 聚合搜索播放解析接口
    logging:
      driver: json-file
      options:
        max-size: "10m"
        max-file: "3"
```

```bash
docker compose up -d
```

### 2. Docker 单命令

```bash
docker run -d --name MusicHub --restart unless-stopped \
  -p 9528:9528 -v ./data:/data -v ./music:/music \
  ghcr.io/gugetang/musichub:latest
```

### 3. 二进制 / 源码

```bash
CGO_ENABLED=0 go build -o musichub .
PORT=9528 DATA_DIR=./data MUSIC_DIR=./music ./musichub
```

## 环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `PORT` | `9528` | 监听端口 |
| `DATA_DIR` | `./data` | 数据目录（SQLite） |
| `MUSIC_DIR` | `./music` | 本地音乐目录 |
| `OPENLIST_URL` | 空 | OpenList 地址（也可在网页设置） |
| `OPENLIST_USERNAME` | 空 | OpenList 账号 |
| `OPENLIST_PASSWORD` | 空 | OpenList 密码 |
| `SUBSONIC_USERNAME` | `admin` | Subsonic 用户名 |
| `SUBSONIC_PASSWORD` | 空 | Subsonic 密码，不设接口不可用 |
| `RESOLVE_URL_TEMPLATE` | 空 | 聚合搜索播放解析接口模板，含 `{source}` `{id}` |
