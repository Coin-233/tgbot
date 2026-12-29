package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultTelegraphAPIBase      = "https://api.telegra.ph"
	defaultTelegraphStorePath    = "telegraph_store.json"
	defaultTelegraphMaxImages    = 80
	telegraphMaxContentJSONBytes = 56 * 1024
)

type TelegraphNode struct {
	Text     string            `json:"-"`
	Tag      string            `json:"tag,omitempty"`
	Attrs    map[string]string `json:"attrs,omitempty"`
	Children []TelegraphNode   `json:"children,omitempty"`
}

func (n TelegraphNode) MarshalJSON() ([]byte, error) {
	if n.Tag == "" {
		return json.Marshal(n.Text)
	}
	type elementNode struct {
		Tag      string            `json:"tag"`
		Attrs    map[string]string `json:"attrs,omitempty"`
		Children []TelegraphNode   `json:"children,omitempty"`
	}
	return json.Marshal(elementNode{
		Tag:      n.Tag,
		Attrs:    n.Attrs,
		Children: n.Children,
	})
}

func tgText(s string) TelegraphNode {
	return TelegraphNode{Text: s}
}

func tgElem(tag string, attrs map[string]string, children ...TelegraphNode) TelegraphNode {
	return TelegraphNode{
		Tag:      tag,
		Attrs:    attrs,
		Children: children,
	}
}

