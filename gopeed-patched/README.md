# gopeed-patched — 本机在用的 gopeed 1.9.3 补丁版

服务器 `192.0.2.10` 上的 `/opt/gopeed/bin/gopeed` **不是官方原版**，是 `gd/` 目录源码编译出来的 headless 版
（`go build ./cmd/gopeed-headless -tags nosqlite`，只开 REST、不嵌前端，`/` 返回 404，和官方 headless 行为一致）。

这份源码在官方 1.9.3 基础上叠了 **9 类本地改动**，并从官方 **2.0 回移了 7 项能力**（见下文「[从官方 2.0 回移的 7 项能力](#从官方-20-回移的-7-项能力)」）。先看九类本地改动（表格按「能被删的都删了、缺的能力都补上」排列）：

| 改动 | 文件 | 说明 |
| --- | --- | --- |
| 解压密码表 | `pkg/base/model.go`、`pkg/download/extract_password.go`、`pkg/download/downloader.go` | `archive.passwords` 全局候选密码，按顺序试；任务自带 `opts.extra.archivePassword` 优先 |
| 解压后延迟删除 | `pkg/download/downloader.go` | 全局 `archive.deleteAfterExtract` 真正生效 + 解压完成 5 秒后才删压缩包 |
| **下载完成后自动改名**（新增） | `pkg/base/model.go`、`pkg/download/downloader.go`、`internal/protocol/bt/fetcher.go` | 建任务时给 `opts.rename`，任务 done 后 gopeed 自己 `os.Rename`，并同步任务记录里的名字 |
| **路径映射**（新增） | `pkg/base/model.go`、`pkg/download/downloader.go` | 配置项 `pathMappings: [{from,to}]`，建任务时把 `opts.path` 按最长前缀换成本机真实路径 |
| **BT 删除空指针保护**（新增） | `internal/protocol/bt/fetcher.go` | `Close()` 检查 `client != nil` 再取 `Torrents()`，避免删任务时 panic |
| **做种自动清理**（2026-11-14 合并） | `pkg/base/model.go`、`pkg/download/seed_autoremove.go` | `seedAutoRemove{enable,ratio,idleMinutes}`：BT 任务 done 后分享率达标、或连续 N 分钟没有上传字节，就删掉任务记录（`force=false`，磁盘文件保留），后台每 10 分钟扫一次 |
| **启动后自动续传**（2026-11-14 合并） | `pkg/base/model.go`、`pkg/download/resume_on_start.go`、`pkg/download/downloader.go` | `resumeOnStart`（默认 true）：重启后把原本 running/wait 的任务自动继续；手动暂停的不动 |
| **代理只管 HTTP**（2026-11-14） | `pkg/base/model.go`、`pkg/download/downloader.go` | `proxy.mode` = `off`/`all`/`partial` + `proxy.keywords[]`；只有 http 协议拿到代理函数，BT 永远直连；partial 模式按请求 URL 子串匹配，命中才走代理 |
| **移除 ed2k 协议**（2026-11-14） | 删除 `internal/protocol/ed2k/`、`pkg/protocol/ed2k/`；`pkg/download/model.go`、`go.mod` | ed2k 全链路删掉（FetcherManager 只留 http/bt、goed2k 依赖移除），`ed2k://` 链接统一报 `unsupported protocol` |

完整 diff 一次打全：**`local-patches.patch`**（共 **43 个文件**：**22 个新增、17 个改动、4 个删除**（ed2k 两个目录）；5615 行；`patch -p1 --remove-empty-files` 可直接打，已 dry-run + 实打后与源码树逐字节比对验证）。

> **2026-11-14 合并说明**：另一个 agent 曾用「官方 1.9.3 + 做种清理」重编了一版覆盖线上，把这里的改名 / 路径映射 / 密码表 / 延迟删包全丢了。现在两边已经合并回一份源码树（就是本目录 `gd/`），线上二进制 `1.9.3-local` 同时带全部七类改动，编译命令见下。

```bash
# 合并版（线上就是它）
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags "nosqlite,web" -trimpath \n  -ldflags "-s -w -X github.com/GopeedLab/gopeed/pkg/base.Version=1.9.3-local" -o gopeed ./cmd/web
```
旧的 `delete-after-extract.patch` 只含解压那一半，留着当分项参考。

## 为什么需要这些补丁

### 解压后删除

官方 v1.9.3 有两个问题，导致面板里「解压后删除」形同虚设：

1. **全局开关没人读**：`doOnDone` 只读了 `archive.autoExtract`，`archive.deleteAfterExtract` 写进配置后没有任何代码使用。
2. **就算生效也是立刻删**：`handleExtractionResult` 解压一结束就 `os.Remove`，没有延迟；刚解压完的大文件还在被索引/播放时删源包容易互相干扰。

### 自动改名 + 删除删到改名后文件

原来 gopeed 三件事都缺，只能在外面挂一个 8091 的「推送网关」补：

1. 没有「下载完成后改成我想要的名字」的能力（`opts.name` 是**加任务时**就改名，会破坏 `autoTorrent`/`autoExtract` 的后缀判断，且 BT 任务实际落盘目录名来自种子元数据，改不动）；
2. 删除任务时按 `meta` 里的原始路径删，文件改过名就删不到，所以网关另外提供了一个 `/cleanup`；
3. 没有「调用方视角的目录 → 本机真实目录」的映射表，网关只能把调用方给的绝对路径原样透传。

三样现在都进了 gopeed 本体，网关（`gopeed-push`，8091 端口）已经拆掉。

## 补了什么

### 1. 让全局解压删除开关生效（`doOnDone`）

```go
// Determine if the archive should be deleted after extraction.
// The per-task flag wins; otherwise fall back to the global config.
// (Upstream only reads Archive.AutoExtract here, so the global
// archive.deleteAfterExtract switch had no effect at all.)
if !e.DeleteAfterExtract && cfg != nil && cfg.Archive != nil {
    e.DeleteAfterExtract = cfg.Archive.DeleteAfterExtract
}
```

任务级 `opts.extra.deleteAfterExtract` 优先，没设就跟随全局。

### 2. 删除延后 5 秒、放到独立 goroutine（`handleExtractionResult`）

```go
// archiveDeleteDelay is how long an archive stays on disk after a successful extraction
const archiveDeleteDelay = 5 * time.Second
```

```go
if deleteAfterExtract {
    files := append([]string(nil), archiveFiles...)
    go func() {
        time.Sleep(archiveDeleteDelay)
        for _, archiveFile := range files {
            deleteErr := os.Remove(archiveFile)
            ...
        }
    }()
}
```

- 解压成功 → 先把任务置成 `extractStatus=done`，5 秒后再删压缩包（多卷逐个删）。
- 删除在 goroutine 里做，不占 gopeed 那条**单线程**解压队列（`pkg/download/extract_queue.go` 是串行 worker）。
- 日志：`archive deleted after extraction: <path>` / `delete archive after extraction failed: <path>`，写在 `/opt/gopeed/storage/logs/core.log`，**不在 journald**。

### 3. 下载完成后自动改名（`opts.rename`）

`pkg/base/model.go` 的 `Options` 加了字段：

```go
// Rename is the name the download result gets once the download is done.
// It is a bare file name (no directory separator). For a single file task the
// original extension is kept when Rename has none; for a multi file task the
// torrent folder is renamed. After a successful rename Name is updated to the
// new base name, so task display and "delete with files" follow the new name.
Rename string `json:"rename"`
```

`pkg/download/downloader.go` 的 `watch()` 里，任务转 done、`storage.Put` 之后立刻 `d.applyRename(task)`，
**接在所有后处理（autoTorrent / autoExtract）读磁盘路径之前**，这样它们看到的都是改名后的路径。

`applyRename` / `renameResult` / `cleanRenameName` 的规则（和老网关一致）：

- 只接受裸文件名：空、" . "、" .. "、含 `/` 或 `\` 都直接放弃（只 WARN，不影响下载本身）。
- 单文件任务、新名字没有扩展名 → 沿用原文件扩展名。
- 多文件（BT 种子带文件夹）→ 改的是那个文件夹名。
- 目标已存在 → 报错放弃，**不覆盖**。
- 改名成功 → 把 `task.Meta.Opts.Name`（以及 `Res.Name` 或 `Files[0].Name`）一起改成新名字，于是：
  - 任务列表显示新名字；
  - `DELETE /api/v1/tasks/{id}?force=true` 按新名字删，**删到的就是改名后那份文件**，不再需要 `/cleanup`。

BT 任务做种时会盯着原路径，文件一改名它以为数据丢了，会按旧名重建 `.part`，极端情况下 anacrolix 会 panic。
所以 `internal/protocol/bt/fetcher.go` 加了 `DetachForRename()`：`os.Rename` 之前先把这条种子从 client 摘掉（`safeDrop` + `torrentDropFunc` + 非阻塞通知 `uploadDoneCh`），
并把任务标记成 `Uploading=false`，重启也不会恢复上传。`Close()` 里那次 `uploadDoneCh <- nil` 也改成了非阻塞 select（cap=1，重复关闭原来会永久阻塞）。
`Close()` 结尾原来直接 `len(client.Torrents())`，上一个任务把 client 关掉（`client = nil`）之后再删任务就会空指针 panic
（日志里 `panic: DELETE /api/v1/tasks/...` 出现过多回），现在加了 `client != nil &&` 守卫。

### 4. 路径映射（`pathMappings`）

`pkg/base/model.go` 的 `DownloaderStoreConfig` 加了：

```go
type PathMapping struct {
	From string `json:"from"`
	To   string `json:"to"`
}
```

`initOptions()` 里在 `util.ReplacePathPlaceholders` 之后、`WhiteDownloadDirs` 白名单检查之前，把 `opts.Path` 过一遍 `MapPath`：

```go
if storeConfig, err := d.GetConfig(); err == nil {
	opts.Path = storeConfig.MapPath(opts.Path)
}
```

`MapPath` 按 `path.Clean` 之后的最长 `From` 前缀匹配，剩下的路径原样拼到 `To` 后面；没命中就原样返回。
典型配置（本机）：

```json
"pathMappings": [
  {"from": "/media",     "to": "/mnt/nas/media"},
  {"from": "/downloads", "to": "/mnt/nas/dl"}
]
```

于是调用方（anime-go、面板、插件）可以一直用自己那套挂载路径 `/media/新番追更/...`，gopeed 这边落到 `/mnt/nas/media/新番追更/...`。

## 构建（Windows 交叉编译到 zero3 的 arm64）

```bash
cd gd
export TMP=/d/DSH/_work/tmp TEMP=/d/DSH/_work/tmp TMPDIR=/d/DSH/_work/tmp \
       GOCACHE=/d/DSH/_work/gocache GOPATH=/d/DSH/_work/gopath \
       GOFLAGS="-mod=mod -buildvcs=false" GOPROXY=https://goproxy.cn,direct \
       GOOS=linux GOARCH=arm64 CGO_ENABLED=0
/d/DSH/.tools/go1.27.3/go/bin/go.exe build -tags "nosqlite" -trimpath \
  -ldflags "-s -w -X github.com/GopeedLab/gopeed/pkg/base.Version=1.9.3-headless" \
  -o /d/DSH/_work/gopeed-linux-arm64 ./cmd/gopeed-headless
```

要点：

- **必须带 `GOOS=linux GOARCH=arm64 CGO_ENABLED=0`**。漏了会产出 Windows PE，上传后 systemd 报 `status=203/EXEC`（Exec format error）——已经踩过一次。
- 一定要编 `./cmd/gopeed-headless`（本仓库自带的无 UI 入口，`WebEnable: false`）。`./cmd/web` 需要 `//go:embed dist/*` 里的 Flutter 产物，而且会挂上 web 路由。
- 产物约 38.5 MB（`-trimpath -s -w`），和官方 headless 版大小相仿。
- 源码里的 `ui/` 目录已删掉（构建 headless 用不到，能省 2 MB+）；要编 `cmd/web` 得先把 Flutter 前端产物放回去。

## 部署

```bash
# 上传后
systemctl stop gopeed
cp -a /opt/gopeed/bin/gopeed /opt/gopeed/bin/gopeed.bak.$(date +%Y%m%d-%H%M%S)
install -m 0755 -o root -g root /root/gopeed-new /opt/gopeed/bin/gopeed
systemctl start gopeed
curl -s http://127.0.0.1:9999/api/v1/info        # {"version":"1.9.3-headless",...}
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:9999/   # 404
```

bolt 数据库（`/opt/gopeed/storage/gopeed.db`）与配置文件向后兼容，换 binary 不丢任务；`/opt/gopeed/bin/gopeed.bak.*` 留着回滚。

配置（`pathMappings` 等）用 `PUT /api/v1/config` 整包写入，注意是**整包替换**，改之前先 `GET` 一份。

## 验证记录

1. 全局 `archive.deleteAfterExtract=true`，推一个 zip：日志 `auto extract archive completed` 后正好 5 秒出现 `archive deleted after extraction`，解压出的文件保留。
2. 把全局开关改成 `false` 再推一次：12 秒后压缩包仍在（开关确实生效，不是无脑删）；之后改回 `true`。
3. `GET /api/v1/config` 里 `archive.passwords` 仍在（`["loivip.com"]`），密码表功能没被破坏。
4. **改名**：`POST /api/v1/tasks` 带 `opts:{path:"/media/_t", rename:"剧集 第01话"}`，落盘为 `/mnt/nas/media/_t/剧集 第01话.html`
   （`/media` → `/mnt/nas/media` 的映射生效，`.html` 后缀自动沿用，任务记录 `name` 同步成 `剧集 第01话.html`）。
5. **删到改名后文件**：同一任务 `DELETE /api/v1/tasks/{id}?force=true` 后，`/mnt/nas/media/_t` 目录里文件消失。
6. **BT 单文件**：自造只有 webseed（BEP19 url-list）的种子，`opts:{path:"/media/_b", rename:"BT 测试 第01话"}` →
   落盘 `/mnt/nas/media/_b/BT 测试 第01话.bin`（`.bin` 后缀沿用），`uploading=false`，20 秒后旧名 `.part` 没有回来，
   `force` 删除后目录清空。这条同时验证了 `DetachForRename`：不先摘种子就直接改名，anacrolix 会按旧名重建 `.part`。
7. **BT 多文件**：同样自造种子（3 个文件、含子目录），`rename:"多文件 第02话"` → 磁盘上是
   `多文件 第02话/{a.bin,c.txt,sub/b.bin}`，`meta.res.name` 与新目录名一致，`force` 删除把整个目录删掉。
8. **8091 已释放**：`ss -lntp | grep 8091` 无输出；`systemctl is-active gopeed-push` = `inactive`，单元与 `/opt/gopeed-push`、`/var/lib/gopeed-push` 均已删除；
   Caddyfile 里指向 8091 的 `/push /status /jobs /cleanup /health` 反代块也已整段移除（`caddy validate` 通过）。

## 注意

- **升级官方版本会丢这些改动**。升级前把 `local-patches.patch` 重新打到新源码上（含密码表、延迟删包、改名、路径映射、BT 删除空指针保护、做种自动清理、启动续传、代理分流、移除 ed2k 共九部分，以及从 2.0 回移的七项能力）。
- 加密压缩包密码是**按任务**存 `opts.extra.archivePassword`，全局密码表在 `archive.passwords`，两者可以并存，任务级优先。
- 改名是「下载完成之后」做，不是下载前。想下载前就定名得用 `opts.name`，但那会破坏后缀判断，不建议。
- 曾经有个叫 `gopeed-extract-clean` 的外挂 Python 守护进程做解压删除，已彻底删掉（systemd 单元、`/opt/gopeed-extract-clean`、`/var/lib/gopeed-extract-clean` 全部移除）。
- 曾经有个叫 `gopeed-push` 的推送网关（8091）做改名/映射/清理，同样已彻底删掉，功能已并入 gopeed 本体。

## 6. 做种自动清理 `seedAutoRemove`

BT 任务正常下载完成后，满足下面任意一条就把**任务记录**删掉（`force=false`，磁盘文件不动）：

- 分享率（上传 ÷ 下载）≥ `ratio`
- 连续 `idleMinutes` 分钟没有任何新的上传字节（没人拉了）

```json
"seedAutoRemove": { "enable": true, "ratio": 2, "idleMinutes": 30 }
```

- `ratio: 0` / `idleMinutes: 0` 分别表示不按该条件判断；`enable: false` 全关
- 后台**每 10 分钟**扫一次（`seedAutoRemoveInterval`），所以 `idleMinutes` 要明显大于 10 才有意义
- 跳过 `extractStatus` 为 `queued/waitingParts/extracting` 的任务，避免删掉正在解压的记录
- 空闲时长用内存里的「上传字节数多久没涨」判断，进程重启会给每个任务重新计时

## 7. 启动后自动续传 `resumeOnStart`

gopeed 加载任务时会把所有非 done/error 任务统一置为 `pause`（`Setup` 里写死），所以进程重启后下到一半的任务会全部停住。
补丁在同一个循环里先记下原本是 `running`/`wait` 的 ID，2 秒后逐个 `Continue`：

```json
"resumeOnStart": true
```

- 缺省或没有这个键 = 开；`false` 关
- 手动暂停的任务落盘状态就是 `pause`，不在恢复名单里
- 日志：`resume on start: found N unfinished tasks` / `resume on start: 已恢复 N 个未完成任务`

## 8. 代理只作用于 HTTP，并支持按网址关键字分流

原版把 `proxy` 交给每个协议：`bt` 拿它当 tracker/peer 的 HTTP 代理，`http` 拿它当下载代理，
实际用起来 BT 挂代理只会拖慢 tracker 和 peer 发现，所以本补丁把范围收紧：

- `downloader.setupFetcher` 里按 `fm.Name()` 判断，**只有 `http` 拿到代理函数**；`bt` 一律返回 `nil`（直连）。
- 配置加了 `mode` 与 `keywords`：

```json
"proxy": {
  "enable": true,
  "mode": "partial",
  "keywords": ["github.com", "pixiv"],
  "scheme": "http",
  "host": "127.0.0.1:7890",
  "usr": "",
  "pwd": ""
}
```

| `mode` | 行为 |
| --- | --- |
| `off` | 谁都不走代理 |
| `all` | 所有 HTTP / HTTPS 下载走代理 |
| `partial` | 只有请求网址里含 `keywords` 任意一项（子串、不区分大小写）才走代理，其余直连 |

- 兼容老配置：`mode` 为空时按 `enable` 推成 `all` / `off`，`Init()` 会把两者同步写回。
- 判断发生在**每次请求**（`Transport.Proxy` 回调里 `Resolve(r.URL)`），所以改配置、加关键字对正在跑的任务立即生效，不用重建客户端。
- `keywords` 为空 = partial 模式下谁都不走代理（不会误把所有流量塞进代理）。
- 任务级的 `req.proxy`（`follow` / `none` / `custom`）仍然优先，语义不变。
- 扩展安装用的 git clone 只认 `all` 模式（`ToUrl()`），`partial` 时按直连处理。

## 从官方 2.0 回移的 7 项能力

2026-11-29 从官方 `v2.0.0` 回移到这份 1.9.3 树上，全部已在本机实测。**不是升到 2.0**：外壳仍是 1.9.3，
只把 2.0 里值得要的接口与数据结构拿过来，所以 `cmd/gopeed-headless`、九类本地补丁、`/api/v1/proxy` 都照旧。

| # | 能力 | 端点 / 配置 | 主要文件 |
| --- | --- | --- | --- |
| 1 | 轻量运行状态 | `GET /api/v1/tasks/{id}/status` | `pkg/download/runtime_status.go` |
| 2 | 显式释放 resolve | `DELETE /api/v1/resolve/{id}` | `pkg/download/downloader.go`（`ReleaseResolve`） |
| 3 | 任务组 | `POST /api/v1/tasks/batch` 返回 `{taskIds, parentId?}`、`GET /api/v1/task-groups` | `pkg/download/task_group.go` |
| 4 | BT 统计拆分 | `GET /api/v1/tasks/{id}/stats` 返回 `{snapshot, runtime}` | `pkg/protocol/bt/model.go`、`internal/protocol/bt/stats.go` |
| 5 | DHT / PEX / Tracker 订阅 | `protocolConfig.bt.disableDht`、`disablePex`、`trackerSubscribeUrls`、`customTrackers`、`autoUpdateTrackers` | `internal/protocol/bt/{config,trackers}.go` |
| 6 | 校验和 | 建任务时 `opts.extra.checksum = {algorithm, expected}` | `pkg/protocol/http/model.go`、`internal/protocol/http/fetcher.go` |
| 7 | GitHub 镜像 / 协议任务 | `POST /api/v1/mirrors/{provider}/candidates`、`POST /api/v1/protocols/{p}/jobs/{n}/trigger`、`GET /api/v1/protocols/jobs` | `internal/githubmirror/`、`pkg/download/{mirror,protocol_jobs}.go` |

### 1. `GET /api/v1/tasks/{id}/status`

面板原来每 1.5 秒拉一次 `GET /api/v1/tasks`（全量 `Task` 对象，含 `meta.res.files` 全表），任务一多就是纯烧 CPU。
新端点只回计数：

```json
{"status":"running","used":136727700,"speed":1048576,"downloaded":33554432,"total":33554432,
 "uploadSpeed":0,"uploaded":0,"extractStatus":"","extractProgress":0,
 "files":[{"index":0,"size":33554432,"downloaded":33554432}]}
```

- `used` 是**累计耗时**（`util.Timer`，纳秒），不是剩余时间。
- `files` 按 `opts.selectFiles` 映射回 `res.files` 的下标，所以 `index` 不一定连续。
- 未 resolve 完时（`meta.res == nil`）HTTP 任务用 `opts.size` 顶 `total`；BT 任务返回 0。

**踩坑（已修）**：初版照抄 2.0 的 `task.lock.Lock()` → `task.statusLock.Lock()` 顺序，而 `doStart` 在持有
`task.lock` 期间**同步**调 `fetcher.Resolve()`（磁力解析可能 30 秒以上），于是 BT 任务 resolving 期间这个端点直接卡死 6 秒超时。
2.0 有 `runGeneration` 会话化 resolve 才敢这么加锁，本移植版没有，改成：

1. 先只拿 `statusLock` 拷出 `Status` 与 `Progress` 计数（这个锁只被持有几条指令）；
2. 已 resolve 的再 `task.lock.TryLock()`，**拿不到就返回已采样的计数**，绝不排队等；
3. 读 `fetcher.Progress()` 包一层 `defer recover()`（anacrolix 的 `#972` 崩溃）。

### 2. `DELETE /api/v1/resolve/{id}`

1.9.3 的 `rid` 只能用在 `POST /api/v1/tasks`（`Create` 里 `defer delete(d.fetcherCache, rrId)`），
resolve 完又不想建任务时，fetcher 会一直挂在 `fetcherCache` 里，直到进程重启。
新端点显式释放：从 `fetcherCache` 摘掉并 `fetcher.Close()`。**未知 / 重复 id 一律 200 + `data:null`**（幂等）。

### 3. 任务组 `TaskGroup`

```json
POST /api/v1/tasks/batch
{"reqs":[{"req":{"url":"..."}},{"req":{"url":"..."}}],"group":true,"groupName":"我的合集","opts":{"path":""}}
→ {"code":0,"data":{"taskIds":["...","..."],"parentId":"KYQ_odHabQB_uPSCNcuRb"}}
```

- `Task` 加 `parentId`；`TaskGroup{id,name,path,createdAt}` 单独存 `task_group` bucket。
- 建组时在 `parentPath` 下 `MkdirAll(组名)`，重名自动加 `(1)`、`(2)`…（最多试 1000 次）；`group:true` 且 `opts.path` 为空时，任务直接落进组目录。
- `DELETE /api/v1/tasks?id=<parentId>&force=true` **删组连同成员任务**；`force=true` 时连组目录一起删。
- `GET /api/v1/task-groups` 由 REST 层按 `task.parentId` 现算 `taskIds`（空组不返回）。
- **兼容性**：`data` 从原来的 `["id1","id2"]` 变成 `{"taskIds":[...],"parentId":"..."}`。旧客户端解数组会失败 —— 面板已同步改。
- **踩坑（已修）**：`Delete` 原来先 `GetTasksByFilter(filter)` 按**任务 id** 匹配，组 id 不是任何任务 id，
  `deleteTasks` 为空就 `return` 了，后面「按 ParentID 扩展同组」根本跑不到，表现为**删组静默 200 却什么都没删**。
  现在开头先把 `filter.ids` 里的组 id 摘出来、把成员任务 id 补进去，再走原逻辑。

### 4. BT 统计拆成 `snapshot` + `runtime`

`GET /api/v1/tasks/{id}/stats` 的 `data` 从扁平结构改成两层：

```json
{"snapshot":{"seedBytes":0,"seedRatio":0,"seedTime":0,
             "pieceMap":{"encoding":"bitset-v1","pieceCount":1234,"pieceSize":262144,
                         "completedPieces":900,"data":"<base64>"}},
 "runtime":{"totalPeers":40,"activePeers":12,"connectedSeeders":3,"connectedLeechers":9,
            "peers":[{"address":"1.2.3.4:51413","client":"qBittorrent 4.6","downloadSpeed":524288,
                      "uploadSpeed":0,"pieceCount":900,"completion":0.73,"relevance":0.81,
                      "source":"dht","transport":"utp"}]}}
```

- `snapshot` = 停了也有意义的数据（做种量、分享率、分块位图），落 `task_stats` bucket 持久化；
  `runtime` = 只在跑着时有效的遥测（节点、当前速度），只放内存。
- `pieceMap` 是 `bitset-v1`：一字节 8 个 piece、**LSB 优先**、置位 = 本地已完成且校验通过。
- **`snapshot` 可能是 `null`**：anacrolix 恢复存储/校验分块期间 `PieceStateRuns()` 的 `Ok` 为 false，
  这时宁可回 `null` 让上层保留上一次可信位图，也不能拿一张全空位图覆盖掉。
- 面板还没调 `done` 任务时不拉 `/stats`，所以**已完成的 BT 任务详情页**读的是持久化快照，重启后仍在。
- `connectedLeechers = activePeers - connectedSeeders`（anacrolix 不直接给这个数）。

### 5. DHT / PEX 开关 + Tracker 订阅后端化

```json
"protocolConfig": {"bt": {
  "listenPort": 0, "seedKeep": false, "seedRatio": 1, "seedTime": 7200,
  "trackerSubscribeUrls": ["https://raw.githubusercontent.com/ngosang/trackerslist/master/trackers_all.txt", "..."],
  "customTrackers": ["udp://tracker.example.com:80/announce"],
  "autoUpdateTrackers": true,
  "disableDht": false,
  "disablePex": false,
  "state": { "trackerSources": {...}, "trackerSubscriptionStatuses": {...}, "lastTrackerUpdateTime": "..." }
}}
```

- **`trackers` 字段没了**，拆成 `trackerSubscribeUrls`（后端定时拉）+ `customTrackers`（手填）。
  1.x 的老配置在 `NormalizeConfig` 里自动迁移：读到 `trackers` 且 `customTrackers` 为空就搬过去，**不丢用户配置**。
- 光有 `NormalizeConfig` 不够：`PUT /config` 才走它，而 db 里存的还是老结构，`GetConfig` 直接读出来就是 argv。
  所以 `Setup()` 里补了 `normalizeStoredProtocolConfigs()`，启动时把已存的 protocolConfig 重跑一遍归一化，
  有变化才写回并打一行 `protocol config migrated to the current layout`。**升级二进制后第一次启动就完成迁移**，
  不需要手工改 db 或重新保存设置。
- 默认 11 个订阅源（ngosang 8 个 + XIU2 3 个），每源上限 2 MiB、最多 64 个源、单个列表最多 2 万条 tracker。
- 后台 job `bt/update-trackers`，`Every: 24h`、`Timeout: 90s`，并发度 4。**只有 `autoUpdateTrackers: true` 时定时任务才跑**，
  手动 `POST /api/v1/protocols/bt/jobs/update-trackers/trigger` 无视这个开关（`source=manual`）。
- 订阅结果缓存在 `state.trackerSources`，`state` 由后端维护；`PUT /api/v1/config` 是整份替换，
  所以 `PutConfig` 里加了 `mergeProtocolState`，把旧 `state` 塞回入参，**面板存设置不会清掉订阅缓存**。
- `disableDht` / `disablePex` 映射到 anacrolix 的 `cfg.NoDHT` / `cfg.DisablePEX`，**改完要重启进程才生效**（客户端是全局单例）。

### 6. 校验和 `ChecksumOption`

建任务时给 `opts.extra.checksum`，下载完成后按文件算一遍，不匹配就把任务判 `error`：

```json
{"req":{"url":"https://example.com/a.iso"},"opts":{"extra":{"checksum":{"algorithm":"sha256","expected":"8e4b9e97..."}}}}
```

- 算法 `md5`(32) / `sha1`(40，也接受 `sha-1`) / `sha256`(64，也接受 `sha-256`)，`expected` 必须是 hex。
  非法算法/长度/非 hex 在 **resolve 阶段**就报错（`ChecksumOption.Validate()`），不会先下 32 MB 再告诉你写错了。
- 校验失败 → `checksum mismatch: expected X, got Y`，任务 `error` 并置 `checksumFailed`；
  下次重试会**清空文件重新全量下载**（不能只重传未完成的连接 —— `Completed` 只代表下载循环跑完了，不代表字节对）。
- 注意只对**单文件** HTTP 任务生效（`SingleFilepath()`），多文件/种子任务不校验。

### 7. GitHub 镜像 + 协议任务触发

```json
POST /api/v1/mirrors/github/candidates  {"url":"https://github.com/o/r/releases/download/v1/a.zip"}
→ {"code":0,"data":{"urls":["<官方原链>","https://fastgit.cc/<原链>","https://gh-proxy.com/<原链>","https://ghfast.top/<原链>"]}}

GET  /api/v1/protocols/jobs
→ [{"protocol":"bt","name":"update-trackers","every":86400,"timeout":90,"lastSuccess":"...","failures":0}]

POST /api/v1/protocols/bt/jobs/update-trackers/trigger   （同步等任务跑完，最长 90 秒）
```

- 候选列表**官方 URL 永远第一个**；只对 `github.com` 与 `raw.githubusercontent.com` 生效；
  `jsdelivr` 只用于 raw 单文件（重写成 `mirror/owner/repo@ref/path`），release 下载走 `ghProxy` 拼接；
  GitHub **API** 地址永不镜像。
- 配置落 `githubMirror: {enabled, mirrors:[{type,url,isBuiltIn,isDeleted}]}`，4 个内置源，最多 32 个。
- 协议 job 失败退避 `1min × 2^(failures-1)`，上限 64 分钟；状态存 `protocol_jobs` bucket。
- **面板注意**：这个 trigger 端点后端是**同步**的，`client.go` 里走的是 `c.slow`（120 秒超时），
  走默认的 20 秒 `c.http` 必然 `context deadline exceeded`（真踩过）。

## BT 性能修复（`1.9.3-local` 第二版）

部署到 OrangePi Zero3（4 核 A53、969 MB 内存、单核 1.2 GHz）后实测「BT 下不动、CPU 长期 100%+、暂停了还在上传」，
定位到三处问题，都出在**回移 2.0 统计能力时沿用了上游的采样节奏**，在 ARM 小板上放大了。

### 1. `Pause()` 只停下载不停上传

```go
// internal/protocol/bt/fetcher.go
func (f *Fetcher) Pause() (err error) {
    f.torrent.DisallowDataDownload()
    f.torrent.DisallowDataUpload()   // 新增
    return
}
```

`Start()` 里对应补 `AllowDataUpload()` —— 否则暂停过的种子再继续，永远不再给别的 peer 传数据直到重启。

`pkg/download/downloader.go` 的 `doPause` 里还要清 `task.Uploading` 和 `task.Progress.UploadSpeed`：
`Uploading` 只在 `doCreate` 时按 `f.(fetcher.Uploader)` 赋过一次，是**能力标记不是实时状态**，
暂停后一直是 `true`；而速度 goroutine 的条件原来是 `Status != running && !Uploading` 才跳过，
于是暂停的种子每 350ms 还被采样一次。改成按状态白名单：

```go
switch task.Status {
case base.DownloadStatusRunning:
case base.DownloadStatusDone:
    if !task.Uploading { return }
default:
    return   // pause / error / wait 一律不采样
}
```

`doStart` 重新按 fetcher 能力推导 `Uploading`，继续时才会恢复做种。

实测：全部暂停后 30 秒上传增量 **0.00 MB**（修前 1.6–6.4 MB/s 持续在传）；恢复后 `uploading=true`。

### 2. `Stats()` 采样太贵（CPU 打满主因）

BT 的 `Stats()` 每次都要 `buildBTPieceMap`（遍历 `PieceStateRuns()` 全量 piece，700 MB 种子 1025 块）
加 `buildBTPeers`（`PeerConns()` 逐条 `Stats()` + `PeerPieces()` + 建 roaring bitmap）。
回移时把它挂在**速度 goroutine 的 350ms 节奏**上（2.0 上游也是这个节奏，但那是桌面级 CPU），
单任务实测多 +20–25% 单核，5 个任务直接吃满 1.3 核。

```go
// pkg/download/task_stats.go
const statsSampleInterval = 5 * time.Second      // 统计 5 秒一次
func (d *Downloader) captureTaskStatsThrottled(task *Task) error  // 记住 statsSampledAt
```

速度/上传速率仍然 350ms 更新（走 `Progress()`，那是廉价的），只有协议统计降到 5 秒一次。
`/tasks/{id}/stats` 这种按需端点仍是即时采样（`force` 语义不变）。

### 3. tracker 数量按种子截断

`trackerSubscribeUrls` 的 11 个源合并后实测 **381 条** tracker，`addTorrent` 全部 `AddTrackers` —— 
每个 tracker 一个 announce 循环，SIGQUIT 抓到 **210 个 `tracker/udp` reader goroutine + 41 个 Mutex 等待**。

```go
// internal/protocol/bt/trackers.go
const maxTrackersPerTorrent = 48
```

`addTorrent` 与 `applyTrackers`（订阅刷新后回灌）都截断到 48 条；顺序是**先种子自带 `extra.trackers`，再 `customTrackers`，最后订阅结果**，
保证用户显式指定的源不会被截掉。DHT 与 PEX 仍然开着，找 peer 不受影响。

实测（同一台机器、同一批种子）：

| | CPU（单核占比） | BT 下行 |
| --- | --- | --- |
| 修前 5 个种子全跑 | 126% | 3–4 MB/s |
| 修后 5 个种子全跑 | 21.7% | 3.7 MB/s |
| 修后全部暂停 | 7.7% | — |
| 修后单个热门种子 | 6.8% | 5.7 MB/s，264 MB / 60 秒下完 |

- 热门种子（Big Buck Bunny，276 MB）单独跑：t+15s 到 2.2 MB/s、t+60s **done**，`seeders` 39–44，`cpu 6.8%`。
- HTTP 不受影响：aliyun 的 `Packages.xz`（9.6 MB）8 秒内 `done`、9.17 MB/s。

### 诊断时排除的两项

- **CIFS `short write` 刷屏不是故障**。journald 里 `finished hashing piece ... correct=true failedPeers=map[] err="short write"`
  全部 `correct=true`，来自 anacrolix `storage/file-piece.go` 的 `limitWriter`：稀疏文件读到 `SEEK_DATA` 返回 `ENXIO` 时按 `io.ErrShortWrite` 处理，
  属于 `#3` 之后的良性告警。对照实验（1 MiB pwrite×4、`dd bs=4M` 84 MB/s、`bs=128K` 68 MB/s、128 MiB 预分配后 300 次随机 offset pwrite）
  **short=0**，写入链路没问题。
- **反复重启暂无定论**。采样到 `boot_id` 变化、`/proc/uptime` 归零，但温度 39–41 ℃、内存 969 MB 有富余、swap 未用、`pstore` 为空、
  没有持久化 journal（`/var/log/journal` 不存在，重启前的日志全丢）。`dmesg` 里只有 `sunxi-wdt ... timeout=16 sec, nowayout=0`，
  而 systemd 没配 `RuntimeWatchdogSec`（没有进程喂狗）。怀疑供电或 CIFS 卡死触发硬复位，
  这一版二进制部署后连续运行 40 分钟以上未再重启，先观察。

## 面板对应位置

本仓库的 `gopeed-web/`（MyGo wasm 面板）的设置弹窗 → **BT** 标签页，已内置这两个功能的开关和输入框：

- 「做种自动清理任务」+「目标分享率」+「无上传清理（分钟）」
- 「重启后自动续传」

面板的 `gConfig` 必须声明 `seedAutoRemove` / `resumeOnStart` / `pathMappings` 三个字段，因为 `PUT /api/v1/config`
是整份替换，漏声明就会把它们清空（这条曾经真实发生过一次，见上面合并说明）。
