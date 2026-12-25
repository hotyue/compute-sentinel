//go:build windows

// compute-sentinel 桌面小组件：在桌面壁纸层（置顶于桌面图标、置于所有窗口之下）
// 显示某台算力机的运行状况。无边框半透明卡片，可拖动（位置记忆），
// 右键或点 ▾ 弹出菜单切换算力机。凭据用账号密码（DPAPI 加密存本地）。
//
// 数据来源：服务端现有 API（登录 → /api/v1/servers → query_range），服务端零改动。
// 构建：go build -o wallpaper-widget.exe ./cmd/widget
package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// ---------------------------------------------------------------------------
// Win32 绑定
// ---------------------------------------------------------------------------

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	ole32    = syscall.NewLazyDLL("ole32.dll")
	crypt32  = syscall.NewLazyDLL("crypt32.dll")
)

var (
	procCreateWindowExW        = user32.NewProc("CreateWindowExW")
	procRegisterClassExW       = user32.NewProc("RegisterClassExW")
	procDefWindowProcW         = user32.NewProc("DefWindowProcW")
	procShowWindow             = user32.NewProc("ShowWindow")
	procUpdateWindow           = user32.NewProc("UpdateWindow")
	procDestroyWindow          = user32.NewProc("DestroyWindow")
	procPostQuitMessage        = user32.NewProc("PostQuitMessage")
	procGetMessageW            = user32.NewProc("GetMessageW")
	procTranslateMessage       = user32.NewProc("TranslateMessage")
	procDispatchMessageW       = user32.NewProc("DispatchMessageW")
	procBeginPaint             = user32.NewProc("BeginPaint")
	procEndPaint               = user32.NewProc("EndPaint")
	procSetTimer               = user32.NewProc("SetTimer")
	procKillTimer              = user32.NewProc("KillTimer")
	procInvalidateRect         = user32.NewProc("InvalidateRect")
	procSetCapture             = user32.NewProc("SetCapture")
	procReleaseCapture         = user32.NewProc("ReleaseCapture")
	procGetCursorPos           = user32.NewProc("GetCursorPos")
	procSetWindowPos           = user32.NewProc("SetWindowPos")
	procSetWindowRgn           = user32.NewProc("SetWindowRgn")
	procCreateRoundRectRgn     = gdi32.NewProc("CreateRoundRectRgn")
	procCreateEllipticRgn      = gdi32.NewProc("CreateEllipticRgn")
	procFillRgn                = gdi32.NewProc("FillRgn")
	procSetLayeredWindowAttrib = user32.NewProc("SetLayeredWindowAttributes")
	procGetClientRect          = user32.NewProc("GetClientRect")
	procGetWindowRect          = user32.NewProc("GetWindowRect")
	procMoveWindow             = user32.NewProc("MoveWindow")
	procSystemParametersInfoW  = user32.NewProc("SystemParametersInfoW")
	procGetDpiForWindow        = user32.NewProc("GetDpiForWindow")
	procSetProcessDpiAware     = user32.NewProc("SetProcessDpiAwarenessContext")
	procCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	procAppendMenuW            = user32.NewProc("AppendMenuW")
	procTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	procDestroyMenu            = user32.NewProc("DestroyMenu")
	procPostMessageW           = user32.NewProc("PostMessageW")
	procCreateMutexW           = kernel32.NewProc("CreateMutexW")
	procGetLastError           = kernel32.NewProc("GetLastError")
	procGetWindowTextW         = user32.NewProc("GetWindowTextW")
	procGetDlgItem             = user32.NewProc("GetDlgItem")
	procLoadCursorW            = user32.NewProc("LoadCursorW")
	procMessageBoxW            = user32.NewProc("MessageBoxW")
	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procCreateFontW            = gdi32.NewProc("CreateFontW")
	procSetTextColor           = gdi32.NewProc("SetTextColor")
	procSetBkMode              = gdi32.NewProc("SetBkMode")
	procFillRect               = user32.NewProc("FillRect")
	procDrawTextW              = user32.NewProc("DrawTextW")
	procCreateSolidBrush       = gdi32.NewProc("CreateSolidBrush")
	procPolyline               = gdi32.NewProc("Polyline")
	procCreatePen              = gdi32.NewProc("CreatePen")
	procCoTaskMemFree          = ole32.NewProc("CoTaskMemFree")
	procCryptProtectData       = crypt32.NewProc("CryptProtectData")
	procCryptUnprotectData     = crypt32.NewProc("CryptUnprotectData")
)

const (
	wsChild       = 0x40000000
	wsPopup       = 0x80000000
	wsVisible     = 0x10000000
	wsBorder      = 0x00800000
	esAutohscroll = 0x0004
	esPassword    = 0x0020
	wsExToolwindow = 0x00000080
	wsExLayered    = 0x00080000

	swShowNormal = 1

	wmCreate        = 1
	wmDestroy       = 2
	wmPaint         = 15
	wmClose         = 0x0010
	wmCommand       = 0x0111
	wmTimer         = 0x0113
	wmDisplaychange = 0x007E
	wmLButtonDown   = 0x0201
	wmLButtonUp     = 0x0202
	wmMouseMove     = 0x0200
	wmRButtonUp     = 0x0205
	wmApp           = 0x8000

	hwndBottom    = 1
	hwndTop       = 0
	swpNoActivate = 0x0010
	swpNosize     = 0x0001
	swpNomove     = 0x0002

	tpmReturrnCmd = 0x0001
	tpmRightButton = 0x0002
	tpmNonotify    = 0x0020
	mfString       = 0x0000
	mfSeparator    = 0x0800

	spiGetworkarea = 0x0030

	lwaAlpha = 0x02

	psSolid = 0

	dtSingleline   = 0x01
	dtLeft         = 0x00
	dtRight        = 0x02
	dtVcenter      = 0x04
	dtNoprefix     = 0x10
	dtEndEllipsis  = 0x0008

	errorAlreadyExists = 183

	wmAppShowLogin = wmApp + 2
	// 登录请求完成（goroutine → UI 线程）。wParam: 0=成功 1=失败
	wmLoginDone = wmApp + 3
)

