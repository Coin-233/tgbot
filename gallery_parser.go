package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	tele "gopkg.in/telebot.v3"
)

const defaultGalleryBackendURL = "http://127.0.0.1:38080"

var (
	ehGalleryURLPattern      = regexp.MustCompile(`(?i)(?:https?://)?(?:www\.)?(e-hentai\.org|exhentai\.org|exht\.sakuras\.in)/g/(\d+)/([0-9a-f]+)/?(?:\?[^\s]*)?`)
	nhentaiGalleryURLPattern = regexp.MustCompile(`(?i)(?:https?://)?(?:www\.)?nhentai\.net/g/(\d+)/?(?:\?[^\s]*)?`)
	galleryPageParamPattern  = regexp.MustCompile(`\+([0-9,\-]+)(?:\s|$)`)
)

type GalleryRequest struct {
	Source       string
	OriginSite   string
	GalleryID    string
	Token        string
	CanonicalURL string
	BaseKey      string
	RecordKey    string
	PageRaw      string
	Pages        []int
	Refresh      bool
	HideTags     bool
}

type BackendGalleryImage struct {
	Page        int    `json:"page"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	URL         string `json:"url"`
	Error       string `json:"error"`
}

type BackendGallery struct {
	Source     string                `json:"source"`
	OriginSite string                `json:"origin_site"`
	ID         string                `json:"id"`
	GID        string                `json:"gid"`
	Token      string                `json:"token"`
	SourceURL  string                `json:"source_url"`
	Title      string                `json:"title"`
	TitleJPN   string                `json:"title_jpn"`
	Category   string                `json:"category"`
	Uploader   string                `json:"uploader"`
	Posted     int64                 `json:"posted"`
	Tags       []string              `json:"tags"`
	TotalPages int                   `json:"total_pages"`
	Images     []BackendGalleryImage `json:"images"`
}

type BackendJob struct {
	ID              string          `json:"job_id"`
	GalleryKey      string          `json:"gallery_key"`
	SourceURL       string          `json:"source_url"`
	Status          string          `json:"status"`
	TotalPages      int             `json:"total_pages"`
	DownloadedPages int             `json:"downloaded_pages"`
	FailedPages     int             `json:"failed_pages"`
	Error           string          `json:"error"`
	Gallery         *BackendGallery `json:"gallery"`
}

type GalleryBackendClient struct {
	baseURL      string
	token        string
	client       *http.Client
	pollInterval time.Duration
}

var (
	globalGalleryBackend *GalleryBackendClient
	galleryRefreshLocks  sync.Map // recordKey -> struct{}
)

func initGalleryBackend() {
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("GALLERY_BACKEND_URL")), "/")
	if baseURL == "" {
		baseURL = defaultGalleryBackendURL
	}
	token := strings.TrimSpace(os.Getenv("GALLERY_BACKEND_TOKEN"))
	globalGalleryBackend = NewGalleryBackendClient(baseURL, token, slowHTTPClient)
}

func NewGalleryBackendClient(baseURL, token string, client *http.Client) *GalleryBackendClient {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &GalleryBackendClient{
		baseURL:      strings.TrimRight(baseURL, "/"),
		token:        token,
		client:       client,
		pollInterval: 1500 * time.Millisecond,
	}
}

func MatchGalleryURL(text string) bool {
	return ehGalleryURLPattern.MatchString(text) || nhentaiGalleryURLPattern.MatchString(text)
}

func ParseGalleryMessage(text string) (*GalleryRequest, bool) {
	var req GalleryRequest
	var matchLoc []int

	if loc := ehGalleryURLPattern.FindStringSubmatchIndex(text); len(loc) >= 8 {
		host := strings.ToLower(text[loc[2]:loc[3]])
		gid := text[loc[4]:loc[5]]
		token := strings.ToLower(text[loc[6]:loc[7]])
		originSite := "e-hentai"
		canonicalHost := "e-hentai.org"
		switch host {
		case "exhentai.org":
			originSite = "exhentai"
			canonicalHost = "exhentai.org"
		case "exht.sakuras.in":
			originSite = "exht"
			canonicalHost = "exhentai.org"
		}
		req = GalleryRequest{
			Source:       "eh",
			OriginSite:   originSite,
			GalleryID:    gid,
			Token:        token,
			CanonicalURL: fmt.Sprintf("https://%s/g/%s/%s/", canonicalHost, gid, token),
			BaseKey:      fmt.Sprintf("eh:%s_%s", gid, token),
		}
		matchLoc = loc
	} else if loc := nhentaiGalleryURLPattern.FindStringSubmatchIndex(text); len(loc) >= 4 {
		gid := text[loc[2]:loc[3]]
		req = GalleryRequest{
			Source:       "nhentai",
			OriginSite:   "nhentai",
			GalleryID:    gid,
			CanonicalURL: fmt.Sprintf("https://nhentai.net/g/%s/", gid),
			BaseKey:      fmt.Sprintf("nhentai:%s", gid),
		}
		matchLoc = loc
	} else {
		return nil, false
	}

	tail := strings.TrimSpace(text[matchLoc[1]:])
	for _, field := range strings.Fields(tail) {
		switch field {
		case "-r", "-refresh", "-edit":
			req.Refresh = true
		case "-tag":
			req.HideTags = true
		}
	}

	if pageMatch := galleryPageParamPattern.FindStringSubmatch(tail); len(pageMatch) > 1 {
		req.PageRaw = pageMatch[1]
		req.Pages = parseGalleryPagesUnbounded(req.PageRaw)
	}

	req.RecordKey = req.BaseKey
	if req.PageRaw != "" {
		req.RecordKey = req.BaseKey + ":p" + req.PageRaw
	}
	return &req, true
}

func parseGalleryPagesUnbounded(selectionRaw string) []int {
	return parsePageSelection(selectionRaw, 10000)
}

func (c *GalleryBackendClient) FetchGallery(ctx context.Context, req *GalleryRequest, onProgress func(BackendJob)) (*BackendGallery, error) {
	payload := map[string]any{
		"url":     req.CanonicalURL,
		"refresh": req.Refresh,
	}
	if len(req.Pages) > 0 {
		payload["pages"] = req.Pages
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	job, err := c.postJob(ctx, bodyBytes)
	if err != nil {
		return nil, err
	}

	if onProgress != nil {
		onProgress(*job)
	}
	if job.Status == "completed" && job.Gallery != nil {
		return job.Gallery, nil
	}
	if job.Status == "failed" {
		if job.Error == "" {
			return nil, errors.New("backend job failed")
		}
		return nil, errors.New(job.Error)
	}

	ticker := time.NewTicker(c.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			polled, err := c.getJob(ctx, job.ID)
			if err != nil {
				return nil, err
			}
			if onProgress != nil {
				onProgress(*polled)
			}
			switch polled.Status {
			case "completed":
				if polled.Gallery == nil {
					return nil, errors.New("backend returned empty gallery")
				}
				return polled.Gallery, nil
			case "failed":
				if polled.Error == "" {
					return nil, errors.New("backend job failed")
				}
				return nil, errors.New(polled.Error)
			}
		}
	}
}

func (c *GalleryBackendClient) postJob(ctx context.Context, bodyBytes []byte) (*BackendJob, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v1/jobs", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("连接图片后端失败: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("图片后端返回 %d: %s", resp.StatusCode, extractBackendError(raw))
	}

	var job BackendJob
	if err := json.Unmarshal(raw, &job); err != nil {
		return nil, fmt.Errorf("解析后端响应失败: %w", err)
	}
	return &job, nil
}

func (c *GalleryBackendClient) getJob(ctx context.Context, jobID string) (*BackendJob, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/jobs/"+jobID, nil)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("查询图片后端任务失败: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("图片后端状态 %d: %s", resp.StatusCode, extractBackendError(raw))
	}

	var job BackendJob
	if err := json.Unmarshal(raw, &job); err != nil {
		return nil, fmt.Errorf("解析后端任务状态失败: %w", err)
	}
	return &job, nil
}

func extractBackendError(raw []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &e); err == nil && e.Error != "" {
		return e.Error
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

func handleGalleryMessage(c tele.Context, text string) error {
	req, ok := ParseGalleryMessage(text)
	if !ok {
		return nil
	}
	if globalTelegraph == nil || globalGalleryBackend == nil {
		return c.Reply("画廊解析模块尚未初始化")
	}

	if !req.Refresh {
		if existing, found := globalTelegraph.GetGalleryRecord(req.RecordKey); found && len(existing.Pages) > 0 {
			msgText, menu := formatGalleryReply(existing, false, 0, true)
			return c.Reply(msgText, &tele.SendOptions{
				ParseMode:   tele.ModeMarkdownV2,
				ReplyMarkup: menu,
			})
		}
	}

	statusMsg, err := c.Bot().Reply(c.Message(), "正在提交画廊抓取任务...")
	if err != nil {
		return err
	}

	return executeGalleryPublish(c.Bot(), statusMsg, req)
}

func executeGalleryPublish(bot *tele.Bot, statusMsg *tele.Message, req *GalleryRequest) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	var lastEdit time.Time
	lastStatusText := ""
	updateStatus := func(text string) {
		if text == lastStatusText {
			return
		}
		if !lastEdit.IsZero() && time.Since(lastEdit) < 2500*time.Millisecond {
			return
		}
		lastStatusText = text
		lastEdit = time.Now()
		_, _ = bot.Edit(statusMsg, text)
	}

	gallery, err := globalGalleryBackend.FetchGallery(ctx, req, func(job BackendJob) {
		switch job.Status {
		case "pending", "fetching_meta":
			updateStatus("正在解析画廊元数据...")
		case "downloading":
			if job.TotalPages > 0 {
				if job.FailedPages > 0 {
					updateStatus(fmt.Sprintf("正在抓取画廊图片 (%d/%d, 失败 %d)...", job.DownloadedPages, job.TotalPages, job.FailedPages))
				} else {
					updateStatus(fmt.Sprintf("正在抓取画廊图片 (%d/%d)...", job.DownloadedPages, job.TotalPages))
				}
			} else {
				updateStatus("正在抓取画廊图片...")
			}
		}
	})
	if err != nil {
		log.Printf("gallery backend fetch failed (%s): %v", req.CanonicalURL, err)
		_, _ = bot.Edit(statusMsg, "❌ 抓取画廊失败: "+err.Error())
		return nil
	}

	var imageURLs []string
	failedPages := 0
	for _, img := range gallery.Images {
		if img.URL != "" && img.Error == "" {
			imageURLs = append(imageURLs, img.URL)
		} else {
			failedPages++
		}
	}
	if len(imageURLs) == 0 {
		_, _ = bot.Edit(statusMsg, "❌ 未获取到任何可用图片，请检查后端日志或稍后重试")
		return nil
	}

	_, _ = bot.Edit(statusMsg, fmt.Sprintf("图片抓取完成 (%d 张)，正在发布到 Telegraph...", len(imageURLs)))

	record, wasEdited, err := globalTelegraph.PublishOrUpdateGallery(ctx, TelegraphPublishInput{
		Key:        req.RecordKey,
		Source:     req.Source,
		OriginSite: req.OriginSite,
		GalleryID:  req.GalleryID,
		Token:      req.Token,
		SourceURL:  req.CanonicalURL,
		Title:      gallery.Title,
		TitleJPN:   gallery.TitleJPN,
		Category:   gallery.Category,
		Tags:       gallery.Tags,
		TotalPages: gallery.TotalPages,
		ImageURLs:  imageURLs,
		HideTags:   req.HideTags,
	})
	if err != nil {
		log.Printf("telegraph publish failed (%s): %v", req.CanonicalURL, err)
		_, _ = bot.Edit(statusMsg, "❌ 发布到 Telegraph 失败: "+err.Error())
		return nil
	}

	addStats(1, len(imageURLs))

	msgText, menu := formatGalleryReply(record, wasEdited, failedPages, false)
	_, err = bot.Edit(statusMsg, msgText, &tele.SendOptions{
		ParseMode:   tele.ModeMarkdownV2,
		ReplyMarkup: menu,
	})
	if err != nil && !strings.Contains(err.Error(), "message is not modified") {
		log.Printf("edit gallery final message failed: %v", err)
	}
	return nil
}

func HandleGalleryRefreshCallback(c tele.Context, recordKey string) error {
	if globalTelegraph == nil || globalGalleryBackend == nil {
		return c.Respond(&tele.CallbackResponse{Text: "画廊模块未初始化"})
	}
	existing, ok := globalTelegraph.GetGalleryRecord(recordKey)
	if !ok {
		return c.Respond(&tele.CallbackResponse{Text: "未找到该画廊记录"})
	}

	if _, loaded := galleryRefreshLocks.LoadOrStore(recordKey, struct{}{}); loaded {
		return c.Respond(&tele.CallbackResponse{Text: "该画廊正在更新中，请稍候..."})
	}

	_ = c.Respond(&tele.CallbackResponse{Text: "开始重新抓取并编辑更新 Telegraph..."})

	req := &GalleryRequest{
		Source:       existing.Source,
		OriginSite:   existing.OriginSite,
		GalleryID:    existing.GalleryID,
		Token:        existing.Token,
		CanonicalURL: existing.SourceURL,
		BaseKey:      existing.Key,
		RecordKey:    existing.Key,
		Refresh:      true,
	}
	if base, pageRaw, hasPages := strings.Cut(existing.Key, ":p"); hasPages {
		req.BaseKey = base
		req.PageRaw = pageRaw
		req.Pages = parseGalleryPagesUnbounded(pageRaw)
	}

	bot := c.Bot()
	msg := c.Message()
	go func() {
		defer galleryRefreshLocks.Delete(recordKey)
		_, _ = bot.Edit(msg, "正在重新抓取图片并原地更新 Telegraph 页面...")
		_ = executeGalleryPublish(bot, msg, req)
	}()
	return nil
}

//   - /tgedit <画廊链接或Telegraph链接> <新标题>
//   - /tgedit refresh <画廊链接或Telegraph链接>
func handleTelegraphEditCommand(c tele.Context) error {
	if globalTelegraph == nil || globalGalleryBackend == nil {
		return c.Reply("Telegraph 模块未初始化")
	}

	raw := strings.TrimSpace(c.Message().Payload)
	if raw == "" {
		return c.Reply("用法:\n• `/tgedit <画廊链接或Telegraph链接> <新标题>` — 修改已发布 Telegraph 页面标题\n• `/tgedit refresh <画廊链接或Telegraph链接>` — 重新抓取图片并原地更新 Telegraph 内容", tele.ModeMarkdownV2)
	}

	fields := strings.Fields(raw)
	if len(fields) < 2 {
		return c.Reply("参数不足，请提供目标链接和新标题（或 `refresh <链接>`）", tele.ModeMarkdownV2)
	}

	if strings.EqualFold(fields[0], "refresh") {
		target := fields[1]
		var req *GalleryRequest
		if parsed, ok := ParseGalleryMessage(target); ok {
			parsed.Refresh = true
			req = parsed
		} else if rec, _, ok := globalTelegraph.FindRecordByPathOrKey(target); ok {
			req = &GalleryRequest{
				Source:       rec.Source,
				OriginSite:   rec.OriginSite,
				GalleryID:    rec.GalleryID,
				Token:        rec.Token,
				CanonicalURL: rec.SourceURL,
				BaseKey:      rec.Key,
				RecordKey:    rec.Key,
				Refresh:      true,
			}
			if base, pageRaw, hasPages := strings.Cut(rec.Key, ":p"); hasPages {
				req.BaseKey = base
				req.PageRaw = pageRaw
				req.Pages = parseGalleryPagesUnbounded(pageRaw)
			}
		} else {
			return c.Reply("未找到对应的已发布画廊记录，请提供有效的画廊链接或 Telegraph 链接")
		}

		statusMsg, err := c.Bot().Reply(c.Message(), "正在重新抓取并编辑更新 Telegraph 页面...")
		if err != nil {
			return err
		}
		return executeGalleryPublish(c.Bot(), statusMsg, req)
	}

	target := fields[0]
	newTitle := strings.TrimSpace(strings.TrimPrefix(raw, target))
	lookupKey := target
	if parsed, ok := ParseGalleryMessage(target); ok {
		lookupKey = parsed.RecordKey
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	updated, err := globalTelegraph.EditGalleryTitle(ctx, lookupKey, newTitle)
	if err != nil {
		return c.Reply("❌ 二次编辑失败: " + err.Error())
	}

	msgText, menu := formatGalleryReply(updated, true, 0, false)
	return c.Reply(msgText, &tele.SendOptions{
		ParseMode:   tele.ModeMarkdownV2,
		ReplyMarkup: menu,
	})
}

func handleTelegraphAuthCommand(c tele.Context) error {
	if globalTelegraph == nil {
		return c.Reply("Telegraph 模块未初始化")
	}
	if !c.Message().Private() {
		return c.Reply("请在私聊中使用 /tgauth 指令")
	}
	if !isAdminUser(c.Sender().ID) {
		return c.Reply("未授权：请在 .env 中配置 ADMIN_IDS 为你的 Telegram 用户 ID 后再使用 /tgauth")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	acc, err := globalTelegraph.GetAccountInfo(ctx)
	if err != nil {
		return c.Reply("❌ 获取 Telegraph 账号信息失败: " + err.Error())
	}

	var b strings.Builder
	b.WriteString("*Telegraph 账号信息*\n")
	b.WriteString("• 名称: " + escapeMDV2(acc.ShortName) + "\n")
	b.WriteString(fmt.Sprintf("• 已发布页面数: %d\n", acc.PageCount))
	if acc.AuthURL != "" {
		b.WriteString(fmt.Sprintf("• [点击登录网页端二次编辑](%s)\n", escapeMDV2URL(acc.AuthURL)))
		b.WriteString("\n_注意: 登录链接等同于账号凭证，请勿转发给他人\\._")
	}
	return c.Reply(b.String(), &tele.SendOptions{
		ParseMode:             tele.ModeMarkdownV2,
		DisableWebPagePreview: true,
	})
}

func isAdminUser(userID int64) bool {
	raw := strings.TrimSpace(os.Getenv("ADMIN_IDS"))
	if raw == "" {
		return false
	}
	target := strconv.FormatInt(userID, 10)
	for _, part := range strings.Split(raw, ",") {
		if strings.TrimSpace(part) == target {
			return true
		}
	}
	return false
}

func formatGalleryReply(rec TelegraphGalleryRecord, wasEdited bool, failedPages int, fromCache bool) (string, *tele.ReplyMarkup) {
	var lines []string

	title := rec.Title
	if title == "" {
		title = rec.Key
	}
	lines = append(lines, "*"+escapeMDV2(title)+"*")
	if rec.TitleJPN != "" && rec.TitleJPN != rec.Title {
		lines = append(lines, "_"+escapeMDV2(rec.TitleJPN)+"_")
	}

	siteLabel := rec.OriginSite
	if siteLabel == "" {
		siteLabel = rec.Source
	}
	meta := fmt.Sprintf("来源: %s \\| 页数: %d", escapeMDV2(siteLabel), rec.TotalPages)
	if rec.Category != "" {
		meta += " \\| 分类: " + escapeMDV2(rec.Category)
	}
	lines = append(lines, meta)

	if len(rec.Tags) > 0 {
		maxTags := min(12, len(rec.Tags))
		tagSummary := strings.Join(rec.Tags[:maxTags], ", ")
		if len(rec.Tags) > maxTags {
			tagSummary += fmt.Sprintf(" (+%d)", len(rec.Tags)-maxTags)
		}
		lines = append(lines, "标签: "+escapeMDV2(tagSummary))
	}

	lines = append(lines, "")
	if len(rec.Pages) == 1 {
		u := rec.Pages[0].URL
		lines = append(lines, fmt.Sprintf("📖 [Telegraph 在线阅读](%s)", escapeMDV2URL(u)))
	} else {
		lines = append(lines, fmt.Sprintf("📖 *Telegraph 分卷阅读* \\(共 %d 卷\\):", len(rec.Pages)))
		for _, p := range rec.Pages {
			lines = append(lines, fmt.Sprintf("• [Part %d/%d \\(%d 页\\)](%s)", p.Part, p.TotalParts, p.ImageCount, escapeMDV2URL(p.URL)))
		}
	}

	if wasEdited {
		lines = append(lines, "\n_✅ 已使用持久化 access\\_token 原地编辑更新 Telegraph 页面_")
	} else if fromCache {
		lines = append(lines, "\n_⚡ 命中已发布的 Telegraph 缓存，可点击下方按钮重新抓取并二次编辑_")
	}
	if failedPages > 0 {
		lines = append(lines, fmt.Sprintf("_⚠️ 有 %d 页抓取失败，可稍后点击更新重试_", failedPages))
	}

	menu := &tele.ReplyMarkup{}
	var row1 []tele.Btn
	if len(rec.Pages) > 0 {
		row1 = append(row1, menu.URL("📖 打开 Telegraph", rec.Pages[0].URL))
	}
	if rec.SourceURL != "" {
		row1 = append(row1, menu.URL("🔗 原画廊", rec.SourceURL))
	}

	var rows []tele.Row
	if len(row1) > 0 {
		rows = append(rows, menu.Row(row1...))
	}
	cbData := "gh:r:" + rec.Key
	if len(cbData) <= 64 {
		rows = append(rows, menu.Row(menu.Data("🔄 重新抓取并更新", cbData)))
	}
	if len(rows) > 0 {
		menu.Inline(rows...)
	}

	return strings.Join(lines, "\n"), menu
}

func escapeMDV2URL(u string) string {
	u = strings.ReplaceAll(u, "\\", "\\\\")
	u = strings.ReplaceAll(u, ")", "\\)")
	return u
}
