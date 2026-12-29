package serverstatus

// client.go 抓 Glances REST API（v4）并归一化为页面用的结构。
// 端口只监听本机/内网（127.0.0.1:61208 或防火墙白名单）；不带密码时直接请求，带 auth 时也可用 Basic Auth。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Overview 单台服务器的归一化快照（前端直接用）。
type Overview struct {
	Server    ServerInfo   `json:"server"`
	CPU       CPUInfo      `json:"cpu"`
	Mem       MemInfo      `json:"mem"`
	Load      LoadInfo     `json:"load"`
	FS        []FSInfo     `json:"fs"`
	Net       []NetInfo    `json:"net"`
	Traffic   *TrafficInfo `json:"traffic"` // vnstat；无数据/未装 → null
	SampledAt time.Time    `json:"sampledAt"`
	Error     string       `json:"error,omitempty"`
}

type ServerInfo struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Online   bool     `json:"online"`
	Hostname string   `json:"hostname,omitempty"`
	OS       string   `json:"os,omitempty"`
	Kernel   string   `json:"kernel,omitempty"`
	Uptime   string   `json:"uptime,omitempty"`
	CPUName  string   `json:"cpuName,omitempty"`
	Tags     []string `json:"tags,omitempty"`
}

type CPUInfo struct {
	Total  float64 `json:"total"`
	User   float64 `json:"user"`
	System float64 `json:"system"`
	IOWait float64 `json:"iowait"`
	Idle   float64 `json:"idle"`
	Cores  int     `json:"cores"`
}

type MemInfo struct {
	Total     uint64  `json:"total"`
	Used      uint64  `json:"used"`
	Available uint64  `json:"available"`
	Free      uint64  `json:"free"`
	Cached    uint64  `json:"cached"`
	Percent   float64 `json:"percent"`
}

type LoadInfo struct {
	Min1  float64 `json:"min1"`
	Min5  float64 `json:"min5"`
	Min15 float64 `json:"min15"`
}

type FSInfo struct {
	Mount   string  `json:"mount"`
	Device  string  `json:"device"`
	FSType  string  `json:"fsType"`
	Size    uint64  `json:"size"`
	Used    uint64  `json:"used"`
	Free    uint64  `json:"free"`
	Percent float64 `json:"percent"`
}

type NetInfo struct {
	Iface   string  `json:"iface"`
	RxRate  float64 `json:"rxRate"`
	TxRate  float64 `json:"txRate"`
	RxTotal uint64  `json:"rxTotal"`
	TxTotal uint64  `json:"txTotal"`
}

// TrafficInfo vnstat 今日/本月流量（字节）。
type TrafficInfo struct {
	Source   string `json:"source"`
	Iface    string `json:"iface"`
	DayRx    uint64 `json:"dayRx"`
	DayTx    uint64 `json:"dayTx"`
	MonthRx  uint64 `json:"monthRx"`
	MonthTx  uint64 `json:"monthTx"`
	HasDay   bool   `json:"hasDay"`
	HasMonth bool   `json:"hasMonth"`
}

// Client 抓一台服务器的 Glances。
type Client struct {
	HTTP *http.Client
	// VnstatRunner 本机/远程 vnstat --json 执行；nil 时用本地 exec。
	VnstatRunner func(ctx context.Context) ([]byte, error)
}

func NewClient() *Client {
	return &Client{HTTP: &http.Client{Timeout: 3 * time.Second}}
}