type point struct{ X, Y int32 }
type rect struct{ L, T, R, B int32 }
type msg struct {
	Hwnd    syscall.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type wndclassexw struct {
	CbSize      uint32
	Style       uint32
	LpfnWndProc uintptr
	CbClsExtra  int32
	CbWndExtra  int32
	Instance    syscall.Handle
	Icon        syscall.Handle
	Cursor      syscall.Handle
	Background  syscall.Handle
	MenuName    *uint16
	ClassName   *uint16
	IconSm      syscall.Handle
}

// paintstruct 对齐真实 PAINTSTRUCT：hdc 是第一个字段（偏移 0）。
// 总尺寸保持 ≥ 真实结构（68 字节），防止 BeginPaint 越界写栈。
type paintstruct struct {
	Hdc syscall.Handle // 偏移 0：真实 PAINTSTRUCT.hdc
	_   [64]byte       // 补到 72 字节（≥ 真实 68）
}

// ---------------------------------------------------------------------------
// 配置（DPAPI 加密密码）
// ---------------------------------------------------------------------------

type Config struct {
	ServerURL     string `json:"server_url"`
	Username      string `json:"username"`
	PasswordDPAPI string `json:"password_dpapi"`
	X             int    `json:"x"`
	Y             int    `json:"y"`
	Server        string `json:"server"` // 上次选中的算力机
}

func configPath() string {
	appdata, _ := syscall.Getenv("APPDATA")
	if appdata == "" {
		appdata = "."
	}
	return filepath.Join(appdata, "ComputeSentinelWidget", "config.json")
}

func loadConfig() Config {
	var cfg Config
	b, err := os.ReadFile(configPath())
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(b, &cfg)
	return cfg
}

func saveConfig(cfg Config) {
	p := configPath()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	b, _ := json.MarshalIndent(cfg, "", "  ")
	_ = os.WriteFile(p, b, 0o600)
}

type dataobj struct {
	CbData uint32
	Data   *byte
}

func dpapiProtect(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	b := []byte(plain)
	in := dataobj{CbData: uint32(len(b)), Data: &b[0]}
	var out dataobj
	r1, _, _ := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&out)),
	)
	if r1 == 0 {
		return "", fmt.Errorf("CryptProtectData failed")
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(out.Data)))
	enc := make([]byte, out.CbData)
	copy(enc, unsafe.Slice(out.Data, out.CbData))
	return base64.StdEncoding.EncodeToString(enc), nil
}

func dpapiUnprotect(encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	b, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	in := dataobj{CbData: uint32(len(b)), Data: &b[0]}
	var out dataobj
	r1, _, _ := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&out)),
	)
	if r1 == 0 {
		return "", fmt.Errorf("CryptUnprotectData failed")
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(out.Data)))
	plain := make([]byte, out.CbData)
	copy(plain, unsafe.Slice(out.Data, out.CbData))
	return string(plain), nil
}

// ---------------------------------------------------------------------------
// 数据快照
// ---------------------------------------------------------------------------

type Snap struct {
	Server   string
	Online   bool
	LastTS   int64 // unix 秒
	GPUUtil  float64
	HasGPU   bool
	GPUTemp  float64
	HasTemp  bool
	GPUMemU  float64
	GPUMemT  float64
	CPUUtil  float64
	HasCPU   bool
	MemUsed  float64
	MemTotal float64
	Spark    []float64 // GPU util 最近 1 小时
	FetchedAt time.Time
	Err      string
}

var (
	snapMu    sync.Mutex
	snap      Snap
	servers   []string
	curServer string
)

func setSnap(s Snap) {
	snapMu.Lock()
	snap = s
	snapMu.Unlock()
}

func getSnap() Snap {
	snapMu.Lock()
	s := snap
	snapMu.Unlock()
	return s
}

// ---------------------------------------------------------------------------
// 服务端 API 客户端
// ---------------------------------------------------------------------------

type apiClient struct {
	base string
	user string
	pass string
	hc   *http.Client
}

func newAPIClient(base, user, pass string) *apiClient {
	jar, _ := cookiejar.New(nil)
	return &apiClient{
		base: strings.TrimRight(base, "/"),
		user: user, pass: pass,
		hc: &http.Client{Jar: jar, Timeout: 8 * time.Second},
	}
}

