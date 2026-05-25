// Package weprint implements a Go client for the WeWork (木兰) cloud print service.
// Protocol reverse-engineered from /usr/libexec/cups/backend/WeWorkPrinter
// and /Applications/WePrint.app/Contents/MacOS/WePrint.
package weprint

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	baseURL    = "http://printserver.wework.cn:8118"
	configPath = "/Users/Shared/.WeWorkCloudPrintConfig.json"
)

// ColorMode 颜色模式
type ColorMode int

const (
	ColorGray  ColorMode = 1 // 黑白/灰度
	ColorRGB   ColorMode = 2 // 彩色
)

// DuplexMode 双面模式
type DuplexMode int

const (
	DuplexNone          DuplexMode = 1 // 单面
	DuplexLongEdge      DuplexMode = 2 // 双面翻转（长边）DuplexNoTumble
	DuplexShortEdge     DuplexMode = 3 // 双面翻转（短边）DuplexTumble
)


// Landscape 横向打印模式
type Landscape int

const (
	LandscapeAuto     Landscape = 0 // 自动从 PDF 内容识别（默认）
	LandscapePortrait Landscape = 1 // 强制纵向
	LandscapeLandscape Landscape = 2 // 强制横向
)

// PrintJob 打印任务参数
type PrintJob struct {
	// Account WeWork 打印账号（从 /Users/Shared/.WeWorkCloudPrintConfig.json 读取）
	Account string
	// Title 打印任务标题，通常是文件名
	Title string
	// FileFormat 文件格式，如 "PDF"（默认值）。注意：服务器 API 将此字段命名为 "language"，
	// 但实际含义是文件格式，不是 UI 语言。
	FileFormat string
	// Copies 打印份数（默认 1）
	Copies int
	// Color 颜色模式（默认 ColorGray）
	Color ColorMode
	// Duplex 双面模式（默认 DuplexNone）
	Duplex DuplexMode
	// PaperSize 纸张大小，如 "A4"（默认，所有尺寸自适应）
	PaperSize string
	// Orientation 横/纵向，默认 LandscapeAuto 自动识别
	Orientation Landscape
	// TotalPages 总页数（0 = 自动从 PDF 检测）
	TotalPages int
	// FileData PDF 文件内容（必填）
	FileData []byte
}

func (j *PrintJob) setDefaults() {
	if j.FileFormat == "" {
		j.FileFormat = "PDF"
	}
	if j.Copies == 0 {
		j.Copies = 1
	}
	if j.Color == 0 {
		j.Color = ColorGray
	}
	if j.Duplex == 0 {
		j.Duplex = DuplexNone
	}
	if j.PaperSize == "" {
		j.PaperSize = "A4"
	}
	if j.Title == "" {
		j.Title = "print.data"
	}
}


// PrintResponse 打印接口响应
type PrintResponse struct {
	Code int             `json:"code"`
	Data json.RawMessage `json:"data"`
	Msg  string          `json:"msg"`
}

// LoginRequest 登录请求体
type LoginRequest struct {
	Account  string `json:"account"`
	Password string `json:"password"`
}

// UserInfo 本地配置
type UserInfo struct {
	Account string `json:"account"`
}

// Client WeWork 打印客户端
type Client struct {
	http    *http.Client
	Account string
}

// New 创建客户端，自动从配置文件读取账号
func New() (*Client, error) {
	c := &Client{
		http: &http.Client{Timeout: 60 * time.Second},
	}
	info, err := c.ReadConfig()
	if err == nil {
		c.Account = info.Account
	}
	return c, nil
}

// NewWithAccount 用指定账号创建客户端
func NewWithAccount(account string) *Client {
	return &Client{
		http:    &http.Client{Timeout: 60 * time.Second},
		Account: account,
	}
}

// Login 登录验证账号和密码，成功后保存到本地配置
func (c *Client) Login(account, password string) error {
	body, _ := json.Marshal(LoginRequest{Account: account, Password: password})

	req, _ := http.NewRequest("POST",
		baseURL+"/api/v1/external/user/company",
		bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept-Language", "zh-CN")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("服务器返回 %d", resp.StatusCode)
	}

	var result PrintResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return fmt.Errorf("解析响应失败: %w", err)
	}
	if result.Code != 0 {
		return fmt.Errorf("登录失败: code=%d, msg=%s", result.Code, result.Msg)
	}

	c.Account = account
	return c.saveConfig(account)
}