func (c *Client) getJSON(ctx context.Context, srv Server, path string, out interface{}) error {
	url := strings.TrimRight(srv.Glances, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	// 只有显式配了用户名才加 Basic Auth（大多数本机/内网部署不需要）
	if srv.Auth.Username != "" {
		pw, perr := srv.Password()
		if perr != nil {
			return perr
		}
		if pw != "" {
			req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(srv.Auth.Username+":"+pw)))
		}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("glances %s HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

// Fetch 并发抓一台服务器的全部指标并归一化。任一关键端点失败 → Online=false + Error。
func (c *Client) Fetch(ctx context.Context, srv Server) Overview {
	ov := Overview{SampledAt: time.Now(), Server: ServerInfo{ID: srv.ID, Name: srv.Name, Tags: srv.Tags}}

	var (
		cpuRaw  map[string]interface{}
		memRaw  map[string]interface{}
		loadRaw map[string]interface{}
		fsRaw   []map[string]interface{}
		netRaw  []map[string]interface{}
		sysRaw  map[string]interface{}
		upRaw   string
		qlRaw   map[string]interface{}
	)
	type job struct {
		path string
		out  interface{}
		err  *error
	}
	prefix := c.apiPrefix(ctx, srv)
	// fs/network/uptime: Glances 5 wraps list plugins in {"data":[...]} and returns
	// uptime as {"seconds":N}; Glances 4 returns a bare array / a plain string.
	var fsMsg, netMsg, upMsg json.RawMessage
	jobs := []job{
		{prefix + "/cpu", &cpuRaw, nil},
		{prefix + "/mem", &memRaw, nil},
		{prefix + "/load", &loadRaw, nil},
		{prefix + "/fs", &fsMsg, nil},
		{prefix + "/network", &netMsg, nil},
		{prefix + "/system", &sysRaw, nil},
		{prefix + "/uptime", &upMsg, nil},
		{prefix + "/quicklook", &qlRaw, nil},
	}
	errs := make([]error, len(jobs))
	done := make(chan int, len(jobs))
	for i := range jobs {
		go func(i int) {
			errs[i] = c.getJSON(ctx, srv, jobs[i].path, jobs[i].out)
			done <- i
		}(i)
	}
	for range jobs {
		<-done
	}
	fsRaw = decodeListPlugin(fsMsg)
	netRaw = decodeListPlugin(netMsg)
	upRaw = decodeUptime(upMsg)
	// 关键：cpu/mem 至少一个成功才算在线
	keyErr := errs[0]
	if keyErr == nil {
		keyErr = errs[1]
	}
	if keyErr != nil {
		ov.Error = keyErr.Error()
		return ov
	}
	ov.Server.Online = true
	ov.CPU = CPUInfo{Total: fnum(cpuRaw["total"]), User: fnum(cpuRaw["user"]), System: fnum(cpuRaw["system"]), IOWait: fnum(cpuRaw["iowait"]), Idle: fnum(cpuRaw["idle"]), Cores: int(fnum(cpuRaw["cpucore"]))}
	ov.Mem = MemInfo{Total: u64(memRaw["total"]), Used: u64(memRaw["used"]), Available: u64(memRaw["available"]), Free: u64(memRaw["free"]), Cached: u64(memRaw["cached"]), Percent: fnum(memRaw["percent"])}
	ov.Load = LoadInfo{Min1: fnum(loadRaw["min1"]), Min5: fnum(loadRaw["min5"]), Min15: fnum(loadRaw["min15"])}
	for _, f := range fsRaw {
		mp := str(f["mnt_point"])
		// 只保留真实磁盘挂载（跳过 snap/loop/tmpfs/overlay 等）
		if strings.HasPrefix(mp, "/snap") || strings.HasPrefix(mp, "/run") || strings.HasPrefix(mp, "/sys") || strings.HasPrefix(mp, "/dev") || mp == "/boot/efi" || mp == "/proc" {
			continue
		}
		fsize := u64(f["size"])
		if fsize < 64<<20 { // <64MB 的挂载忽略
			continue
		}
		ov.FS = append(ov.FS, FSInfo{Mount: mp, Device: str(f["device_name"]), FSType: str(f["fs_type"]), Size: fsize, Used: u64(f["used"]), Free: u64(f["free"]), Percent: fnum(f["percent"])})
	}
	for _, n := range netRaw {
		name := str(n["interface_name"])
		if name == "lo" || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "virbr") {
			continue
		}
		rxRate := firstNum(n, "bytes_recv_rate_per_sec", "bytes_recv")
		txRate := firstNum(n, "bytes_sent_rate_per_sec", "bytes_sent")
		rxTotal := firstU64(n, "bytes_recv_gauge", "bytes_recv_cumul")
		txTotal := firstU64(n, "bytes_sent_gauge", "bytes_sent_cumul")
		ov.Net = append(ov.Net, NetInfo{Iface: name, RxRate: rxRate, TxRate: txRate, RxTotal: rxTotal, TxTotal: txTotal})
	}
	ov.Server.Hostname = str(sysRaw["hostname"])
	ov.Server.OS = str(sysRaw["hr_name"])
	if ov.Server.OS == "" {
		ov.Server.OS = str(sysRaw["linux_distro"]) + " / " + str(sysRaw["os_name"]) + " " + str(sysRaw["os_version"])
	}
	ov.Server.Kernel = str(sysRaw["os_version"])
	ov.Server.Uptime = upRaw
	ov.Server.CPUName = str(qlRaw["cpu_name"])
	// vnstat（本机 local）
	if strings.EqualFold(srv.Vnstat, "local") {
		ov.Traffic = c.fetchVnstat(ctx, srv)
	}
	return ov
}

// fetchVnstat 解析 `vnstat --json` 今日/本月流量（eth0 等真实网卡）。
func (c *Client) fetchVnstat(ctx context.Context, srv Server) *TrafficInfo {
	if c.VnstatRunner == nil {
		return nil
	}
	raw, err := c.VnstatRunner(ctx)
	if err != nil {
		return &TrafficInfo{Source: "vnstat"}
	}
	var js struct {
		Interfaces []struct {
			Name    string `json:"name"`
			Traffic struct {
				Month []struct {
					Date struct{ Year, Month int } `json:"date"`
					Rx   uint64                    `json:"rx"`
					Tx   uint64                    `json:"tx"`
				} `json:"month"`
				Day []struct {
					Date struct{ Year, Month, Day int } `json:"date"`
					Rx   uint64                         `json:"rx"`
					Tx   uint64                         `json:"tx"`
				} `json:"day"`
			} `json:"traffic"`
		} `json:"interfaces"`
	}
	if err := json.Unmarshal(raw, &js); err != nil {
		return &TrafficInfo{Source: "vnstat"}
	}
	now := time.Now()
	// 选网卡：优先 eth0，其次第一个有数据/非 docker/veth 的
	best := -1
	for i, it := range js.Interfaces {
		if it.Name == "eth0" || it.Name == "enp0s3" || it.Name == "ens3" {
			best = i
			break
		}
	}
	if best < 0 {
		for i, it := range js.Interfaces {
			if it.Name == "lo" || strings.HasPrefix(it.Name, "docker") || strings.HasPrefix(it.Name, "veth") || strings.HasPrefix(it.Name, "br-") {
				continue
			}
			best = i
			break
		}
	}
	if best < 0 {
		return &TrafficInfo{Source: "vnstat"}
	}
	it := js.Interfaces[best]
	ti := &TrafficInfo{Source: "vnstat", Iface: it.Name}
	for _, m := range it.Traffic.Month {
		if m.Date.Year == now.Year() && int(m.Date.Month) == int(now.Month()) {
			ti.MonthRx, ti.MonthTx, ti.HasMonth = m.Rx, m.Tx, true
			break
		}
	}
	for _, d := range it.Traffic.Day {
		if d.Date.Year == now.Year() && int(d.Date.Month) == int(now.Month()) && d.Date.Day == now.Day() {
			ti.DayRx, ti.DayTx, ti.HasDay = d.Rx, d.Tx, true
			break
		}
	}
	return ti
}

func fnum(v interface{}) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}

