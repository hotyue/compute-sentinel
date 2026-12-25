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
	procPolygon                = gdi32.NewProc("Polygon")
	procGetTextExtentPoint32W  = gdi32.NewProc("GetTextExtentPoint32W")
	procRoundRect              = gdi32.NewProc("RoundRect")
	procCreatePen              = gdi32.NewProc("CreatePen")
	procCoTaskMemFree          = ole32.NewProc("CoTaskMemFree")
	procCryptProtectData       = crypt32.NewProc("CryptProtectData")
	procCryptUnprotectData     = crypt32.NewProc("CryptUnprotectData")
)

const (
	wsChild        = 0x40000000
	wsPopup        = 0x80000000
	wsVisible      = 0x10000000
	wsBorder       = 0x00800000
	esAutohscroll  = 0x0004
	esPassword     = 0x0020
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

	tpmReturrnCmd  = 0x0100 // TPM_RETURNCMD：TrackPopupMenu 返回选中项 id
	tpmRightButton = 0x0002
	tpmNonotify    = 0x0080 // TPM_NONOTIFY
	mfString       = 0x0000
	mfSeparator    = 0x0800

	spiGetworkarea = 0x0030

	lwaAlpha = 0x02

	psSolid = 0

	dtSingleline  = 0x0020
	dtLeft        = 0x0000
	dtCenter      = 0x0001
	dtRight       = 0x0002
	dtVcenter     = 0x0004
	dtNoprefix    = 0x0800
	dtEndEllipsis = 0x8000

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
	Server    string
	Online    bool
	LastTS    int64 // unix 秒
	GPUUtil   float64
	HasGPU    bool
	GPUTemp   float64
	HasTemp   bool
	PowerW    float64 // GPU 功耗 W（多卡合计）
	PowerCapW float64 // 功耗上限 W
	HasPower  bool
	GPUMemU   float64
	GPUMemT   float64
	CPUUtil   float64
	HasCPU    bool
	MemUsed   float64
	MemTotal  float64
	Spark     []float64 // GPU util 最近 1 小时
	FetchedAt time.Time
	Err       string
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
		{"cs_gpu_power_w", "sum"},
		{"cs_gpu_power_limit_w", "sum"},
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
	if v, ok, _ := lastOf(got["cs_gpu_power_w"], "sum"); ok {
		s.HasPower = true
		s.PowerW = v
	}
	s.PowerCapW, _, _ = lastOf(got["cs_gpu_power_limit_w"], "sum")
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
	mainHwnd      syscall.Handle
	mainWndProcCB uintptr
	dpiScale      = 1.0
	fontBig       uintptr // GPU 大数字
	fontTitle     uintptr // 节点名
	fontVal       uintptr // 指标数值
	fontMid       uintptr
	fontSmall     uintptr // 标签 / 页脚
	dragging      bool
	dragOffX      int32
	dragOffY      int32
	cfg           Config
	loginOpen     bool
	mutexHandl    uintptr

	// dataLoop 世代控制：每次重新登录递增，旧循环检测到世代变化即退出，
	// 避免多个 dataLoop goroutine 并存竞争。
	dataGen   int64
	dataGenMu sync.Mutex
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
		// 窗口裁剪区与绘制用的圆角必须同几何：半径 cardRadius（逻辑像素）
		d := uintptr(2 * sz(cardRadius))
		rgn, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(sz(cardW)), uintptr(sz(cardH)), d, d)
		procSetWindowRgn.Call(uintptr(hwnd), rgn, 1)
		// 半透明
		procSetLayeredWindowAttrib.Call(uintptr(hwnd), 0, cardAlpha, lwaAlpha)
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
	mk := func(px, weight int) uintptr {
		// CreateFontW: h,w,esc,orient,weight, italic,underline,strikeout, charset,outprec,clipprec,quality,pitch,face
		h, _, _ := procCreateFontW.Call(
			uintptr(int32(-int(float64(px)*dpiScale))), 0, 0, 0, uintptr(weight),
			0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(face))) // charset=1(DEFAULT_CHARSET) quality=5(CLEARTYPE)
		return h
	}
	fontBig = mk(28, 600)
	fontTitle = mk(14, 600)
	fontVal = mk(13, 600)
	fontMid = mk(13, 400)
	fontSmall = mk(11, 400)
}