// Print 发送打印任务到 WeWork 打印服务器
//
// FileData 必须是 PDF 格式。对于 DOCX/PPT/图片等格式，
// 请先调用 ConvertToPDF 转换后再打印。
func (c *Client) Print(job *PrintJob) (*PrintResponse, error) {
	if c.Account == "" {
		return nil, fmt.Errorf("未登录：请先调用 Login() 或设置 Account")
	}
	if len(job.FileData) == 0 {
		return nil, fmt.Errorf("FileData 不能为空")
	}

	job.setDefaults()
	if job.Account == "" {
		job.Account = c.Account
	}

	// 横/纵向处理：Auto 时从 PDF 内容识别，Landscape 时注入 /Rotate 90
	isLandscape := pdfIsLandscape(job.FileData)
	if job.Orientation == LandscapeLandscape {
		isLandscape = true
	} else if job.Orientation == LandscapePortrait {
		isLandscape = false
	}
	if isLandscape {
		job.FileData = pdfSetLandscape(job.FileData)
	}

	// 自动检测页数
	if job.TotalPages == 0 {
		job.TotalPages = countPDFPages(job.FileData)
	}

	// 构建 multipart/form-data 请求
	// 字段顺序与 WeWorkPrinter CUPS backend 完全一致
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	// 1. 文件字段（直接用标准 CreateFormFile，Content-Type=application/octet-stream，与 WeWorkPrinter backend 一致）
	fw, err := w.CreateFormFile("file", "print.data")
	if err != nil {
		return nil, fmt.Errorf("创建文件字段: %w", err)
	}
	if _, err = fw.Write(job.FileData); err != nil {
		return nil, fmt.Errorf("写入文件数据: %w", err)
	}

	// 2-9. 文本字段（与 CUPS backend 实际抓包顺序完全一致）
	fields := []struct{ k, v string }{
		{"account", job.Account},
		{"language", job.FileFormat},
		{"title", job.Title},
		{"color", strconv.Itoa(int(job.Color))},
		{"copies", strconv.Itoa(job.Copies)},
		{"duplex", strconv.Itoa(int(job.Duplex))},
		{"totalPages", strconv.Itoa(job.TotalPages)},
		{"paperSize", job.PaperSize},
	}
	for _, f := range fields {
		if err := w.WriteField(f.k, f.v); err != nil {
			return nil, fmt.Errorf("写入字段 %s: %w", f.k, err)
		}
	}
	w.Close()

	req, _ := http.NewRequest("POST",
		baseURL+"/api/v1/print/job/upload",
		&buf)
	req.Header.Set("Content-Type", w.FormDataContentType())

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("上传失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("服务器返回 %d: %s", resp.StatusCode, body)
	}

	var result PrintResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("解析响应: %w", err)
	}
	return &result, nil
}

// PrintFile 打印本地文件（PDF/DOCX/PPT/图片），自动转换格式
func (c *Client) PrintFile(filePath string, opts ...func(*PrintJob)) (*PrintResponse, error) {
	data, err := toPDF(filePath)
	if err != nil {
		return nil, fmt.Errorf("转换 PDF 失败: %w", err)
	}

	job := &PrintJob{
		Title:    filepath.Base(filePath),
		FileData: data,
	}
	for _, opt := range opts {
		opt(job)
	}
	return c.Print(job)
}

// ReadConfig 读取本地 WeWork 打印配置文件
func (c *Client) ReadConfig() (*UserInfo, error) {
	f, err := os.Open(configPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	var info UserInfo
	return &info, json.Unmarshal(data, &info)
}

func (c *Client) saveConfig(account string) error {
	data, _ := json.Marshal(UserInfo{Account: account})
	f, err := os.OpenFile(configPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(data)
	return err
}

// createFormFile 创建带 Content-Type 的文件表单字段
func createFormFile(w *multipart.Writer, fieldname, filename, contentType string) (io.Writer, error) {
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition",
		fmt.Sprintf(`form-data; name="%s"; filename="%s"`, fieldname, filename))
	h.Set("Content-Type", contentType)
	return w.CreatePart(h)
}

// countPDFPages 统计 PDF 页数（使用系统 pdfinfo）
func countPDFPages(pdfData []byte) int {
	// 写临时文件
	tmp, err := os.CreateTemp("", "weprint-*.pdf")
	if err != nil {
		return 1
	}
	defer os.Remove(tmp.Name())
	tmp.Write(pdfData)
	tmp.Close()

	// 尝试 pdfinfo（WeWorkPrinter 使用的同一工具）
	for _, cmd := range []string{
		"/usr/libexec/cups/backend/pdfinfo",
		"/usr/local/bin/pdfinfo",
		"/opt/homebrew/bin/pdfinfo",
	} {
		if _, err := os.Stat(cmd); err != nil {
			continue
		}
		out, err := exec.Command(cmd, tmp.Name()).Output()
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "Pages:") {
				if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Pages:"))); err == nil {
					return n
				}
			}
		}
	}
	return 1
}

