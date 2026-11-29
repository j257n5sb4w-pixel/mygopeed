package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// panelKey 是面板访问密钥（base64(用户名:密码)）。Caddy 在 /api/* 上校验
// 请求头 X-Panel-Key，对不上就回 401；没设登录时这个变量是空串。
//
// 用自定义头而不是 HTTP Basic，是因为 Basic 的 401 会带上 WWW-Authenticate，
// 浏览器会弹自己的原生登录框，和我们的登录页打架。
var panelKey string

// errUnauthorized 表示面板要登录（Caddy 拦下的 401）。
var errUnauthorized = errors.New("unauthorized")

// ---------- gopeed REST 的同构类型 ----------

type gResult struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

type gRequest struct {
	URL string `json:"url"`
}

type gOptions struct {
	Path        string `json:"path,omitempty"`
	SelectFiles []int  `json:"selectFiles,omitempty"`
	// Size 是 HTTP 任务在 resolve 阶段已知的预估大小，卡片还没拿到 res 时
	// 靠它显示总量（对应 2.0 的 opts.size）。
	Size int64 `json:"size,omitempty"`
	// Rename 是本机补丁：任务完成后把落盘文件名改成它。
	Rename string `json:"rename,omitempty"`
	// Extra 是协议私有参数。HTTP 的校验和（checksum）走这里。
	Extra map[string]any `json:"extra,omitempty"`
}

// gChecksum 对应 http.OptsExtra.checksum：算法 md5/sha1/sha256 + 十六进制摘要。
type gChecksum struct {
	Algorithm string `json:"algorithm"`
	Expected  string `json:"expected"`
}

type gFileInfo struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type gResource struct {
	Name  string      `json:"name"`
	Size  int64       `json:"size"`
	Range bool        `json:"range"`
	Files []gFileInfo `json:"files"`
	Hash  string      `json:"hash"`
}

type gMeta struct {
	Req  *gRequest  `json:"req"`
	Res  *gResource `json:"res"`
	Opts *gOptions  `json:"opts"`
}

type gProgress struct {
	Used            int64  `json:"used"`
	Speed           int64  `json:"speed"`
	Downloaded      int64  `json:"downloaded"`
	UploadSpeed     int64  `json:"uploadSpeed"`
	Uploaded        int64  `json:"uploaded"`
	ExtractStatus   string `json:"extractStatus"`
	ExtractProgress int    `json:"extractProgress"`
}

type gTask struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Protocol  string     `json:"protocol"`
	Meta      *gMeta     `json:"meta"`
	Status    string     `json:"status"`
	Progress  *gProgress `json:"progress"`
	IsCreated bool       `json:"isCreated"`
	// CreatedAt / UpdatedAt / DoneAt 是 RFC3339 时间串，详情弹窗里显示时间用。
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
	DoneAt    string `json:"doneAt,omitempty"`
	// ParentID 非空表示这条任务属于某个任务组（扩展批量下载聚合出来的卡片）。
	ParentID string `json:"parentId,omitempty"`
}

// gFileRuntime 是轻量状态里每个选中文件的进度。
type gFileRuntime struct {
	Index      int   `json:"index"`
	Size       int64 `json:"size"`
	Downloaded int64 `json:"downloaded"`
}

// gTaskStatus 对应 GET /api/v1/tasks/{id}/status：只带轮询要用的字段，
// 比整份 Task 小得多，1.5 秒一轮也不会把任务对象反复序列化。
type gTaskStatus struct {
	Status          string         `json:"status"`
	Used            int64          `json:"used"`
	Speed           int64          `json:"speed"`
	Downloaded      int64          `json:"downloaded"`
	Total           int64          `json:"total"`
	UploadSpeed     int64          `json:"uploadSpeed"`
	Uploaded        int64          `json:"uploaded"`
	ExtractStatus   string         `json:"extractStatus,omitempty"`
	ExtractProgress int            `json:"extractProgress,omitempty"`
	Files           []gFileRuntime `json:"files"`
}

// gTaskGroup 对应 GET /api/v1/task-groups：一个任务组加它下面的任务 id。
type gTaskGroup struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Path      string   `json:"path"`
	CreatedAt string   `json:"createdAt"`
	TaskIDs   []string `json:"taskIds"`
}