// ---------------------------------------------------------------------------
// 绘制
// ---------------------------------------------------------------------------

var (
	colBg        = rgb(0x23, 0x28, 0x38)
	colBorder    = rgb(0x35, 0x3F, 0x5A)
	colDivider   = rgb(0x2E, 0x37, 0x50)
	colFg        = rgb(0xEE, 0xF1, 0xF7)
	colMuted     = rgb(0x94, 0x9F, 0xB8)
	colAcc       = rgb(0x6E, 0xA8, 0xFF)
	colGood      = rgb(0x3E, 0xD5, 0x98)
	colWarn      = rgb(0xFF, 0xB4, 0x54)
	colBad       = rgb(0xFF, 0x6B, 0x6B)
	colTrack     = rgb(0x35, 0x40, 0x5E)
	colSparkFill = rgb(0x2B, 0x3C, 0x60)
)

func rgb(r, g, b int) uintptr { return uintptr(r) | uintptr(g)<<8 | uintptr(b)<<16 }

// cardRadius 卡片圆角半径（逻辑像素）
const cardRadius = 14

// cardAlpha 卡片整体不透明度（0-255）：越低越透
const cardAlpha = 190

// gib 1 GiB 的字节数：显存按 1024 进制换算，与 nvidia-smi / Web 端一致
const gib = 1024 * 1024 * 1024

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// levelColor 按占用比例返回状态色：越高越警示
func levelColor(pct float64) uintptr {
	switch {
	case pct >= 0.90:
		return colBad
	case pct >= 0.75:
		return colWarn
	default:
		return colAcc
	}
}

func tempColor(t float64) uintptr {
	switch {
	case t >= 85:
		return colBad
	case t >= 70:
		return colWarn
	default:
		return colGood
	}
}

func fillRectCol(dc uintptr, x, y, w, h int, col uintptr) {
	if w <= 0 || h <= 0 {
		return
	}
	br, _, _ := procCreateSolidBrush.Call(col)
	r := rect{int32(x), int32(y), int32(x + w), int32(y + h)}
	procFillRect.Call(dc, uintptr(unsafe.Pointer(&r)), br)
	procDeleteObject.Call(br)
}

// fillRoundRect 圆角矩形（radius 为圆角半径）
func fillRoundRect(dc uintptr, x, y, w, h, radius int, col uintptr) {
	if w <= 0 || h <= 0 {
		return
	}
	pen, _, _ := procCreatePen.Call(psSolid, 1, col)
	br, _, _ := procCreateSolidBrush.Call(col)
	oldPen, _, _ := procSelectObject.Call(dc, pen)
	oldBr, _, _ := procSelectObject.Call(dc, br)
	procRoundRect.Call(dc, uintptr(x), uintptr(y), uintptr(x+w), uintptr(y+h),
		uintptr(radius*2), uintptr(radius*2))
	procSelectObject.Call(dc, oldPen)
	procSelectObject.Call(dc, oldBr)
	procDeleteObject.Call(pen)
	procDeleteObject.Call(br)
}

func fillCircle(dc uintptr, cx, cy, r int, col uintptr) {
	rgn, _, _ := procCreateEllipticRgn.Call(uintptr(cx-r), uintptr(cy-r), uintptr(cx+r), uintptr(cy+r))
	br, _, _ := procCreateSolidBrush.Call(col)
	procFillRgn.Call(dc, rgn, br)
	procDeleteObject.Call(br)
	procDeleteObject.Call(rgn)
}