// toPDF 将文件转换为 PDF
// 支持：PDF（直接读取）、DOCX/DOC/PPTX/PPT/XLSX（需要 LibreOffice）、图片（需要 ImageMagick）
func toPDF(filePath string) ([]byte, error) {
	ext := strings.ToLower(filepath.Ext(filePath))

	switch ext {
	case ".pdf":
		return os.ReadFile(filePath)

	case ".doc", ".docx", ".ppt", ".pptx", ".xls", ".xlsx", ".odt", ".odp":
		return convertWithLibreOffice(filePath)

	case ".jpg", ".jpeg", ".png", ".bmp", ".gif", ".tiff", ".tif":
		return convertImageToPDF(filePath)

	default:
		// 尝试直接读取，假设是 PDF
		return os.ReadFile(filePath)
	}
}

// convertWithLibreOffice 用 LibreOffice 转换 Office 文档为 PDF
func convertWithLibreOffice(filePath string) ([]byte, error) {
	// 查找 LibreOffice
	var loPath string
	for _, p := range []string{
		"/Applications/LibreOffice.app/Contents/MacOS/soffice",
		"/usr/local/bin/soffice",
		"/opt/homebrew/bin/soffice",
	} {
		if _, err := os.Stat(p); err == nil {
			loPath = p
			break
		}
	}
	if loPath == "" {
		return nil, fmt.Errorf("未找到 LibreOffice，请安装后重试")
	}

	outDir, err := os.MkdirTemp("", "weprint-lo-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(outDir)

	abs, _ := filepath.Abs(filePath)
	cmd := exec.Command(loPath,
		"--headless", "--convert-to", "pdf",
		"--outdir", outDir, abs)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("LibreOffice 转换失败: %w\n%s", err, out)
	}

	base := strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	pdfPath := filepath.Join(outDir, base+".pdf")
	return os.ReadFile(pdfPath)
}

// convertImageToPDF 用 ImageMagick 将图片转换为 PDF
func convertImageToPDF(imgPath string) ([]byte, error) {
	magick, err := exec.LookPath("magick")
	if err != nil {
		convert, err2 := exec.LookPath("convert")
		if err2 != nil {
			return nil, fmt.Errorf("未找到 ImageMagick（magick/convert），请安装后重试")
		}
		magick = convert
	}

	tmp, err := os.CreateTemp("", "weprint-img-*.pdf")
	if err != nil {
		return nil, err
	}
	tmp.Close()
	defer os.Remove(tmp.Name())

	abs, _ := filepath.Abs(imgPath)
	cmd := exec.Command(magick, abs, tmp.Name())
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ImageMagick 转换失败: %w\n%s", err, out)
	}
	return os.ReadFile(tmp.Name())
}

// pdfIsLandscape 从 PDF 第一页的 MediaBox + /Rotate 判断是否横向。
func pdfIsLandscape(data []byte) bool {
	scan := data
	if len(scan) > 8192 {
		scan = scan[:8192]
	}
	s := string(scan)

	mbIdx := strings.Index(s, "MediaBox")
	if mbIdx < 0 {
		return false
	}
	rest := s[mbIdx+8:]
	lb := strings.IndexByte(rest, '[')
	rb := strings.IndexByte(rest, ']')
	if lb < 0 || rb <= lb {
		return false
	}
	parts := strings.Fields(rest[lb+1 : rb])
	if len(parts) < 4 {
		return false
	}
	x0, _ := strconv.ParseFloat(parts[0], 64)
	y0, _ := strconv.ParseFloat(parts[1], 64)
	w, _ := strconv.ParseFloat(parts[2], 64)
	h, _ := strconv.ParseFloat(parts[3], 64)
	w -= x0
	h -= y0

	rotate := 0
	if ri := strings.Index(s, "/Rotate"); ri >= 0 {
		f := strings.Fields(s[ri+7:])
		if len(f) > 0 {
			rotate, _ = strconv.Atoi(f[0])
		}
	}
	if rotate == 90 || rotate == 270 {
		w, h = h, w
	}
	return w > h
}

// pdfSetLandscape 在 PDF 每个 Page 对象上注入或更新 /Rotate 90，
// 使竖向内容以横向方式输出给打印机。已是横向的页面保持不变。
func pdfSetLandscape(data []byte) []byte {
	s := string(data)
	// 把所有 /Rotate <N> 替换成 /Rotate 90
	out := strings.ReplaceAll(s, "/Rotate 0", "/Rotate 90")
	out = strings.ReplaceAll(out, "/Rotate 180", "/Rotate 90")
	out = strings.ReplaceAll(out, "/Rotate 270", "/Rotate 90")
	// 如果原来没有 /Rotate，在每个 /Type /Page 字典里插入
	if !strings.Contains(s, "/Rotate") {
		out = strings.ReplaceAll(out, "/Type /Page", "/Type /Page /Rotate 90")
		out = strings.ReplaceAll(out, "/Type/Page", "/Type/Page/Rotate 90")
	}
	return []byte(out)
}