// gConfig 对应 gopeed 的 base.DownloaderStoreConfig。
//
// 注意：PUT /api/v1/config 是**整份替换**（downloader.go:952 直接把入参赋给
// d.cfg.DownloaderStoreConfig 并落库），不是按键合并。漏传任何字段都会把它
// 归零，所以保存时必须带上完整结构。
type gConfig struct {
	DownloadDir                string         `json:"downloadDir"`
	MaxRunning                 int            `json:"maxRunning"`
	ProtocolConfig             map[string]any `json:"protocolConfig"`
	Extra                      map[string]any `json:"extra"`
	Proxy                      *gProxy        `json:"proxy"`
	Webhook                    *gWebhook      `json:"webhook"`
	Script                     *gScript       `json:"script"`
	AutoTorrent                *gAutoTorrent  `json:"autoTorrent"`
	Archive                    *gArchive      `json:"archive"`
	AutoDeleteMissingFileTasks bool           `json:"autoDeleteMissingFileTasks"`
	// 下面两个是本机补丁加的字段（不是官方 1.9.3 的）。这里必须声明，
	// 否则 PUT 整份配置时会把它们抹掉。
	SeedAutoRemove *gSeedAutoRemove `json:"seedAutoRemove"`
	ResumeOnStart  *bool            `json:"resumeOnStart"`
	// pathMappings 决定「调用方给的目录 → 本机真实目录」，面板不编辑它，
	// 但同样必须原样带回去，否则保存设置一次映射就没了。
	PathMappings []gPathMapping `json:"pathMappings"`
	// GithubMirror 是 2.0 的 GitHub 镜像配置，面板只用它算镜像候选，
	// 编辑入口暂不提供，但必须原样回传。
	GithubMirror *gGithubMirror `json:"githubMirror"`
}

// gGithubMirror 对应 internal/githubmirror.Config。
type gGithubMirror struct {
	Enabled bool                `json:"enabled"`
	Mirrors []gGithubMirrorItem `json:"mirrors"`
}

type gGithubMirrorItem struct {
	Type      string `json:"type"`
	URL       string `json:"url"`
	IsBuiltIn bool   `json:"isBuiltIn"`
	IsDeleted bool   `json:"isDeleted"`
}

// gPathMapping 是 gopeed 侧的前缀映射，例如 /media → /mnt/nas/media。
type gPathMapping struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// gSeedAutoRemove 是「做种自动清理」：BT 任务正常下载完成后，分享率达标、
// 或连续一段时间没有上传字节，就删掉任务记录（force=false，磁盘文件不动）。
type gSeedAutoRemove struct {
	Enable      bool    `json:"enable"`
	Ratio       float64 `json:"ratio"`
	IdleMinutes int     `json:"idleMinutes"`
}

type gProxy struct {
	Enable bool `json:"enable"`
	// Mode 决定代理的生效范围："off" / "all" / "partial"。
	// 老配置只写了 enable，读的时候按 enable 推。
	Mode string `json:"mode"`
	// Keywords 只在 partial 模式下用：HTTP 请求的网址里含任意一行关键字
	// （不区分大小写）就走代理，其余直连。BT 永远不走代理。
	Keywords []string `json:"keywords"`
	System   bool     `json:"system"`
	Scheme   string   `json:"scheme"`
	Host     string   `json:"host"`
	Usr      string   `json:"usr"`
	Pwd      string   `json:"pwd"`
}

type gWebhook struct {
	Enable bool     `json:"enable"`
	URLs   []string `json:"urls"`
}

type gScript struct {
	Enable bool     `json:"enable"`
	Paths  []string `json:"paths"`
}

type gAutoTorrent struct {
	Enable              bool `json:"enable"`
	DeleteAfterDownload bool `json:"deleteAfterDownload"`
}

type gArchive struct {
	AutoExtract        bool `json:"autoExtract"`
	DeleteAfterExtract bool `json:"deleteAfterExtract"`
	// Passwords 是加密压缩包的候选密码，按顺序从上往下试。
	Passwords []string `json:"passwords"`
}

// 各协议的配置（internal/protocol/{http,bt}/config.go）。
type gHTTPConf struct {
	UserAgent      string `json:"userAgent"`
	Connections    int    `json:"connections"`
	UseServerCtime bool   `json:"useServerCtime"`
}

type gBTConf struct {
	ListenPort int     `json:"listenPort"`
	SeedKeep   bool    `json:"seedKeep"`
	SeedRatio  float64 `json:"seedRatio"`
	SeedTime   int64   `json:"seedTime"`
	// 2.0：Tracker 改由后端订阅管理。Trackers 字段已从配置里移除，
	// 读旧配置时后端会自动把它迁到 CustomTrackers。
	TrackerSubscribeURLs []string `json:"trackerSubscribeUrls"`
	AutoUpdateTrackers   bool     `json:"autoUpdateTrackers"`
	CustomTrackers       []string `json:"customTrackers"`
	// DisableDHT / DisablePEX 需要重启下载器生效。
	DisableDHT bool `json:"disableDht"`
	DisablePEX bool `json:"disablePex"`
	// State 是后端维护的订阅状态，面板只读展示。
	State *gBTState `json:"state,omitempty"`
}