// drawSparkline 1 小时利用率曲线：自适应纵轴 + 面积填充 + 折线 + 末端点
func drawSparkline(dc uintptr, x, y, w, h int, spark []float64) {
	if len(spark) < 2 {
		setText(dc, colMuted, fontSmall)
		drawText(dc, "暂无曲线", x, y, w, h, dtLeft|dtCenter)
		return
	}
	lo, hi := spark[0], spark[0]
	for _, v := range spark[1:] {
		if v < lo {
			lo = v
		}
		if v > hi {
			hi = v
		}
	}
	if hi < 20 { // 纵轴至少 20%，低负载时不至于贴底看不出形状
		hi = 20
	}
	if hi-lo < 8 { // 很平的曲线围绕均值放大
		mid := (hi + lo) / 2
		lo, hi = mid-4, mid+4
	}
	if lo < 0 {
		lo = 0
	}
	if hi-lo < 1 {
		hi = lo + 1
	}
	n := len(spark)
	pts := make([]point, n)
	for i, v := range spark {
		px := x + i*(w-1)/(n-1)
		py := y + int(float64(h-1)*(1-clamp01((v-lo)/(hi-lo))))
		pts[i] = point{int32(px), int32(py)}
	}
	// 面积填充
	area := make([]point, 0, n+2)
	area = append(area, pts...)
	area = append(area, point{int32(x + w - 1), int32(y + h)}, point{int32(x), int32(y + h)})
	apen, _, _ := procCreatePen.Call(psSolid, 1, colSparkFill)
	abr, _, _ := procCreateSolidBrush.Call(colSparkFill)
	oldPen, _, _ := procSelectObject.Call(dc, apen)
	oldBr, _, _ := procSelectObject.Call(dc, abr)
	procPolygon.Call(dc, uintptr(unsafe.Pointer(&area[0])), uintptr(len(area)))
	procSelectObject.Call(dc, oldPen)
	procSelectObject.Call(dc, oldBr)
	procDeleteObject.Call(apen)
	procDeleteObject.Call(abr)
	// 折线
	pen, _, _ := procCreatePen.Call(psSolid, uintptr(maxInt(2, sz(2))), colAcc)
	oldPen2, _, _ := procSelectObject.Call(dc, pen)
	procPolyline.Call(dc, uintptr(unsafe.Pointer(&pts[0])), uintptr(n))
	procSelectObject.Call(dc, oldPen2)
	procDeleteObject.Call(pen)
	// 末端点
	fillCircle(dc, int(pts[n-1].X), int(pts[n-1].Y), maxInt(2, sz(2)), colAcc)
}