func u64(v interface{}) uint64 {
	switch x := v.(type) {
	case float64:
		if x < 0 {
			return 0
		}
		return uint64(x)
	case int64:
		if x < 0 {
			return 0
		}
		return uint64(x)
	case uint64:
		return x
	}
	return 0
}

func str(v interface{}) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// apiPrefix probes the Glances REST API version: Glances 5 serves /api/5/*,
// Glances 4 serves /api/4/*. Falls back to /api/4 when neither probe answers
// (the real requests will then report the connection error).
func (c *Client) apiPrefix(ctx context.Context, srv Server) string {
	var probe map[string]interface{}
	if err := c.getJSON(ctx, srv, "/api/5/quicklook", &probe); err == nil {
		return "/api/5"
	}
	return "/api/4"
}

// decodeListPlugin unwraps a Glances list-plugin payload: Glances 5 returns
// {"data":[...]}, Glances 4 a bare array.
func decodeListPlugin(raw json.RawMessage) []map[string]interface{} {
	if len(raw) == 0 {
		return nil
	}
	var wrapped struct {
		Data []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Data != nil {
		return wrapped.Data
	}
	var arr []map[string]interface{}
	if err := json.Unmarshal(raw, &arr); err == nil {
		return arr
	}
	return nil
}

// decodeUptime normalizes uptime: Glances 5 returns {"seconds":N}; Glances 4 a
// plain string.
func decodeUptime(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj struct {
		Seconds float64 `json:"seconds"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && obj.Seconds > 0 {
		secs := int64(obj.Seconds)
		d := secs / 86400
		h := (secs % 86400) / 3600
		m := (secs % 3600) / 60
		if d > 0 {
			return fmt.Sprintf("%dd %dh %dm", d, h, m)
		}
		return fmt.Sprintf("%dh %dm", h, m)
	}
	var str1 string
	if err := json.Unmarshal(raw, &str1); err == nil {
		return str1
	}
	return ""
}

func firstNum(m map[string]interface{}, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return fnum(v)
		}
	}
	return 0
}

func firstU64(m map[string]interface{}, keys ...string) uint64 {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return u64(v)
		}
	}
	return 0
}