// gBTState 是 Tracker 订阅的运行时状态（后端写入，面板不提交）。
type gBTState struct {
	TrackerSubscriptionStatuses map[string]gTrackerSubStatus `json:"trackerSubscriptionStatuses"`
	TrackerSources              map[string][]string          `json:"trackerSources"`
	LastTrackerUpdateTime       string                       `json:"lastTrackerUpdateTime"`
}

type gTrackerSubStatus struct {
	Success       bool   `json:"success"`
	TrackerCount  int    `json:"trackerCount"`
	LastFetchTime string `json:"lastFetchTime"`
}

// gProtocolJob 对应 GET /api/v1/protocols/jobs 的一行。
type gProtocolJob struct {
	Protocol    string `json:"protocol"`
	Name        string `json:"name"`
	Every       int64  `json:"every"`
	Timeout     int64  `json:"timeout"`
	LastSuccess string `json:"lastSuccess"`
	Failures    int    `json:"failures"`
}

// gPeerStats 是 runtime.peers[] 的一行（2.0 新增的节点明细）。
type gPeerStats struct {
	Address       string
	Client        string
	DownloadSpeed int64
	UploadSpeed   int64
	PieceCount    int
	Completion    *float64
	Relevance     *float64
	Source        string
	Transport     string
}

// gPieceMap 是 snapshot.pieceMap（bitset-v1，base64 打包的位图）。
type gPieceMap struct {
	Encoding   string
	PieceCount int
	Completed  int
	Data       string
}

// proto 把 protocolConfig["name"] 解到 v；不存在或类型不符时返回 false。
func (c *gConfig) proto(name string, v any) bool {
	if c.ProtocolConfig == nil {
		return false
	}
	raw, ok := c.ProtocolConfig[name]
	if !ok || raw == nil {
		return false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return false
	}
	return json.Unmarshal(b, v) == nil
}

func (c *gConfig) httpConf() gHTTPConf {
	v := gHTTPConf{Connections: 16}
	c.proto("http", &v)
	if v.Connections <= 0 {
		v.Connections = 16
	}
	return v
}

func (c *gConfig) btConf() gBTConf {
	v := gBTConf{SeedRatio: 1, SeedTime: 7200}
	c.proto("bt", &v)
	return v
}

// setProto 写回一条协议配置，其余协议保持不变。
func (c *gConfig) setProto(name string, v any) {
	if c.ProtocolConfig == nil {
		c.ProtocolConfig = map[string]any{}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	var m map[string]any
	if json.Unmarshal(b, &m) == nil {
		c.ProtocolConfig[name] = m
	}
}

// ---------- 客户端 ----------

type client struct {
	base  string
	token string
	http  *http.Client
	slow  *http.Client
}

func newClient(base, token string) *client {
	return &client{
		base:  strings.TrimRight(base, "/"),
		token: token,
		http:  &http.Client{Timeout: 20 * time.Second},
		slow:  &http.Client{Timeout: 120 * time.Second},
	}
}

func (c *client) doWith(hc *http.Client, method, path string, body any) (json.RawMessage, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, rdr)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("X-Api-Token", c.token)
	}
	if panelKey != "" {
		req.Header.Set("X-Panel-Key", panelKey)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errUnauthorized
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var r gResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("HTTP %d：响应不是合法 JSON", resp.StatusCode)
	}
	if r.Code != 0 {
		return nil, fmt.Errorf("%s", r.Msg)
	}
	return r.Data, nil
}

func (c *client) do(method, path string, body any) (json.RawMessage, error) {
	return c.doWith(c.http, method, path, body)
}