// textWidth 量文本宽度（按给定字体，逻辑像素前的物理像素值）
func textWidth(dc uintptr, s string, font uintptr) int {
	old, _, _ := procSelectObject.Call(dc, font)
	u, _ := syscall.UTF16PtrFromString(s)
	var ext struct{ CX, CY int32 }
	procGetTextExtentPoint32W.Call(dc, uintptr(unsafe.Pointer(u)), uintptr(len([]rune(s))), uintptr(unsafe.Pointer(&ext)))
	procSelectObject.Call(dc, old)
	return int(ext.CX)
}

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

	// 背景 + 1px 圆角描边（圆角直径与窗口裁剪区完全一致，否则角上会露出未绘制的黑弧）
	bgPen, _, _ := procCreatePen.Call(psSolid, 1, colBorder)
	bgBrush, _, _ := procCreateSolidBrush.Call(colBg)
	oldPen, _, _ := procSelectObject.Call(memDC, bgPen)
	oldBr, _, _ := procSelectObject.Call(memDC, bgBrush)
	bgD := uintptr(2 * sz(cardRadius))
	procRoundRect.Call(memDC, 0, 0, uintptr(w), uintptr(h), bgD, bgD)
	procSelectObject.Call(memDC, oldPen)
	procSelectObject.Call(memDC, oldBr)
	procDeleteObject.Call(bgPen)
	procDeleteObject.Call(bgBrush)

	s := getSnap()
	pad := sz(14)

	// ---- 头部：状态点 + 节点名 …… ▾ ----
	hy := sz(16)
	dotR := sz(4)
	dotCol := colMuted
	if s.Server != "" {
		if s.Online {
			dotCol = colGood
		} else {
			dotCol = colBad
		}
	}
	fillCircle(memDC, pad+dotR, hy, dotR, dotCol)

	nameX := pad + sz(14)
	name := s.Server
	nameCol := colFg
	if name == "" {
		name = "未选择节点"
		nameCol = colMuted
	}
	setText(memDC, nameCol, fontTitle)
	drawText(memDC, name, nameX, sz(5), sz(cardW-66), sz(22), dtLeft)

	setText(memDC, colMuted, fontMid)
	drawText(memDC, "▾", sz(cardW-32), sz(5), sz(18), sz(22), dtRight|dtCenter)

	// 分隔线
	fillRectCol(memDC, pad, sz(34), sz(cardW)-2*pad, sz(1), colDivider)

	if s.Server == "" {
		setText(memDC, colMuted, fontMid)
		drawText(memDC, "右键点击卡片", pad, sz(58), sz(cardW)-2*pad, sz(22), dtLeft|dtCenter)
		setText(memDC, colMuted, fontSmall)
		drawText(memDC, "选择要监控的算力机", pad, sz(82), sz(cardW)-2*pad, sz(18), dtLeft|dtCenter)
		finishPaint(hwnd, &ps, memDC, bmp, oldBmp, w, h)
		return
	}

	// ---- GPU 利用率：大数字 + 温度 + 1h 曲线 ----
	gy := sz(40)
	setText(memDC, colMuted, fontSmall)
	drawText(memDC, "GPU", pad, gy, sz(60), sz(14), dtLeft)
	if s.HasTemp {
		setText(memDC, tempColor(s.GPUTemp), fontSmall)
		drawText(memDC, fmt.Sprintf("%.0f°C", s.GPUTemp), sz(cardW)-pad-sz(70), gy, sz(70), sz(14), dtRight)
	}
	utilCol := colAcc
	if !s.Online {
		utilCol = colMuted
	} else if s.HasGPU {
		utilCol = levelColor(s.GPUUtil / 100)
	}
	utilStr := "--"
	if s.HasGPU {
		utilStr = fmt.Sprintf("%.0f%%", s.GPUUtil)
	}
	setText(memDC, utilCol, fontBig)
	drawText(memDC, utilStr, pad-sz(1), sz(52), sz(120), sz(40), dtLeft)

	// 1h 曲线（右侧）
	drawSparkline(memDC, sz(152), sz(56), sz(cardW)-pad-sz(152), sz(32), s.Spark)

	// ---- 四列指标：功耗 / 显存 / CPU / 内存（标签 + 数值 + 细进度条） ----
	type cell struct {
		label string
		value string  // 大数字
		unit  string  // 小号跟随单位
		pct   float64 // 0..1；<0 表示无数据
	}
	cells := [4]cell{
		{label: "功耗", value: "—", pct: -1},
		{label: "显存", value: "—", pct: -1},
		{label: "CPU", value: "—", pct: -1},
		{label: "内存", value: "—", pct: -1},
	}
	if s.HasPower {
		cells[0].value, cells[0].unit = fmt.Sprintf("%.0f", s.PowerW), "W"
		if s.PowerCapW > 0 { // 进度条 = 占功耗上限的比例
			cells[0].pct = clamp01(s.PowerW / s.PowerCapW)
		}
	}
	if s.GPUMemT > 0 {
		cells[1].value, cells[1].unit = fmt.Sprintf("%.1f", s.GPUMemU/gib), fmt.Sprintf("/%.0fG", s.GPUMemT/gib)
		cells[1].pct = clamp01(s.GPUMemU / s.GPUMemT)
	}
	if s.HasCPU {
		cells[2].value, cells[2].unit = fmt.Sprintf("%.0f", s.CPUUtil), "%"
		cells[2].pct = clamp01(s.CPUUtil / 100)
	}
	if s.MemTotal > 0 {
		cells[3].value, cells[3].unit = fmt.Sprintf("%.0f", s.MemUsed/s.MemTotal*100), "%"
		cells[3].pct = clamp01(s.MemUsed / s.MemTotal)
	}
	gap := sz(9)
	cw := (sz(cardW) - 2*pad - 3*gap) / 4
	bh := maxInt(3, sz(3))
	by := sz(131)
	for i, c := range cells {
		cx := pad + i*(cw+gap)
		setText(memDC, colMuted, fontSmall)
		drawText(memDC, c.label, cx, sz(96), cw, sz(13), dtLeft)
		valCol := colFg
		if c.pct < 0 || !s.Online {
			valCol = colMuted
		}
		setText(memDC, valCol, fontVal)
		drawText(memDC, c.value, cx, sz(109), cw, sz(18), dtLeft)
		if c.unit != "" {
			vw := textWidth(memDC, c.value, fontVal)
			setText(memDC, colMuted, fontSmall)
			drawText(memDC, c.unit, cx+vw+sz(1), sz(110), cw-vw, sz(17), dtLeft)
		}
		fillRoundRect(memDC, cx, by, cw, bh, maxInt(1, bh/2), colTrack)
		if c.pct > 0 {
			fw := int(float64(cw) * c.pct)
			fw = maxInt(fw, sz(3))
			if fw > cw {
				fw = cw
			}
			fillRoundRect(memDC, cx, by, fw, bh, maxInt(1, bh/2), levelColor(c.pct))
		}
	}

	// ---- 页脚：数据新鲜度 ----
	fy := sz(146)
	foot := ""
	footCol := colMuted
	switch {
	case s.Err != "":
		footCol = colBad
		foot = "拉取失败：" + s.Err
	case !s.Online:
		footCol = colWarn
		foot = "离线 · 最后数据 " + agoText(s.LastTS)
	default:
		foot = "更新 " + s.FetchedAt.Format("15:04:05")
	}
	setText(memDC, footCol, fontSmall)
	drawText(memDC, foot, pad, fy, sz(cardW)-2*pad, sz(17), dtLeft)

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
		// id 从 1 开始：TPM_RETURNCMD 取消时返回 0，留 0 给"没选中"
		procAppendMenuW.Call(hMenu, mfString, uintptr(i+1), uintptr(unsafe.Pointer(p)))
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
	case cmd >= 1 && cmd <= len(svs):
		selectServer(svs[cmd-1])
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
var loginClassReg bool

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
	// 窗口类只能注册一次：重新登录时再注册会 ERROR_CLASS_ALREADY_EXISTS 失败
	if !loginClassReg {
		if reg, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wce))); reg == 0 {
			loginOpen = false
			return
		}
		loginClassReg = true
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
			url := getEdittext(idcURL, hwnd)
			user := getEdittext(idcUser, hwnd)
			pass := getEdittext(idcPass, hwnd)
			if url == "" || user == "" || pass == "" {
				msg, _ := syscall.UTF16PtrFromString("请填写完整")
				procMessageBoxW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(msg)), 0, 0)
				return 0
			}
			// 网络请求放后台 goroutine，避免阻塞 UI 线程导致"无响应"
			go func() {
				client := newAPIClient(url, user, pass)
				err := client.login()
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
			msg, _ := syscall.UTF16PtrFromString("登录失败：请检查服务器地址、用户名和密码")
			procMessageBoxW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(msg)), 0, 0)
			return 0
		}
		url := getEdittext(idcURL, hwnd)
		user := getEdittext(idcUser, hwnd)
		pass := getEdittext(idcPass, hwnd)
		enc, derr := dpapiProtect(pass)
		if derr != nil {
			msg, _ := syscall.UTF16PtrFromString("密码加密失败")
			procMessageBoxW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(msg)), 0, 0)
			return 0
		}
		cfg.ServerURL, cfg.Username, cfg.PasswordDPAPI = url, user, enc
		saveConfig(cfg)
		procDestroyWindow.Call(uintptr(hwnd))
		nextDataGen()
		go dataLoop()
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

	title, _ := syscall.UTF16PtrFromString("算力监控")
	hwnd, _, _ := procCreateWindowExW.Call(
		wsExToolwindow|wsExLayered,
		uintptr(unsafe.Pointer(classname)),
		uintptr(unsafe.Pointer(title)),
		wsPopup,
		0, 0, uintptr(cardW), uintptr(cardH),
		0, 0, hInstance, 0,
	)
	mainHwnd = syscall.Handle(hwnd)

	// CreateWindowEx 时窗口用的是逻辑尺寸（96dpi）；实际 DPI 只有在 wmCreate 里拿得到
	// （dpiScale 已按 GetDpiForWindow 设好）。这里按缩放后的尺寸重新定位并改大小，
	// 否则高 DPI 下卡片一启动就偏小（内容被裁掉），要拖一下才自适应。
	var wa rect
	procSystemParametersInfoW.Call(spiGetworkarea, 0, uintptr(unsafe.Pointer(&wa)), 0)
	w, h := sz(cardW), sz(cardH)
	px, py := int(wa.R)-w-sz(24), int(wa.T)+sz(24) // 默认位置：工作区右上角
	if cfg.X != 0 || cfg.Y != 0 {
		px, py = cfg.X, cfg.Y
	}
	procMoveWindow.Call(uintptr(hwnd), uintptr(px), uintptr(py), uintptr(w), uintptr(h), 0)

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