type TelegraphAccount struct {
	ShortName   string `json:"short_name"`
	AuthorName  string `json:"author_name,omitempty"`
	AuthorURL   string `json:"author_url,omitempty"`
	AccessToken string `json:"access_token"`
	AuthURL     string `json:"auth_url,omitempty"`
	PageCount   int    `json:"page_count,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
}

type TelegraphPageRecord struct {
	Part        int    `json:"part"`
	TotalParts  int    `json:"total_parts"`
	Path        string `json:"path"`
	URL         string `json:"url"`
	Title       string `json:"title"`
	ImageCount  int    `json:"image_count"`
	AccessToken string `json:"access_token"`
}

type TelegraphGalleryRecord struct {
	Key        string                `json:"key"`
	Source     string                `json:"source"`
	OriginSite string                `json:"origin_site,omitempty"`
	GalleryID  string                `json:"gallery_id"`
	Token      string                `json:"token,omitempty"`
	SourceURL  string                `json:"source_url"`
	Title      string                `json:"title"`
	TitleJPN   string                `json:"title_jpn,omitempty"`
	Category   string                `json:"category,omitempty"`
	Tags       []string              `json:"tags,omitempty"`
	TotalPages int                   `json:"total_pages"`
	Pages      []TelegraphPageRecord `json:"pages"`
	CreatedAt  string                `json:"created_at"`
	UpdatedAt  string                `json:"updated_at"`
}

type TelegraphStoreData struct {
	Account   *TelegraphAccount                 `json:"account,omitempty"`
	Galleries map[string]TelegraphGalleryRecord `json:"galleries"`
}

type TelegraphPublishInput struct {
	Key        string
	Source     string
	OriginSite string
	GalleryID  string
	Token      string
	SourceURL  string
	Title      string
	TitleJPN   string
	Category   string
	Tags       []string
	TotalPages int
	ImageURLs  []string
	HideTags   bool
}

type TelegraphManager struct {
	apiBase          string
	storePath        string
	shortName        string
	authorName       string
	authorURL        string
	maxImagesPerPage int
	client           *http.Client

	mu   sync.RWMutex
	data TelegraphStoreData
}

var globalTelegraph *TelegraphManager

func initTelegraph() {
	storePath := strings.TrimSpace(os.Getenv("TELEGRAPH_STORE_PATH"))
	if storePath == "" {
		storePath = defaultTelegraphStorePath
	}
	apiBase := strings.TrimRight(strings.TrimSpace(os.Getenv("TELEGRAPH_API_BASE")), "/")
	if apiBase == "" {
		apiBase = defaultTelegraphAPIBase
	}
	shortName := strings.TrimSpace(os.Getenv("TELEGRAPH_SHORT_NAME"))
	if shortName == "" {
		shortName = "tgbot"
	}
	authorName := strings.TrimSpace(os.Getenv("TELEGRAPH_AUTHOR_NAME"))
	if authorName == "" {
		authorName = shortName
	}
	authorURL := strings.TrimSpace(os.Getenv("TELEGRAPH_AUTHOR_URL"))

	maxImgs := defaultTelegraphMaxImages
	if raw := strings.TrimSpace(os.Getenv("TELEGRAPH_MAX_IMAGES_PER_PAGE")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			maxImgs = n
		}
	}

	mgr := NewTelegraphManager(TelegraphManagerConfig{
		APIBase:          apiBase,
		StorePath:        storePath,
		ShortName:        shortName,
		AuthorName:       authorName,
		AuthorURL:        authorURL,
		EnvAccessToken:   strings.TrimSpace(os.Getenv("TELEGRAPH_ACCESS_TOKEN")),
		MaxImagesPerPage: maxImgs,
		Client:           slowHTTPClient,
	})
	globalTelegraph = mgr
}

type TelegraphManagerConfig struct {
	APIBase          string
	StorePath        string
	ShortName        string
	AuthorName       string
	AuthorURL        string
	EnvAccessToken   string
	MaxImagesPerPage int
	Client           *http.Client
}

func NewTelegraphManager(cfg TelegraphManagerConfig) *TelegraphManager {
	if cfg.APIBase == "" {
		cfg.APIBase = defaultTelegraphAPIBase
	}
	if cfg.StorePath == "" {
		cfg.StorePath = defaultTelegraphStorePath
	}
	if cfg.ShortName == "" {
		cfg.ShortName = "tgbot"
	}
	if cfg.AuthorName == "" {
		cfg.AuthorName = cfg.ShortName
	}
	if cfg.MaxImagesPerPage <= 0 {
		cfg.MaxImagesPerPage = defaultTelegraphMaxImages
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 30 * time.Second}
	}

	m := &TelegraphManager{
		apiBase:          strings.TrimRight(cfg.APIBase, "/"),
		storePath:        cfg.StorePath,
		shortName:        cfg.ShortName,
		authorName:       cfg.AuthorName,
		authorURL:        cfg.AuthorURL,
		maxImagesPerPage: cfg.MaxImagesPerPage,
		client:           cfg.Client,
		data: TelegraphStoreData{
			Galleries: make(map[string]TelegraphGalleryRecord),
		},
	}

	m.loadStore()

	if cfg.EnvAccessToken != "" {
		m.mu.Lock()
		if m.data.Account == nil || m.data.Account.AccessToken != cfg.EnvAccessToken {
			m.data.Account = &TelegraphAccount{
				ShortName:   m.shortName,
				AuthorName:  m.authorName,
				AuthorURL:   m.authorURL,
				AccessToken: cfg.EnvAccessToken,
				CreatedAt:   time.Now().UTC().Format(time.RFC3339),
			}
			if err := m.saveStoreLocked(); err != nil {
				log.Printf("persist seeded telegraph token failed: %v", err)
			}
		}
		m.mu.Unlock()
	}

	return m
}

func (m *TelegraphManager) loadStore() {
	raw, err := os.ReadFile(m.storePath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("read telegraph store %s failed: %v", m.storePath, err)
		}
		return
	}
	var loaded TelegraphStoreData
	if err := json.Unmarshal(raw, &loaded); err != nil {
		log.Printf("parse telegraph store %s failed: %v", m.storePath, err)
		return
	}
	if loaded.Galleries == nil {
		loaded.Galleries = make(map[string]TelegraphGalleryRecord)
	}
	m.mu.Lock()
	m.data = loaded
	m.mu.Unlock()
}

func (m *TelegraphManager) saveStoreLocked() error {
	raw, err := json.MarshalIndent(m.data, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal telegraph store: %w", err)
	}
	dir := filepath.Dir(m.storePath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create telegraph store dir: %w", err)
		}
	}
	tmp, err := os.CreateTemp(dir, ".telegraph-store-*")
	if err != nil {
		return fmt.Errorf("create temp telegraph store: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpName, m.storePath)
}

func (m *TelegraphManager) EnsureAccount(ctx context.Context) (TelegraphAccount, error) {
	m.mu.RLock()
	if m.data.Account != nil && m.data.Account.AccessToken != "" {
		acc := *m.data.Account
		m.mu.RUnlock()
		return acc, nil
	}
	m.mu.RUnlock()

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data.Account != nil && m.data.Account.AccessToken != "" {
		return *m.data.Account, nil
	}

	form := url.Values{}
	form.Set("short_name", truncateRunes(m.shortName, 32))
	if m.authorName != "" {
		form.Set("author_name", truncateRunes(m.authorName, 128))
	}
	if m.authorURL != "" {
		form.Set("author_url", m.authorURL)
	}

	var result struct {
		ShortName   string `json:"short_name"`
		AuthorName  string `json:"author_name"`
		AuthorURL   string `json:"author_url"`
		AccessToken string `json:"access_token"`
		AuthURL     string `json:"auth_url"`
	}
	if err := m.callAPI(ctx, "createAccount", form, &result); err != nil {
		return TelegraphAccount{}, fmt.Errorf("createAccount: %w", err)
	}
	if result.AccessToken == "" {
		return TelegraphAccount{}, errors.New("createAccount returned empty access_token")
	}

	acc := &TelegraphAccount{
		ShortName:   result.ShortName,
		AuthorName:  result.AuthorName,
		AuthorURL:   result.AuthorURL,
		AccessToken: result.AccessToken,
		AuthURL:     result.AuthURL,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	m.data.Account = acc
	if err := m.saveStoreLocked(); err != nil {
		return TelegraphAccount{}, fmt.Errorf("save telegraph access_token: %w", err)
	}
	return *acc, nil
}

func (m *TelegraphManager) GetAccountInfo(ctx context.Context) (TelegraphAccount, error) {
	acc, err := m.EnsureAccount(ctx)
	if err != nil {
		return TelegraphAccount{}, err
	}

	form := url.Values{}
	form.Set("access_token", acc.AccessToken)
	form.Set("fields", `["short_name","author_name","author_url","auth_url","page_count"]`)

	var result struct {
		ShortName  string `json:"short_name"`
		AuthorName string `json:"author_name"`
		AuthorURL  string `json:"author_url"`
		AuthURL    string `json:"auth_url"`
		PageCount  int    `json:"page_count"`
	}
	if err := m.callAPI(ctx, "getAccountInfo", form, &result); err != nil {
		return TelegraphAccount{}, fmt.Errorf("getAccountInfo: %w", err)
	}

	m.mu.Lock()
	if m.data.Account != nil {
		m.data.Account.ShortName = result.ShortName
		m.data.Account.AuthorName = result.AuthorName
		m.data.Account.AuthorURL = result.AuthorURL
		m.data.Account.AuthURL = result.AuthURL
		m.data.Account.PageCount = result.PageCount
		_ = m.saveStoreLocked()
		acc = *m.data.Account
	}
	m.mu.Unlock()
	return acc, nil
}

func (m *TelegraphManager) GetGalleryRecord(key string) (TelegraphGalleryRecord, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec, ok := m.data.Galleries[key]
	if !ok {
		return TelegraphGalleryRecord{}, false
	}
	rec.Pages = append([]TelegraphPageRecord(nil), rec.Pages...)
	rec.Tags = append([]string(nil), rec.Tags...)
	return rec, true
}

func (m *TelegraphManager) FindRecordByPathOrKey(target string) (TelegraphGalleryRecord, int, bool) {
	target = strings.TrimSpace(target)
	if target == "" {
		return TelegraphGalleryRecord{}, -1, false
	}
	normalizedPath := extractTelegraphPath(target)

	m.mu.RLock()
	defer m.mu.RUnlock()
	if rec, ok := m.data.Galleries[target]; ok {
		rec.Pages = append([]TelegraphPageRecord(nil), rec.Pages...)
		rec.Tags = append([]string(nil), rec.Tags...)
		return rec, 0, true
	}
	for _, rec := range m.data.Galleries {
		for idx, p := range rec.Pages {
			if p.Path == target || p.Path == normalizedPath || p.URL == target {
				cp := rec
				cp.Pages = append([]TelegraphPageRecord(nil), rec.Pages...)
				cp.Tags = append([]string(nil), rec.Tags...)
				return cp, idx, true
			}
		}
	}
	return TelegraphGalleryRecord{}, -1, false
}

func (m *TelegraphManager) PublishOrUpdateGallery(ctx context.Context, input TelegraphPublishInput) (TelegraphGalleryRecord, bool, error) {
	if len(input.ImageURLs) == 0 {
		return TelegraphGalleryRecord{}, false, errors.New("no images to publish")
	}

	acc, err := m.EnsureAccount(ctx)
	if err != nil {
		return TelegraphGalleryRecord{}, false, err
	}

	existing, hasExisting := m.GetGalleryRecord(input.Key)
	chunks := m.splitImageChunks(input)
	totalParts := len(chunks)

	baseTitle := strings.TrimSpace(input.Title)
	if baseTitle == "" {
		baseTitle = strings.TrimSpace(input.TitleJPN)
	}
	if baseTitle == "" {
		baseTitle = input.Key
	}

	pages := make([]TelegraphPageRecord, totalParts)
	editedAny := false

	for i, chunk := range chunks {
		partNum := i + 1
		pageTitle := formatTelegraphPartTitle(baseTitle, partNum, totalParts)
		nodes := buildGalleryTelegraphNodes(input, chunk, partNum, totalParts, nil)

		if hasExisting && i < len(existing.Pages) && existing.Pages[i].Path != "" {
			oldPage := existing.Pages[i]
			token := oldPage.AccessToken
			if token == "" {
				token = acc.AccessToken
			}
			edited, err := m.editPage(ctx, token, oldPage.Path, pageTitle, nodes)
			if err != nil {
				return TelegraphGalleryRecord{}, false, fmt.Errorf("editPage part %d (%s): %w", partNum, oldPage.Path, err)
			}
			editedAny = true
			pages[i] = TelegraphPageRecord{
				Part:        partNum,
				TotalParts:  totalParts,
				Path:        edited.Path,
				URL:         edited.URL,
				Title:       pageTitle,
				ImageCount:  len(chunk),
				AccessToken: token,
			}
		} else {
			created, err := m.createPage(ctx, acc.AccessToken, pageTitle, nodes)
			if err != nil {
				return TelegraphGalleryRecord{}, false, fmt.Errorf("createPage part %d: %w", partNum, err)
			}
			pages[i] = TelegraphPageRecord{
				Part:        partNum,
				TotalParts:  totalParts,
				Path:        created.Path,
				URL:         created.URL,
				Title:       pageTitle,
				ImageCount:  len(chunk),
				AccessToken: acc.AccessToken,
			}
		}
	}

	if totalParts > 1 {
		for i, chunk := range chunks {
			partNum := i + 1
			pageTitle := formatTelegraphPartTitle(baseTitle, partNum, totalParts)
			nodes := buildGalleryTelegraphNodes(input, chunk, partNum, totalParts, pages)
			if _, err := m.editPage(ctx, pages[i].AccessToken, pages[i].Path, pageTitle, nodes); err != nil {
				log.Printf("telegraph cross-link update part %d (%s) failed: %v", partNum, pages[i].Path, err)
			}
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	createdAt := now
	if hasExisting && existing.CreatedAt != "" {
		createdAt = existing.CreatedAt
	}

	record := TelegraphGalleryRecord{
		Key:        input.Key,
		Source:     input.Source,
		OriginSite: input.OriginSite,
		GalleryID:  input.GalleryID,
		Token:      input.Token,
		SourceURL:  input.SourceURL,
		Title:      baseTitle,
		TitleJPN:   input.TitleJPN,
		Category:   input.Category,
		Tags:       append([]string(nil), input.Tags...),
		TotalPages: input.TotalPages,
		Pages:      pages,
		CreatedAt:  createdAt,
		UpdatedAt:  now,
	}

	m.mu.Lock()
	m.data.Galleries[input.Key] = record
	saveErr := m.saveStoreLocked()
	m.mu.Unlock()
	if saveErr != nil {
		return record, editedAny, fmt.Errorf("save telegraph gallery record: %w", saveErr)
	}
	return record, editedAny, nil
}

func (m *TelegraphManager) EditGalleryTitle(ctx context.Context, target string, newTitle string) (TelegraphGalleryRecord, error) {
	newTitle = strings.TrimSpace(newTitle)
	if newTitle == "" {
		return TelegraphGalleryRecord{}, errors.New("新标题不能为空")
	}

	rec, _, ok := m.FindRecordByPathOrKey(target)
	if !ok || len(rec.Pages) == 0 {
		return TelegraphGalleryRecord{}, errors.New("未找到对应的已发布 Telegraph 记录")
	}

	acc, err := m.EnsureAccount(ctx)
	if err != nil {
		return TelegraphGalleryRecord{}, err
	}

	totalParts := len(rec.Pages)
	for i := range rec.Pages {
		p := &rec.Pages[i]
		token := p.AccessToken
		if token == "" {
			token = acc.AccessToken
		}
		existingContent, err := m.getPageRawContent(ctx, p.Path)
		if err != nil {
			return TelegraphGalleryRecord{}, fmt.Errorf("获取原页面 %s 内容失败: %w", p.Path, err)
		}
		partTitle := formatTelegraphPartTitle(newTitle, i+1, totalParts)
		edited, err := m.editPageRaw(ctx, token, p.Path, partTitle, existingContent)
		if err != nil {
			return TelegraphGalleryRecord{}, fmt.Errorf("编辑页面 %s 失败: %w", p.Path, err)
		}
		p.Title = partTitle
		p.URL = edited.URL
		p.AccessToken = token
	}

	rec.Title = newTitle
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	m.mu.Lock()
	m.data.Galleries[rec.Key] = rec
	saveErr := m.saveStoreLocked()
	m.mu.Unlock()
	if saveErr != nil {
		return rec, fmt.Errorf("保存更新后的记录失败: %w", saveErr)
	}
	return rec, nil
}

type telegraphPageResult struct {
	Path  string `json:"path"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

func (m *TelegraphManager) createPage(ctx context.Context, accessToken, title string, content []TelegraphNode) (telegraphPageResult, error) {
	contentJSON, err := json.Marshal(content)
	if err != nil {
		return telegraphPageResult{}, err
	}
	form := url.Values{}
	form.Set("access_token", accessToken)
	form.Set("title", title)
	if m.authorName != "" {
		form.Set("author_name", truncateRunes(m.authorName, 128))
	}
	if m.authorURL != "" {
		form.Set("author_url", m.authorURL)
	}
	form.Set("content", string(contentJSON))
	form.Set("return_content", "false")

	var res telegraphPageResult
	if err := m.callAPI(ctx, "createPage", form, &res); err != nil {
		return telegraphPageResult{}, err
	}
	return res, nil
}

func (m *TelegraphManager) editPage(ctx context.Context, accessToken, path, title string, content []TelegraphNode) (telegraphPageResult, error) {
	contentJSON, err := json.Marshal(content)
	if err != nil {
		return telegraphPageResult{}, err
	}
	return m.editPageRaw(ctx, accessToken, path, title, string(contentJSON))
}

func (m *TelegraphManager) editPageRaw(ctx context.Context, accessToken, path, title, rawContentJSON string) (telegraphPageResult, error) {
	form := url.Values{}
	form.Set("access_token", accessToken)
	form.Set("title", title)
	if m.authorName != "" {
		form.Set("author_name", truncateRunes(m.authorName, 128))
	}
	if m.authorURL != "" {
		form.Set("author_url", m.authorURL)
	}
	form.Set("content", rawContentJSON)
	form.Set("return_content", "false")

	var res telegraphPageResult
	if err := m.callAPI(ctx, "editPage/"+url.PathEscape(path), form, &res); err != nil {
		return telegraphPageResult{}, err
	}
	return res, nil
}

func (m *TelegraphManager) getPageRawContent(ctx context.Context, path string) (string, error) {
	form := url.Values{}
	form.Set("return_content", "true")
	var res struct {
		Content json.RawMessage `json:"content"`
	}
	if err := m.callAPI(ctx, "getPage/"+url.PathEscape(path), form, &res); err != nil {
		return "", err
	}
	if len(res.Content) == 0 {
		return "[]", nil
	}
	return string(res.Content), nil
}

func (m *TelegraphManager) callAPI(ctx context.Context, method string, form url.Values, out any) error {
	endpoint := m.apiBase + "/" + strings.TrimPrefix(method, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "tgbot/1.0")

	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("telegraph HTTP %d", resp.StatusCode)
	}

	var envelope struct {
		OK     bool            `json:"ok"`
		Error  string          `json:"error"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return fmt.Errorf("decode telegraph response: %w", err)
	}
	if !envelope.OK {
		if envelope.Error == "" {
			envelope.Error = "unknown telegraph error"
		}
		return errors.New(envelope.Error)
	}
	if out != nil && len(envelope.Result) > 0 {
		if err := json.Unmarshal(envelope.Result, out); err != nil {
			return fmt.Errorf("decode telegraph result: %w", err)
		}
	}
	return nil
}

func (m *TelegraphManager) splitImageChunks(input TelegraphPublishInput) [][]string {
	var chunks [][]string
	var current []string

	headerBudget := 8 * 1024
	if !input.HideTags && len(input.Tags) > 0 {
		tagLen := 0
		for _, t := range input.Tags {
			tagLen += len(t) + 4
		}
		if tagLen > 4096 {
			tagLen = 4096
		}
		headerBudget += tagLen
	}
	maxPayload := telegraphMaxContentJSONBytes - headerBudget
	if maxPayload < 16*1024 {
		maxPayload = 16 * 1024
	}

	currentBytes := 0
	for _, imgURL := range input.ImageURLs {
		nodeBytes := len(imgURL) + 40
		if len(current) > 0 && (len(current) >= m.maxImagesPerPage || currentBytes+nodeBytes > maxPayload) {
			chunks = append(chunks, current)
			current = nil
			currentBytes = 0
		}
		current = append(current, imgURL)
		currentBytes += nodeBytes
	}
	if len(current) > 0 {
		chunks = append(chunks, current)
	}
	return chunks
}

func buildGalleryTelegraphNodes(input TelegraphPublishInput, imageURLs []string, partNum, totalParts int, allPages []TelegraphPageRecord) []TelegraphNode {
	var nodes []TelegraphNode

	if input.TitleJPN != "" && input.TitleJPN != input.Title {
		nodes = append(nodes, tgElem("p", nil, tgElem("em", nil, tgText(input.TitleJPN))))
	}

	var metaParts []TelegraphNode
	if input.SourceURL != "" {
		metaParts = append(metaParts,
			tgText("来源: "),
			tgElem("a", map[string]string{"href": input.SourceURL}, tgText(input.SourceURL)),
		)
	}
	if input.Category != "" {
		if len(metaParts) > 0 {
			metaParts = append(metaParts, tgText(" | "))
		}
		metaParts = append(metaParts, tgText("分类: "+input.Category))
	}
	if input.TotalPages > 0 {
		if len(metaParts) > 0 {
			metaParts = append(metaParts, tgText(" | "))
		}
		if totalParts > 1 {
			metaParts = append(metaParts, tgText(fmt.Sprintf("总页数: %d (Part %d/%d)", input.TotalPages, partNum, totalParts)))
		} else {
			metaParts = append(metaParts, tgText(fmt.Sprintf("总页数: %d", input.TotalPages)))
		}
	}
	if len(metaParts) > 0 {
		nodes = append(nodes, tgElem("p", nil, metaParts...))
	}

	if !input.HideTags && len(input.Tags) > 0 {
		tagLine := strings.Join(input.Tags, ", ")
		tagLine = truncateRunes(tagLine, 1200)
		nodes = append(nodes, tgElem("p", nil, tgElem("strong", nil, tgText("Tags: ")), tgText(tagLine)))
	}

	if totalParts > 1 && len(allPages) == totalParts {
		nodes = append(nodes, buildPartNavNode(partNum, allPages))
	}

	nodes = append(nodes, tgElem("hr", nil))

	for _, imgURL := range imageURLs {
		nodes = append(nodes, tgElem("img", map[string]string{"src": imgURL}))
	}

	if totalParts > 1 && len(allPages) == totalParts {
		nodes = append(nodes, tgElem("hr", nil))
		nodes = append(nodes, buildPartNavNode(partNum, allPages))
	}

	return nodes
}

func buildPartNavNode(currentPart int, allPages []TelegraphPageRecord) TelegraphNode {
	var children []TelegraphNode
	if currentPart > 1 {
		prev := allPages[currentPart-2]
		children = append(children, tgElem("a", map[string]string{"href": prev.URL}, tgText("⬅️ 上一部分")))
	}
	for _, p := range allPages {
		if len(children) > 0 {
			children = append(children, tgText("  |  "))
		}
		label := fmt.Sprintf("P%d", p.Part)
		if p.Part == currentPart {
			children = append(children, tgElem("strong", nil, tgText("["+label+"]")))
		} else {
			children = append(children, tgElem("a", map[string]string{"href": p.URL}, tgText(label)))
		}
	}
	if currentPart < len(allPages) {
		next := allPages[currentPart]
		children = append(children, tgText("  |  "))
		children = append(children, tgElem("a", map[string]string{"href": next.URL}, tgText("下一部分 ➡️")))
	}
	return tgElem("p", nil, children...)
}

func formatTelegraphPartTitle(baseTitle string, part, totalParts int) string {
	baseTitle = strings.TrimSpace(baseTitle)
	if baseTitle == "" {
		baseTitle = "Gallery"
	}
	if totalParts <= 1 {
		return truncateRunes(baseTitle, 250)
	}
	suffix := fmt.Sprintf(" (%d/%d)", part, totalParts)
	return truncateRunes(baseTitle, 250-len([]rune(suffix))) + suffix
}

func extractTelegraphPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if u, err := url.Parse(raw); err == nil && (strings.Contains(u.Host, "telegra.ph") || strings.Contains(u.Host, "graph.org")) {
		return strings.Trim(u.Path, "/")
	}
	return strings.Trim(raw, "/")
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-1]) + "…"
}