func (c *client) info() (string, error) {
	raw, err := c.do("GET", "/api/v1/info", nil)
	if err != nil {
		return "", err
	}
	var m struct {
		OS      string `json:"os"`
		Arch    string `json:"arch"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/%s · v%s", m.OS, m.Arch, m.Version), nil
}

func (c *client) tasks() ([]gTask, error) {
	raw, err := c.do("GET", "/api/v1/tasks", nil)
	if err != nil {
		return nil, err
	}
	var ts []gTask
	return ts, json.Unmarshal(raw, &ts)
}

// task 取单条任务：列表接口不带的字段（createdAt、完整 files）这里能拿到。
func (c *client) task(id string) (*gTask, error) {
	raw, err := c.do("GET", "/api/v1/tasks/"+id, nil)
	if err != nil {
		return nil, err
	}
	var t gTask
	return &t, json.Unmarshal(raw, &t)
}

func (c *client) stats(id string) (map[string]any, error) {
	raw, err := c.do("GET", "/api/v1/tasks/"+id+"/stats", nil)
	if err != nil {
		return nil, err
	}
	var v map[string]any
	return v, json.Unmarshal(raw, &v)
}

// status 拉轻量运行状态，用于 1.5 秒一次的轮询。
func (c *client) status(id string) (*gTaskStatus, error) {
	raw, err := c.do("GET", "/api/v1/tasks/"+id+"/status", nil)
	if err != nil {
		return nil, err
	}
	var v gTaskStatus
	return &v, json.Unmarshal(raw, &v)
}

// groups 拉任务组，只有成员非空的组会返回。
func (c *client) groups() ([]gTaskGroup, error) {
	raw, err := c.do("GET", "/api/v1/task-groups", nil)
	if err != nil {
		return nil, err
	}
	var gs []gTaskGroup
	return gs, json.Unmarshal(raw, &gs)
}

// releaseResolve 显式释放一个 resolve 结果，避免 rid 一直占着 fetcher。
func (c *client) releaseResolve(rid string) error {
	if rid == "" {
		return nil
	}
	_, err := c.do("DELETE", "/api/v1/resolve/"+rid, nil)
	return err
}

// patch 修改任务的请求参数（改名仍然不生效，后端只更新 req/opts）。
func (c *client) patch(id string, req *gRequest, opts *gOptions) error {
	_, err := c.do("PATCH", "/api/v1/tasks/"+id, map[string]any{"req": req, "opts": opts})
	return err
}

// jobs 拉协议后台任务列表（目前只有 BT 的 update-trackers）。
func (c *client) jobs() ([]gProtocolJob, error) {
	raw, err := c.do("GET", "/api/v1/protocols/jobs", nil)
	if err != nil {
		return nil, err
	}
	var js []gProtocolJob
	return js, json.Unmarshal(raw, &js)
}

// triggerJob 让后端立刻跑一次协议任务，不等定时器。
//
// 后端是同步等任务跑完才返回的（拉十来个订阅源、每个最多 90 秒超时），
// 用默认 20 秒的客户端会稳定超时，所以这里走 slow 通道。
func (c *client) triggerJob(protocol, name string) error {
	_, err := c.doWith(c.slow, "POST", "/api/v1/protocols/"+protocol+"/jobs/"+name+"/trigger", nil)
	return err
}

// mirrorCandidates 取某个 GitHub 链接的镜像候选（官方 URL 永远排第一）。
func (c *client) mirrorCandidates(provider, url string) ([]string, error) {
	raw, err := c.do("POST", "/api/v1/mirrors/"+provider+"/candidates", map[string]any{"url": url})
	if err != nil {
		return nil, err
	}
	var r struct {
		URLs []string `json:"urls"`
	}
	return r.URLs, json.Unmarshal(raw, &r)
}

// createBatch 批量建任务；group 为 true 时后端会把它们聚成一个任务组，
// 返回结果也从 []string 变成 {taskIds, parentId}。
func (c *client) createBatch(reqs []*gRequest, opts *gOptions, group bool, groupName string) ([]string, string, error) {
	raw, err := c.do("POST", "/api/v1/tasks/batch", map[string]any{
		"reqs":      reqs,
		"opts":      opts,
		"group":     group,
		"groupName": groupName,
	})
	if err != nil {
		return nil, "", err
	}
	var r struct {
		TaskIDs  []string `json:"taskIds"`
		ParentID string   `json:"parentId"`
	}
	return r.TaskIDs, r.ParentID, json.Unmarshal(raw, &r)
}

func (c *client) create(req *gRequest, opts *gOptions) (string, error) {
	raw, err := c.do("POST", "/api/v1/tasks", map[string]any{"req": req, "opts": opts})
	if err != nil {
		return "", err
	}
	var m struct {
		ID string `json:"id"`
	}
	json.Unmarshal(raw, &m)
	return m.ID, nil
}

func (c *client) action(id, act string) error {
	_, err := c.do("PUT", "/api/v1/tasks/"+id+"/"+act, nil)
	if err != nil && strings.Contains(err.Error(), "task not found") {
		return nil // 已经是该状态，语义上无需操作
	}
	return err
}

func (c *client) del(id string, withFiles bool) error {
	q := ""
	if withFiles {
		q = "?force=true"
	}
	_, err := c.do("DELETE", "/api/v1/tasks/"+id+q, nil)
	return err
}

func (c *client) config() (*gConfig, error) {
	raw, err := c.do("GET", "/api/v1/config", nil)
	if err != nil {
		return nil, err
	}
	cfg := &gConfig{}
	return cfg, json.Unmarshal(raw, cfg)
}

// putConfig 整份提交配置（见 gConfig 注释：这是替换语义，不能只传改动项）。
func (c *client) putConfig(cfg *gConfig) error {
	_, err := c.do("PUT", "/api/v1/config", cfg)
	return err
}