func (c *apiClient) login() error {
	body := fmt.Sprintf(`{"username":%q,"password":%q}`, c.user, c.pass)
	resp, err := c.hc.Post(c.base+"/api/v1/auth/login", "application/json", strings.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 {
		return fmt.Errorf("账号或密码错误")
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("登录失败 HTTP %d", resp.StatusCode)
	}
	return nil
}

func (c *apiClient) get(url string, out any) error {
	resp, err := c.hc.Get(c.base + url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 {
		return fmt.Errorf("会话过期")
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type qrResp struct {
	Data struct {
		Result []struct {
			Values [][]any `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

// lastOf 取一个指标所有序列的最后值聚合：util 取均值，mem 取和，temp 取最大。
func lastOf(qr qrResp, agg string) (float64, bool, []float64) {
	var vals []float64
	var spark []float64
	for _, s := range qr.Data.Result {
		var last float64
		var has bool
		for _, v := range s.Values {
			if len(v) < 2 {
				continue
			}
			f, ok := v[1].(string)
			if !ok {
				continue
			}
			n, err := strconv.ParseFloat(f, 64)
			if err != nil {
				continue
			}
			last = n
			has = true
			if len(qr.Data.Result) == 1 {
				spark = append(spark, n)
			}
		}
		if has {
			vals = append(vals, last)
		}
	}
	if len(vals) == 0 {
		return 0, false, spark
	}
	switch agg {
	case "sum":
		t := 0.0
		for _, v := range vals {
			t += v
		}
		return t, true, spark
	case "max":
		m := vals[0]
		for _, v := range vals {
			if v > m {
				m = v
			}
		}
		return m, true, spark
	default: // avg
		t := 0.0
		for _, v := range vals {
			t += v
		}
		return t / float64(len(vals)), true, spark
	}
}

func (c *apiClient) fetchSnap(server string) Snap {
	now := time.Now()
	start := now.Add(-time.Hour).Unix()
	end := now.Unix()
	type job struct{ metric, agg string }
	jobs := []job{
		{"cs_gpu_util_pct", "avg"},
		{"cs_gpu_temp_c", "max"},
		{"cs_gpu_mem_used_bytes", "sum"},
		{"cs_gpu_mem_total_bytes", "sum"},
		{"cs_cpu_util_pct", "avg"},
		{"cs_mem_used_bytes", "sum"},
		{"cs_mem_total_bytes", "sum"},
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	got := map[string]qrResp{}
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			url := fmt.Sprintf("/api/v1/servers/%s/query_range?metric=%s&start=%d&end=%d&step=60s",
				server, j.metric, start, end)
			var qr qrResp
			if err := c.get(url, &qr); err == nil {
				mu.Lock()
				got[j.metric] = qr
				mu.Unlock()
			}
		}(j)
	}
	wg.Wait()

	s := Snap{Server: server, FetchedAt: now}
	if v, ok, sp := lastOf(got["cs_gpu_util_pct"], "avg"); ok {
		s.HasGPU = true
		s.GPUUtil = v
		s.Spark = sp
	}
	if v, ok, _ := lastOf(got["cs_gpu_temp_c"], "max"); ok {
		s.HasTemp = true
		s.GPUTemp = v
	}
	s.GPUMemU, _, _ = lastOf(got["cs_gpu_mem_used_bytes"], "sum")
	s.GPUMemT, _, _ = lastOf(got["cs_gpu_mem_total_bytes"], "sum")
	if v, ok, _ := lastOf(got["cs_cpu_util_pct"], "avg"); ok {
		s.HasCPU = true
		s.CPUUtil = v
	}
	s.MemUsed, _, _ = lastOf(got["cs_mem_used_bytes"], "sum")
	s.MemTotal, _, _ = lastOf(got["cs_mem_total_bytes"], "sum")

	// 最后上报时间：取所有指标里最新的数据点
	latest := int64(0)
	for _, qr := range got {
		for _, sr := range qr.Data.Result {
			for _, v := range sr.Values {
				if len(v) > 0 {
					if f, ok := v[0].(float64); ok && int64(f) > latest {
						latest = int64(f)
					}
				}
			}
		}
	}
	s.LastTS = latest
	s.Online = latest > 0 && now.Unix()-latest < 120
	return s
}

// ---------------------------------------------------------------------------
// 主窗口
// ---------------------------------------------------------------------------

const (
	cardW = 300 // 逻辑像素（96dpi）
	cardH = 178
)

var (
	mainHwnd     syscall.Handle
	mainWndProcCB uintptr
	dpiScale     = 1.0
	fontBig      uintptr // GPU 大数字
	fontMid      uintptr
	fontSmall    uintptr
	dragging     bool
	dragOffX     int32
	dragOffY     int32
	cfg          Config
	loginOpen    bool
	mutexHandl   uintptr

	// dataLoop 世代控制：每次重新登录递增，旧循环检测到世代变化即退出，
	// 避免多个 dataLoop goroutine 并存竞争。
	dataGen    int64
	dataGenMu  sync.Mutex
)

func nextDataGen() int64 {
	dataGenMu.Lock()
	dataGen++
	g := dataGen
	dataGenMu.Unlock()
	return g
}

func currentDataGen() int64 {
	dataGenMu.Lock()
	g := dataGen
	dataGenMu.Unlock()
	return g
}

func sz(v int) int { return int(float64(v) * dpiScale) }

const classMain = "CSWidgetMain"
const classLogin = "CSWidgetLogin"

func mainWndProc(hwnd syscall.Handle, m uint32, w, l uintptr) uintptr {
	switch m {
	case wmCreate:
		dpi := uint32(96)
		if r, _, _ := procGetDpiForWindow.Call(uintptr(hwnd)); r != 0 {
			dpi = uint32(r)
		}
		dpiScale = float64(dpi) / 96.0
		createFonts()
		// 圆角
		rgn, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(sz(cardW)), uintptr(sz(cardH)),
			uintptr(sz(14)), uintptr(sz(14)))
		procSetWindowRgn.Call(uintptr(hwnd), rgn, 1)
		// 半透明
		procSetLayeredWindowAttrib.Call(uintptr(hwnd), 0, 235, lwaAlpha)
		// 壁纸层：置于所有窗口之下
		assertBottom(hwnd)
		procSetTimer.Call(uintptr(hwnd), 1, 10000, 0)
		return 0

	case wmTimer:
		assertBottom(hwnd)
		procInvalidateRect.Call(uintptr(hwnd), 0, 1)
		return 0

	case wmPaint:
		doPaint(hwnd)
		return 0

	case wmLButtonDown:
		// ▾ 按钮区域 → 菜单；其余 → 拖动
		x := int(int16(uint16(l & 0xffff)))
		y := int(int16(uint16(l >> 16)))
		if x >= sz(cardW-26) && y <= sz(34) {
			showMenu(hwnd)
			return 0
		}
		dragging = true
		var cp point
		procGetCursorPos.Call(uintptr(unsafe.Pointer(&cp)))
		var wr rect
		procGetWindowRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&wr)))
		dragOffX = cp.X - wr.L
		dragOffY = cp.Y - wr.T
		procSetCapture.Call(uintptr(hwnd))
		return 0

	case wmMouseMove:
		if dragging {
			var cp point
			procGetCursorPos.Call(uintptr(unsafe.Pointer(&cp)))
			procMoveWindow.Call(uintptr(hwnd), uintptr(cp.X-dragOffX), uintptr(cp.Y-dragOffY),
				uintptr(sz(cardW)), uintptr(sz(cardH)), 1)
		}
		return 0

	case wmLButtonUp:
		if dragging {
			dragging = false
			procReleaseCapture.Call(uintptr(hwnd))
			savePos(hwnd)
		}
		return 0

	case wmRButtonUp:
		showMenu(hwnd)
		return 0

	case wmDisplaychange:
		clampToWorkArea(hwnd)
		procInvalidateRect.Call(uintptr(hwnd), 0, 1)
		return 0

	case wmClose:
		savePos(hwnd)
		procDestroyWindow.Call(uintptr(hwnd))
		return 0

	case wmDestroy:
		procKillTimer.Call(uintptr(hwnd), 1)
		// 退出时若登录框还开着，显式销毁，避免残留
		if loginOpen && loginHwnd != 0 {
			procDestroyWindow.Call(uintptr(loginHwnd))
			loginOpen = false
			loginHwnd = 0
		}
		procPostQuitMessage.Call(0)
		return 0

	case wmAppShowLogin:
		// 重新登录：递增世代让旧 dataLoop 退出，并清除已存凭据，
		// 登录框不再预填旧用户名，避免"看起来已登录"的假象。
		nextDataGen()
		cfg.Username = ""
		cfg.PasswordDPAPI = ""
		saveConfig(cfg)
		showLoginDialog()
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(m), w, l)
	return r
}

func assertBottom(hwnd syscall.Handle) {
	procSetWindowPos.Call(uintptr(hwnd), hwndBottom, 0, 0, 0, 0,
		swpNomove|swpNosize|swpNoActivate)
}

func savePos(hwnd syscall.Handle) {
	var wr rect
	procGetWindowRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&wr)))
	cfg.X, cfg.Y = int(wr.L), int(wr.T)
	saveConfig(cfg)
}

func clampToWorkArea(hwnd syscall.Handle) {
	var wa rect
	procSystemParametersInfoW.Call(spiGetworkarea, 0, uintptr(unsafe.Pointer(&wa)), 0)
	var wr rect
	procGetWindowRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&wr)))
	w, h := sz(cardW), sz(cardH)
	x, y := int(wr.L), int(wr.T)
	if x+w > int(wa.R) {
		x = int(wa.R) - w
	}
	if y+h > int(wa.B) {
		y = int(wa.B) - h
	}
	if x < int(wa.L) {
		x = int(wa.L)
	}
	if y < int(wa.T) {
		y = int(wa.T)
	}
	procMoveWindow.Call(uintptr(hwnd), uintptr(x), uintptr(y), uintptr(w), uintptr(h), 1)
}

func createFonts() {
	face, _ := syscall.UTF16PtrFromString("Microsoft YaHei UI")
	mk := func(px int) uintptr {
		h, _, _ := procCreateFontW.Call(
			uintptr(int32(-int(float64(px)*dpiScale))), 0, 0, 0, 400,
			0, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(face)))
		return h
	}
	fontBig = mk(26)
	fontMid = mk(13)
	fontSmall = mk(11)
}

// ---------------------------------------------------------------------------
// 绘制
// ---------------------------------------------------------------------------

var (
	colBg    = rgb(0x23, 0x28, 0x38)
	colFg    = rgb(0xE8, 0xEA, 0xF0)
	colMuted = rgb(0x9A, 0xA3, 0xB8)
	colAcc   = rgb(0x6E, 0xA8, 0xFF)
	colGood  = rgb(0x3E, 0xD5, 0x98)
	colBad   = rgb(0xFF, 0x6B, 0x6B)
)

func rgb(r, g, b int) uintptr { return uintptr(r) | uintptr(g)<<8 | uintptr(b)<<16 }

func doPaint(hwnd syscall.Handle) {
	var ps paintstruct
	hdc, _, _ := procBeginPaint.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))

	var cr rect
	procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&cr)))
	w, h := int(cr.R-cr.L), int(cr.B-cr.T)

	// 双缓冲
	memDC, _, _ := procCreateCompatibleDC.Call(hdc)
	bmp, _, _ := procCreateCompatibleBitmap.Call(hdc, uintptr(w), uintptr(h))
	oldBmp, _, _ := procSelectObject.Call(memDC, bmp)

	// 背景
	brush, _, _ := procCreateSolidBrush.Call(colBg)
	rc := rect{0, 0, int32(w), int32(h)}
	procFillRect.Call(memDC, uintptr(unsafe.Pointer(&rc)), brush)
	procDeleteObject.Call(brush)

	s := getSnap()
	pad := sz(14)

	// ---- 头部：状态点 + 节点名 + 时钟 + ▾ ----
	hy := sz(10)
	dotR := sz(5)
	if s.Server != "" {
		dotCol := colMuted
		if s.Online {
			dotCol = colGood
		} else {
			dotCol = colBad
		}
		br2, _, _ := procCreateSolidBrush.Call(dotCol)
		rgn, _, _ := procCreateEllipticRgn.Call(uintptr(pad-dotR), uintptr(hy),
			uintptr(pad+dotR), uintptr(hy+2*dotR))
		procFillRgn.Call(memDC, rgn, br2)
		procDeleteObject.Call(rgn)
		procDeleteObject.Call(br2)
	}
	nameX := pad + sz(14)
	name := s.Server
	if name == "" {
		name = "未选择节点"
	}
	setText(memDC, colFg, fontMid)
	drawText(memDC, name, nameX, hy-sz(2), sz(cardW-70-nameX), sz(22), dtLeft)

	clock := time.Now().Format("15:04")
	setText(memDC, colMuted, fontSmall)
	drawText(memDC, clock, sz(cardW-70), hy, sz(44), sz(18), dtRight)
	setText(memDC, colMuted, fontMid)
	drawText(memDC, "▾", sz(cardW-22), hy-sz(2), sz(16), sz(22), dtRight)

	if s.Server == "" {
		setText(memDC, colMuted, fontSmall)
		drawText(memDC, "右键菜单选择算力机", pad, sz(44), sz(cardW-2*pad), sz(60), dtLeft)
		finishPaint(hwnd, &ps, memDC, bmp, oldBmp, w, h)
		return
	}

	// ---- GPU 行：大数字 + sparkline ----
	gy := sz(40)
	setText(memDC, colMuted, fontSmall)
	drawText(memDC, "GPU", pad, gy, sz(60), sz(16), dtLeft)

	utilStr := "--"
	if s.HasGPU {
		utilStr = fmt.Sprintf("%.0f%%", s.GPUUtil)
	}
	setText(memDC, colAcc, fontBig)
	drawText(memDC, utilStr, pad, gy+sz(14), sz(130), sz(36), dtLeft)

	// sparkline 盒
	sbx, sby := sz(cardW-26-128), gy+sz(16)
	sbw, sbh := sz(128), sz(32)
	if len(s.Spark) >= 2 {
		pen, _, _ := procCreatePen.Call(psSolid, uintptr(2*dpiScale), colAcc)
		oldPen, _, _ := procSelectObject.Call(memDC, pen)
		n := len(s.Spark)
		pts := make([]point, 0, n)
		for i, v := range s.Spark {
			px := sbx + i*(sbw-1)/(n-1)
			py := sby + int(float64(sbh)*(1-clamp01(v/100)))
			pts = append(pts, point{int32(px), int32(py)})
		}
		procPolyline.Call(memDC, uintptr(unsafe.Pointer(&pts[0])), uintptr(n))
		procSelectObject.Call(memDC, oldPen)
		procDeleteObject.Call(pen)
	} else {
		setText(memDC, colMuted, fontSmall)
		drawText(memDC, "暂无曲线", sbx, sby, sbw, sbh, dtLeft)
	}

	// ---- 第二行：显存 + 温度 ----
	r2y := sz(96)
	setText(memDC, colMuted, fontSmall)
	memStr := "显存 —"
	if s.GPUMemT > 0 {
		memStr = fmt.Sprintf("显存 %.1f/%.0fG", s.GPUMemU/1e9, s.GPUMemT/1e9)
	}
	drawText(memDC, memStr, pad, r2y, sz(150), sz(18), dtLeft)
	tempStr := "—"
	if s.HasTemp {
		tempStr = fmt.Sprintf("%.0f°C", s.GPUTemp)
	}
	drawText(memDC, tempStr, sz(cardW/2), r2y, sz(cardW/2-pad), sz(18), dtRight)

	// ---- 第三行：CPU + 内存 ----
	r3y := sz(118)
	cpuStr := "CPU —"
	if s.HasCPU {
		cpuStr = fmt.Sprintf("CPU %.0f%%", s.CPUUtil)
	}
	drawText(memDC, cpuStr, pad, r3y, sz(150), sz(18), dtLeft)
	memPctStr := "内存 —"
	if s.MemTotal > 0 {
		memPctStr = fmt.Sprintf("内存 %.0f%%", s.MemUsed/s.MemTotal*100)
	}
	drawText(memDC, memPctStr, sz(cardW/2), r3y, sz(cardW/2-pad), sz(18), dtRight)

	// ---- 页脚：数据新鲜度 ----
	fy := sz(146)
	foot := ""
	footCol := colMuted
	switch {
	case s.Err != "":
		footCol = colBad
		foot = "拉取失败：" + s.Err
	case !s.Online:
		foot = "离线 · 最后数据 " + agoText(s.LastTS)
	default:
		foot = "更新 " + s.FetchedAt.Format("15:04:05")
	}
	if foot != "" {
		setText(memDC, footCol, fontSmall)
		drawText(memDC, foot, pad, fy, sz(cardW-2*pad), sz(18), dtLeft)
	}

	finishPaint(hwnd, &ps, memDC, bmp, oldBmp, w, h)
}

func finishPaint(hwnd syscall.Handle, ps *paintstruct, memDC uintptr, bmp, oldBmp uintptr, w, h int) {
	procBitBlt.Call(uintptr(ps.Hdc), 0, 0, uintptr(w), uintptr(h),
		memDC, 0, 0, 0x00CC0020) // SRCCOPY
	procSelectObject.Call(memDC, oldBmp)
	procDeleteObject.Call(bmp)
	procDeleteDC.Call(memDC)
	procEndPaint.Call(uintptr(hwnd), uintptr(unsafe.Pointer(ps)))
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func agoText(ts int64) string {
	if ts <= 0 {
		return "无"
	}
	d := time.Since(time.Unix(ts, 0))
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d秒前", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d分钟前", int(d.Minutes()))
	default:
		return fmt.Sprintf("%d小时前", int(d.Hours()))
	}
}

func setText(hdc uintptr, color uintptr, font uintptr) {
	procSetTextColor.Call(hdc, color)
	procSetBkMode.Call(hdc, 1) // TRANSPARENT
	procSelectObject.Call(hdc, font)
}

func drawText(hdc uintptr, s string, x, y, w, h int, flags uintptr) {
	p, _ := syscall.UTF16PtrFromString(s)
	r := rect{int32(x), int32(y), int32(x + w), int32(y + h)}
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(p)), ^uintptr(0), // -1：null 结尾
		uintptr(unsafe.Pointer(&r)), flags|dtSingleline|dtNoprefix|dtEndEllipsis|dtVcenter)
}

// memStr2 占位避免误用（保留编译通过）
func memStr2(s string) syscall.Handle { return 0 }

// ---------------------------------------------------------------------------
// 右键菜单
// ---------------------------------------------------------------------------

const (
	menuRefresh = 1000
	menuRelogin = 1001
	menuExit    = 1002
)

func showMenu(hwnd syscall.Handle) {
	var cp point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&cp)))

	snapMu.Lock()
	svs := append([]string(nil), servers...)
	cur := curServer
	snapMu.Unlock()
	if cur == "" {
		cur = snap.Server
	}

	hMenu, _, _ := procCreatePopupMenu.Call()
	defer procDestroyMenu.Call(hMenu)

	for i, s := range svs {
		label := s
		if s == cur {
			label = "● " + s
		}
		p, _ := syscall.UTF16PtrFromString(label)
		procAppendMenuW.Call(hMenu, mfString, uintptr(i), uintptr(unsafe.Pointer(p)))
	}
	if len(svs) > 0 {
		sep, _ := syscall.UTF16PtrFromString("")
		procAppendMenuW.Call(hMenu, mfSeparator, 0, uintptr(unsafe.Pointer(sep)))
	}
	ids := []int{menuRefresh, menuRelogin, menuExit}
	names := [3]string{"刷新", "重新登录…", "退出"}
	for i := range names {
		p, _ := syscall.UTF16PtrFromString(names[i])
		procAppendMenuW.Call(hMenu, mfString, uintptr(ids[i]), uintptr(unsafe.Pointer(p)))
	}

	ret, _, _ := procTrackPopupMenu.Call(hMenu,
		tpmRightButton|tpmReturrnCmd|tpmNonotify,
		uintptr(cp.X), uintptr(cp.Y), 0, uintptr(hwnd), 0)

	cmd := int(ret)
	switch {
	case cmd >= 0 && cmd < len(svs):
		selectServer(svs[cmd])
	case cmd == menuRefresh:
		go refreshOnce()
	case cmd == menuRelogin:
		procPostMessageW.Call(uintptr(hwnd), wmAppShowLogin, 0, 0)
	case cmd == menuExit:
		procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
	}
}

func selectServer(s string) {
	snapMu.Lock()
	curServer = s
	snapMu.Unlock()
	cfg.Server = s
	saveConfig(cfg)
	go refreshOnce()
}

// ---------------------------------------------------------------------------
// 登录对话框
// ---------------------------------------------------------------------------

const (
	idcURL  = 10
	idcUser = 11
	idcPass = 12
	idcOK   = 13
)

var loginHwnd syscall.Handle
var loginWndProcCB uintptr

func showLoginDialog() {
	if loginOpen {
		return
	}
	loginOpen = true

	if loginWndProcCB == 0 {
		loginWndProcCB = syscall.NewCallback(loginDlgProc)
	}

	hInstance, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	classname, _ := syscall.UTF16PtrFromString(classLogin)

	wce := wndclassexw{
		CbSize:      uint32(unsafe.Sizeof(wndclassexw{})),
		Style:       0,
		LpfnWndProc: loginWndProcCB,
		Instance:    syscall.Handle(hInstance),
		ClassName:   classname,
	}
	hCursor, _, _ := procLoadCursorW.Call(0, uintptr(32512)) // IDC_ARROW
	wce.Cursor = syscall.Handle(hCursor)
	if reg, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wce))); reg == 0 {
		loginOpen = false
		return
	}

	title, _ := syscall.UTF16PtrFromString("算力监控 · 登录")
	x, y := screenCenter()
	hwnd, _, _ := procCreateWindowExW.Call(
		wsExToolwindow,
		uintptr(unsafe.Pointer(classname)),
		uintptr(unsafe.Pointer(title)),
		wsPopup|wsVisible|wsBorder,
		uintptr(x), uintptr(y), uintptr(360), uintptr(250),
		0, 0, hInstance, 0,
	)
	loginHwnd = syscall.Handle(hwnd)
	procSetWindowPos.Call(uintptr(loginHwnd), hwndTop, 0, 0, 0, 0,
		swpNomove|swpNosize|0x0001) // SWP_NOMOVE|SWP_NOSIZE|SWP_NOZORDER 不含 TOP，单独置顶：

	// 子控件
	edx, _ := syscall.UTF16PtrFromString("edit")
	ctx, _ := syscall.UTF16PtrFromString("button")
	mkEdit := func(id int, text string, pass bool, yy int) {
		style := uintptr(wsChild | wsVisible | wsBorder | esAutohscroll)
		if pass {
			style |= esPassword
		}
		t, _ := syscall.UTF16PtrFromString(text)
		// hMenu 参数位置对子控件即控件 ID（GetDlgItem 靠它查找）
		procCreateWindowExW.Call(
			0, uintptr(unsafe.Pointer(edx)), uintptr(unsafe.Pointer(t)), style,
			uintptr(90), uintptr(yy), uintptr(250), uintptr(26),
			uintptr(loginHwnd), uintptr(id), hInstance, 0)
	}

	mkEdit(idcURL, cfg.ServerURL, false, 40)
	mkEdit(idcUser, cfg.Username, false, 90)
	mkEdit(idcPass, "", true, 140)

	btext, _ := syscall.UTF16PtrFromString("登录")
	procCreateWindowExW.Call(
		0, uintptr(unsafe.Pointer(ctx)), uintptr(unsafe.Pointer(btext)),
		wsChild|wsVisible|wsBorder,
		uintptr(130), uintptr(190), uintptr(100), uintptr(32),
		uintptr(loginHwnd), uintptr(idcOK), hInstance, 0)

	procUpdateWindow.Call(uintptr(loginHwnd))
}

func screenCenter() (int, int) {
	var wa rect
	procSystemParametersInfoW.Call(spiGetworkarea, 0, uintptr(unsafe.Pointer(&wa)), 0)
	return (int(wa.L)+int(wa.R))/2 - 180, (int(wa.T)+int(wa.B))/2 - 125
}

func loginDlgProc(hwnd syscall.Handle, m uint32, w, l uintptr) uintptr {
	switch m {
	case wmPaint:
		var ps paintstruct
		hdc, _, _ := procBeginPaint.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))
		face, _ := syscall.UTF16PtrFromString("Microsoft YaHei UI")
		font, _, _ := procCreateFontW.Call(18, 0, 0, 0, 400, 0, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(face)))
		bgBr, _, _ := procCreateSolidBrush.Call(rgb(0xF0, 0xF0, 0xF0))
		rc := rect{0, 0, 360, 250}
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), bgBr)
		procDeleteObject.Call(bgBr)
		procSetTextColor.Call(hdc, 0)
		procSetBkMode.Call(hdc, 2) // OPAQUE
		procSelectObject.Call(hdc, font)
		drawText(hdc, "服务器地址", 14, 14, 200, 22, dtLeft)
		drawText(hdc, "用户名", 14, 64, 200, 22, dtLeft)
		drawText(hdc, "密码", 14, 114, 200, 22, dtLeft)
		procDeleteObject.Call(font)
		procEndPaint.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))
		return 0
	case wmCommand:
		if int(w&0xffff) == idcOK {
			dbgLog("=== idcOK handler entered ===")
			url := getEdittext(idcURL, hwnd)
			user := getEdittext(idcUser, hwnd)
			pass := getEdittext(idcPass, hwnd)
			dbgLog(fmt.Sprintf("read fields: url=%q user=%q pass_len=%d", url, user, len(pass)))
			if url == "" || user == "" || pass == "" {
				dbgLog("early return: empty fields")
				msg, _ := syscall.UTF16PtrFromString("请填写完整")
				procMessageBoxW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(msg)), 0, 0)
				return 0
			}
			// 网络请求放后台 goroutine，避免阻塞 UI 线程导致"无响应"
			dbgLog("spawning login goroutine...")
			go func() {
				dbgLog("about to login...")
				client := newAPIClient(url, user, pass)
				err := client.login()
				dbgLog(fmt.Sprintf("login result: err=%v", err))
				// 结果回 UI 线程处理：wParam=0 成功，1 失败；lParam=错误码
				var code uintptr
				if err != nil {
					code = 1
				}
				procPostMessageW.Call(uintptr(hwnd), wmLoginDone, code, 0)
			}()
			return 0
		}
		return 0
	case wmLoginDone:
		// 登录 goroutine 完成：成功则保存凭据、关窗、启动 dataLoop；失败弹错误框
		if w == 1 {
			dbgLog("login done: FAILED (code=1)")
			msg, _ := syscall.UTF16PtrFromString("登录失败：请检查服务器地址、用户名和密码")
			procMessageBoxW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(msg)), 0, 0)
			return 0
		}
		dbgLog("login done: OK")
		url := getEdittext(idcURL, hwnd)
		user := getEdittext(idcUser, hwnd)
		pass := getEdittext(idcPass, hwnd)
		dbgLog(fmt.Sprintf("about to dpapiProtect..."))
		enc, derr := dpapiProtect(pass)
		dbgLog(fmt.Sprintf("dpapiProtect: err=%v encLen=%d", derr, len(enc)))
		if derr != nil {
			msg, _ := syscall.UTF16PtrFromString("密码加密失败")
			procMessageBoxW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(msg)), 0, 0)
			return 0
		}
		cfg.ServerURL, cfg.Username, cfg.PasswordDPAPI = url, user, enc
		dbgLog("cfg updated, about to saveConfig...")
		saveConfig(cfg)
		dbgLog("saveConfig done")
		procDestroyWindow.Call(uintptr(hwnd))
		dbgLog("window destroyed, about to start dataLoop...")
		nextDataGen()
		go dataLoop()
		dbgLog("dataLoop started, returning 0")
		return 0
	case wmClose:
		procDestroyWindow.Call(uintptr(hwnd))
		return 0
	case wmDestroy:
		loginOpen = false
		loginHwnd = 0
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(m), w, l)
	return r
}

func dbgLog(msg string) {
	f, err := os.OpenFile("widget_debug.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	f.WriteString(msg + "\n")
}

func getEdittext(id int, parent syscall.Handle) string {
	h, _, _ := procGetDlgItem.Call(uintptr(parent), uintptr(id))
	if h == 0 {
		return ""
	}
	buf := make([]uint16, 512)
	procGetWindowTextW.Call(h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return syscall.UTF16ToString(buf)
}

// ---------------------------------------------------------------------------
// 数据循环
// ---------------------------------------------------------------------------

func dataLoop() {
	// 捕获启动时的世代；若期间发生重新登录（世代递增），本循环将退出，
	// 由新的 dataLoop 接管，避免多循环并存。
	gen := currentDataGen()
	if gen != currentDataGen() {
		return
	}
	pass, err := dpapiUnprotect(cfg.PasswordDPAPI)
	if err != nil || cfg.Username == "" || cfg.ServerURL == "" {
		procPostMessageW.Call(uintptr(mainHwnd), wmAppShowLogin, 0, 0)
		return
	}
	c := newAPIClient(cfg.ServerURL, cfg.Username, pass)
	if err := c.login(); err != nil {
		setSnap(Snap{Err: err.Error(), FetchedAt: time.Now()})
		procInvalidateRect.Call(uintptr(mainHwnd), 0, 1)
		procPostMessageW.Call(uintptr(mainHwnd), wmAppShowLogin, 0, 0)
		return
	}

	var sr struct {
		Servers []string `json:"servers"`
	}
	if err := c.get("/api/v1/servers", &sr); err != nil {
		setSnap(Snap{Err: err.Error(), FetchedAt: time.Now()})
		procInvalidateRect.Call(uintptr(mainHwnd), 0, 1)
		procPostMessageW.Call(uintptr(mainHwnd), wmAppShowLogin, 0, 0)
		return
	}
	snapMu.Lock()
	servers = sr.Servers
	sel := cfg.Server
	found := false
	for _, s := range sr.Servers {
		if s == sel {
			found = true
		}
	}
	if !found && len(sr.Servers) > 0 {
		sel = sr.Servers[0]
	}
	curServer = sel
	snapMu.Unlock()
	cfg.Server = sel
	saveConfig(cfg)

	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		// 世代变化 = 用户重新登录，旧循环退出
		if currentDataGen() != gen {
			return
		}
		snapMu.Lock()
		sel = curServer
		snapMu.Unlock()
		if sel != "" {
			ns := c.fetchSnap(sel)
			setSnap(ns)
			procInvalidateRect.Call(uintptr(mainHwnd), 0, 1)
		}
		<-tick.C
	}
}

func refreshOnce() {
	snapMu.Lock()
	sel := curServer
	if sel == "" {
		sel = snap.Server
	}
	snapMu.Unlock()
	if sel == "" {
		return
	}
	pass, err := dpapiUnprotect(cfg.PasswordDPAPI)
	if err != nil {
		return
	}
	c := newAPIClient(cfg.ServerURL, cfg.Username, pass)
	if err := c.login(); err != nil {
		return
	}
	ns := c.fetchSnap(sel)
	setSnap(ns)
	procInvalidateRect.Call(uintptr(mainHwnd), 0, 1)
}

// ---------------------------------------------------------------------------
// 入口
// ---------------------------------------------------------------------------

func main() {
	// Win32 窗口和消息队列都属于创建它的 OS 线程。必须把主 goroutine 钉死在该线程：
	// Go 调度器会在两次 GetMessage 之间把 goroutine 迁到别的 OS 线程（GC/抢占时就会），
	// 于是 GetMessage 等在一条没有窗口的线程队列上，原队列的消息永远无人处理 → 窗口假死。
	runtime.LockOSThread()

	// 单实例
	name, _ := syscall.UTF16PtrFromString("ComputeSentinelWidgetMutex")
	mutexHandl, _, _ = procCreateMutexW.Call(0, 1, uintptr(unsafe.Pointer(name)))
	if e, _, _ := procGetLastError.Call(); e == errorAlreadyExists {
		fmt.Println("compute-sentinel widget 已在运行")
		return
	}

	// Per-Monitor V2 DPI 感知（-4 的 uintptr 补码）
	procSetProcessDpiAware.Call(^uintptr(3))

	cfg = loadConfig()

	// TEMP DEBUG: test dpapiProtect at startup
	testEnc, testErr := dpapiProtect("test123")
	fmt.Printf("DEBUG startup: dpapiProtect('test123') -> len=%d err=%v\n", len(testEnc), testErr)

	hInstance, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	classname, _ := syscall.UTF16PtrFromString(classMain)
	mainWndProcCB = syscall.NewCallback(mainWndProc)

	wce := wndclassexw{
		CbSize:      uint32(unsafe.Sizeof(wndclassexw{})),
		Style:       0,
		LpfnWndProc: mainWndProcCB,
		Instance:    syscall.Handle(hInstance),
		ClassName:   classname,
	}
	hCursor, _, _ := procLoadCursorW.Call(0, uintptr(32512))
	wce.Cursor = syscall.Handle(hCursor)
	if reg, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wce))); reg == 0 {
		fmt.Println("RegisterClassEx 失败")
		return
	}

	// 默认位置：工作区右上角
	var wa rect
	procSystemParametersInfoW.Call(spiGetworkarea, 0, uintptr(unsafe.Pointer(&wa)), 0)
	x, y := int(wa.R)-cardW-24, int(wa.T)+24
	if cfg.X != 0 || cfg.Y != 0 {
		x, y = cfg.X, cfg.Y
	}

	title, _ := syscall.UTF16PtrFromString("算力监控")
	hwnd, _, _ := procCreateWindowExW.Call(
		wsExToolwindow|wsExLayered,
		uintptr(unsafe.Pointer(classname)),
		uintptr(unsafe.Pointer(title)),
		wsPopup,
		uintptr(x), uintptr(y), uintptr(cardW), uintptr(cardH),
		0, 0, hInstance, 0,
	)
	mainHwnd = syscall.Handle(hwnd)
	procShowWindow.Call(uintptr(hwnd), swShowNormal)
	procUpdateWindow.Call(uintptr(hwnd))

	// 有凭据就直接跑数据循环，否则弹登录框
	if cfg.Username != "" && cfg.PasswordDPAPI != "" && cfg.ServerURL != "" {
		go dataLoop()
	} else {
		showLoginDialog()
	}

	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}