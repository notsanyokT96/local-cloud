package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	googleAuthEndpoint  = "https://accounts.google.com/o/oauth2/v2/auth"
	googleTokenEndpoint = "https://oauth2.googleapis.com/token"
	googleDriveAPIBase  = "https://www.googleapis.com/drive/v3"
	googleUploadAPIBase = "https://www.googleapis.com/upload/drive/v3"
	googleDriveScope    = "https://www.googleapis.com/auth/drive"
	googleFolderMime    = "application/vnd.google-apps.folder"
)

type GoogleOAuthConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURI  string
}

type GoogleTokenRecord struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenType    string    `json:"token_type"`
	Expiry       time.Time `json:"expiry"`
	Email        string    `json:"email"`
	DisplayName  string    `json:"display_name"`
	RootID       string    `json:"root_id"`
}

type GoogleAccountStatus struct {
	Configured  bool   `json:"configured"`
	Connected   bool   `json:"connected"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	QuotaUsed   string `json:"quota_used"`
	QuotaLimit  string `json:"quota_limit"`
	RedirectURI string `json:"redirect_uri"`
	CredsPath   string `json:"creds_path"`
}

type DriveFile struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	MimeType     string   `json:"mimeType"`
	Size         string   `json:"size"`
	ModifiedTime string   `json:"modifiedTime"`
	Parents      []string `json:"parents"`
	Trashed      bool     `json:"trashed"`
}

type oauthPendingState struct {
	Username  string
	ReturnURL string
	ExpiresAt time.Time
}

type GoogleDriveManager struct {
	mu          sync.Mutex
	credsPath   string
	tokensDir   string
	redirectURI string
	cfg         *GoogleOAuthConfig
	tokens      map[string]*GoogleTokenRecord
	states      map[string]oauthPendingState
	httpClient  *http.Client
}

func NewGoogleDriveManager(credsPath, tokensDir, redirectURI string) *GoogleDriveManager {
	mgr := &GoogleDriveManager{
		credsPath:   credsPath,
		tokensDir:   tokensDir,
		redirectURI: redirectURI,
		tokens:      make(map[string]*GoogleTokenRecord),
		states:      make(map[string]oauthPendingState),
		httpClient:  &http.Client{Timeout: 0},
	}
	_ = mgr.ReloadConfig()
	return mgr
}

func (m *GoogleDriveManager) ReloadConfig() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, err := loadGoogleOAuthConfig(m.credsPath, m.redirectURI)
	if err != nil {
		m.cfg = nil
		return err
	}
	m.cfg = cfg
	return nil
}

func loadGoogleOAuthConfig(credsPath, defaultRedirect string) (*GoogleOAuthConfig, error) {
	envID := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID"))
	envSecret := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_SECRET"))
	if envID != "" && envSecret != "" {
		redir := strings.TrimSpace(os.Getenv("GOOGLE_REDIRECT_URI"))
		if redir == "" {
			redir = defaultRedirect
		}
		return &GoogleOAuthConfig{
			ClientID:     envID,
			ClientSecret: envSecret,
			RedirectURI:  redir,
		}, nil
	}

	resolved := credsPath
	if _, err := os.Stat(resolved); err != nil {
		if exe, eErr := os.Executable(); eErr == nil {
			cand := filepath.Join(filepath.Dir(exe), credsPath)
			if _, cErr := os.Stat(cand); cErr == nil {
				resolved = cand
			}
		}
	}

	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, err
	}

	type rawBlock struct {
		ClientID     string   `json:"client_id"`
		ClientSecret string   `json:"client_secret"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	var parsed struct {
		Web          *rawBlock `json:"web"`
		Installed    *rawBlock `json:"installed"`
		ClientID     string    `json:"client_id"`
		ClientSecret string    `json:"client_secret"`
		RedirectURI  string    `json:"redirect_uri"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("некорректный JSON в %s: %w", resolved, err)
	}

	var cid, csec, redir string
	if parsed.Web != nil {
		cid = strings.TrimSpace(parsed.Web.ClientID)
		csec = strings.TrimSpace(parsed.Web.ClientSecret)
		for _, u := range parsed.Web.RedirectURIs {
			if strings.Contains(u, "/oauth/callback") {
				redir = strings.TrimSpace(u)
				break
			}
		}
	} else if parsed.Installed != nil {
		cid = strings.TrimSpace(parsed.Installed.ClientID)
		csec = strings.TrimSpace(parsed.Installed.ClientSecret)
	} else {
		cid = strings.TrimSpace(parsed.ClientID)
		csec = strings.TrimSpace(parsed.ClientSecret)
		redir = strings.TrimSpace(parsed.RedirectURI)
	}

	if cid == "" || csec == "" {
		return nil, errors.New("в credentials.json отсутствуют client_id или client_secret")
	}
	if redir == "" {
		redir = defaultRedirect
	}
	return &GoogleOAuthConfig{
		ClientID:     cid,
		ClientSecret: csec,
		RedirectURI:  redir,
	}, nil
}

func (m *GoogleDriveManager) getConfig() (*GoogleOAuthConfig, error) {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	if cfg != nil {
		return cfg, nil
	}
	if err := m.ReloadConfig(); err != nil {
		return nil, errors.New("не найден файл credentials.json для Google OAuth")
	}
	m.mu.Lock()
	cfg = m.cfg
	m.mu.Unlock()
	if cfg == nil {
		return nil, errors.New("не найден файл credentials.json для Google OAuth")
	}
	return cfg, nil
}

func (m *GoogleDriveManager) IsConfigured() bool {
	_, err := m.getConfig()
	return err == nil
}

func (m *GoogleDriveManager) tokenPath(username string) string {
	safe := strings.ToLower(strings.TrimSpace(username))
	var sb strings.Builder
	for _, r := range safe {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r >= 'а' && r <= 'я') || r == 'ё' || r == '_' || r == '-' {
			sb.WriteRune(r)
		}
	}
	name := sb.String()
	if name == "" {
		name = "user"
	}
	return filepath.Join(m.tokensDir, name+".json")
}

func (m *GoogleDriveManager) loadToken(username string) (*GoogleTokenRecord, error) {
	key := strings.ToLower(strings.TrimSpace(username))
	m.mu.Lock()
	if tok, ok := m.tokens[key]; ok {
		cp := *tok
		m.mu.Unlock()
		return &cp, nil
	}
	m.mu.Unlock()

	p := m.tokenPath(key)
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var tok GoogleTokenRecord
	if err := json.Unmarshal(data, &tok); err != nil {
		return nil, err
	}
	if tok.AccessToken == "" && tok.RefreshToken == "" {
		return nil, errors.New("пустой токен Google")
	}

	m.mu.Lock()
	m.tokens[key] = &tok
	cp := tok
	m.mu.Unlock()
	return &cp, nil
}

func (m *GoogleDriveManager) saveToken(username string, tok *GoogleTokenRecord) error {
	key := strings.ToLower(strings.TrimSpace(username))
	if err := os.MkdirAll(m.tokensDir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(tok, "", "  ")
	if err != nil {
		return err
	}
	p := m.tokenPath(key)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	m.mu.Lock()
	cp := *tok
	m.tokens[key] = &cp
	m.mu.Unlock()
	return nil
}

func (m *GoogleDriveManager) Disconnect(username string) error {
	key := strings.ToLower(strings.TrimSpace(username))
	m.mu.Lock()
	delete(m.tokens, key)
	m.mu.Unlock()
	err := os.Remove(m.tokenPath(key))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (m *GoogleDriveManager) IsConnected(username string) bool {
	_, err := m.loadToken(username)
	return err == nil
}

func (m *GoogleDriveManager) StartAuthURL(username, returnURL string) (string, error) {
	cfg, err := m.getConfig()
	if err != nil {
		return "", err
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	state := hex.EncodeToString(raw)

	now := time.Now().UTC()
	m.mu.Lock()
	for k, v := range m.states {
		if now.After(v.ExpiresAt) {
			delete(m.states, k)
		}
	}
	m.states[state] = oauthPendingState{
		Username:  strings.ToLower(strings.TrimSpace(username)),
		ReturnURL: returnURL,
		ExpiresAt: now.Add(10 * time.Minute),
	}
	m.mu.Unlock()

	params := url.Values{}
	params.Set("client_id", cfg.ClientID)
	params.Set("redirect_uri", cfg.RedirectURI)
	params.Set("response_type", "code")
	params.Set("scope", googleDriveScope)
	params.Set("access_type", "offline")
	params.Set("include_granted_scopes", "true")
	params.Set("prompt", "consent")
	params.Set("state", state)

	return googleAuthEndpoint + "?" + params.Encode(), nil
}

func (m *GoogleDriveManager) CompleteAuth(state, code string) (string, string, error) {
	m.mu.Lock()
	pending, ok := m.states[state]
	delete(m.states, state)
	m.mu.Unlock()

	if !ok || time.Now().UTC().After(pending.ExpiresAt) {
		return "", "", errors.New("ссылка авторизации устарела, попробуй подключить Google снова")
	}

	cfg, err := m.getConfig()
	if err != nil {
		return "", "", err
	}

	form := url.Values{}
	form.Set("code", code)
	form.Set("client_id", cfg.ClientID)
	form.Set("client_secret", cfg.ClientSecret)
	form.Set("redirect_uri", cfg.RedirectURI)
	form.Set("grant_type", "authorization_code")

	tokResp, err := m.postTokenRequest(form)
	if err != nil {
		return "", "", err
	}

	prev, _ := m.loadToken(pending.Username)
	refresh := tokResp.RefreshToken
	if refresh == "" && prev != nil {
		refresh = prev.RefreshToken
	}

	rec := &GoogleTokenRecord{
		AccessToken:  tokResp.AccessToken,
		RefreshToken: refresh,
		TokenType:    tokResp.TokenType,
		Expiry:       time.Now().UTC().Add(time.Duration(tokResp.ExpiresIn) * time.Second),
	}
	if err := m.saveToken(pending.Username, rec); err != nil {
		return "", "", err
	}

	if email, displayName, _, _, err := m.fetchAbout(pending.Username); err == nil {
		rec.Email = email
		rec.DisplayName = displayName
	}
	if rootFile, err := m.GetFileMeta(pending.Username, "root"); err == nil && rootFile.ID != "" {
		rec.RootID = rootFile.ID
	}
	_ = m.saveToken(pending.Username, rec)

	return pending.Username, pending.ReturnURL, nil
}

type googleTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	TokenType    string `json:"token_type"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

func (m *GoogleDriveManager) postTokenRequest(form url.Values) (googleTokenResponse, error) {
	req, err := http.NewRequest(http.MethodPost, googleTokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return googleTokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return googleTokenResponse{}, fmt.Errorf("ошибка подключения к Google OAuth: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return googleTokenResponse{}, err
	}

	var parsed googleTokenResponse
	_ = json.Unmarshal(body, &parsed)

	if resp.StatusCode != http.StatusOK {
		msg := parsed.ErrorDesc
		if msg == "" {
			msg = parsed.Error
		}
		if msg == "" {
			msg = string(body)
		}
		return googleTokenResponse{}, fmt.Errorf("Google OAuth (%d): %s", resp.StatusCode, msg)
	}
	if parsed.AccessToken == "" {
		return googleTokenResponse{}, errors.New("Google не вернул access_token")
	}
	return parsed, nil
}

func (m *GoogleDriveManager) validAccessToken(username string, forceRefresh bool) (string, error) {
	tok, err := m.loadToken(username)
	if err != nil {
		return "", errors.New("Google-аккаунт не привязан")
	}
	if !forceRefresh && tok.AccessToken != "" && time.Now().UTC().Add(60*time.Second).Before(tok.Expiry) {
		return tok.AccessToken, nil
	}
	if tok.RefreshToken == "" {
		return "", errors.New("сессия Google истекла — переподключи аккаунт")
	}

	cfg, err := m.getConfig()
	if err != nil {
		return "", err
	}

	form := url.Values{}
	form.Set("client_id", cfg.ClientID)
	form.Set("client_secret", cfg.ClientSecret)
	form.Set("refresh_token", tok.RefreshToken)
	form.Set("grant_type", "refresh_token")

	refreshed, err := m.postTokenRequest(form)
	if err != nil {
		return "", fmt.Errorf("не удалось обновить токен Google (возможно, прошло 7 дней в режиме Testing — переподключи аккаунт): %w", err)
	}

	tok.AccessToken = refreshed.AccessToken
	if refreshed.RefreshToken != "" {
		tok.RefreshToken = refreshed.RefreshToken
	}
	if refreshed.TokenType != "" {
		tok.TokenType = refreshed.TokenType
	}
	tok.Expiry = time.Now().UTC().Add(time.Duration(refreshed.ExpiresIn) * time.Second)

	if err := m.saveToken(username, tok); err != nil {
		return "", err
	}
	return tok.AccessToken, nil
}

func (m *GoogleDriveManager) doAPIRequest(username, method, rawURL, contentType string, body []byte, extraHeaders map[string]string) (*http.Response, error) {
	accessToken, err := m.validAccessToken(username, false)
	if err != nil {
		return nil, err
	}

	send := func(token string) (*http.Response, error) {
		var rdr io.Reader
		if body != nil {
			rdr = bytes.NewReader(body)
		}
		req, err := http.NewRequest(method, rawURL, rdr)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		for k, v := range extraHeaders {
			if v != "" {
				req.Header.Set(k, v)
			}
		}
		return m.httpClient.Do(req)
	}

	resp, err := send(accessToken)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		_ = resp.Body.Close()
		newToken, rErr := m.validAccessToken(username, true)
		if rErr != nil {
			return nil, rErr
		}
		return send(newToken)
	}
	return resp, nil
}

func parseGoogleAPIError(status int, body []byte) error {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil && parsed.Error.Message != "" {
		return fmt.Errorf("Google Drive API (%d): %s", status, parsed.Error.Message)
	}
	return fmt.Errorf("Google Drive API (%d): %s", status, strings.TrimSpace(string(body)))
}

func (m *GoogleDriveManager) fetchAbout(username string) (email, displayName string, used, limit int64, err error) {
	u := googleDriveAPIBase + "/about?fields=" + url.QueryEscape("user(displayName,emailAddress),storageQuota(limit,usage)")
	resp, err := m.doAPIRequest(username, http.MethodGet, u, "", nil, nil)
	if err != nil {
		return "", "", 0, 0, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return "", "", 0, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", 0, 0, parseGoogleAPIError(resp.StatusCode, data)
	}

	var about struct {
		User struct {
			DisplayName  string `json:"displayName"`
			EmailAddress string `json:"emailAddress"`
		} `json:"user"`
		StorageQuota struct {
			Limit string `json:"limit"`
			Usage string `json:"usage"`
		} `json:"storageQuota"`
	}
	if err := json.Unmarshal(data, &about); err != nil {
		return "", "", 0, 0, err
	}
	used, _ = strconv.ParseInt(about.StorageQuota.Usage, 10, 64)
	limit, _ = strconv.ParseInt(about.StorageQuota.Limit, 10, 64)
	return about.User.EmailAddress, about.User.DisplayName, used, limit, nil
}

func (m *GoogleDriveManager) AccountStatus(username string, withQuota bool) GoogleAccountStatus {
	cfg, cfgErr := m.getConfig()
	redir := m.redirectURI
	if cfg != nil && cfg.RedirectURI != "" {
		redir = cfg.RedirectURI
	}
	st := GoogleAccountStatus{
		Configured:  cfgErr == nil,
		RedirectURI: redir,
		CredsPath:   m.credsPath,
	}

	tok, err := m.loadToken(username)
	if err != nil {
		return st
	}
	st.Connected = true
	st.Email = tok.Email
	st.DisplayName = tok.DisplayName

	if withQuota {
		if email, name, used, limit, aErr := m.fetchAbout(username); aErr == nil {
			st.Email = email
			st.DisplayName = name
			st.QuotaUsed = formatBytes(used)
			if limit > 0 {
				st.QuotaLimit = formatBytes(limit)
			}
			if tok.Email != email || tok.DisplayName != name {
				tok.Email = email
				tok.DisplayName = name
				_ = m.saveToken(username, tok)
			}
		}
	}
	return st
}

func (m *GoogleDriveManager) ListFiles(username, folderID, searchQuery string) ([]DriveFile, error) {
	if folderID == "" {
		folderID = "root"
	}

	var q string
	if strings.TrimSpace(searchQuery) != "" {
		esc := strings.ReplaceAll(strings.TrimSpace(searchQuery), `\`, `\\`)
		esc = strings.ReplaceAll(esc, `'`, `\'`)
		q = fmt.Sprintf("name contains '%s' and trashed = false", esc)
	} else {
		escID := strings.ReplaceAll(folderID, `'`, `\'`)
		q = fmt.Sprintf("'%s' in parents and trashed = false", escID)
	}

	params := url.Values{}
	params.Set("q", q)
	params.Set("fields", "files(id,name,mimeType,size,modifiedTime,parents)")
	params.Set("pageSize", "200")
	params.Set("spaces", "drive")
	params.Set("orderBy", "folder,name")

	u := googleDriveAPIBase + "/files?" + params.Encode()
	resp, err := m.doAPIRequest(username, http.MethodGet, u, "", nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, parseGoogleAPIError(resp.StatusCode, data)
	}

	var res struct {
		Files []DriveFile `json:"files"`
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, err
	}

	sort.Slice(res.Files, func(i, j int) bool {
		iDir := res.Files[i].MimeType == googleFolderMime
		jDir := res.Files[j].MimeType == googleFolderMime
		if iDir != jDir {
			return iDir
		}
		return strings.ToLower(res.Files[i].Name) < strings.ToLower(res.Files[j].Name)
	})
	return res.Files, nil
}

func (m *GoogleDriveManager) GetFileMeta(username, fileID string) (DriveFile, error) {
	if fileID == "" {
		fileID = "root"
	}
	u := googleDriveAPIBase + "/files/" + url.PathEscape(fileID) + "?fields=" + url.QueryEscape("id,name,mimeType,size,modifiedTime,parents,trashed")
	resp, err := m.doAPIRequest(username, http.MethodGet, u, "", nil, nil)
	if err != nil {
		return DriveFile{}, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return DriveFile{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return DriveFile{}, parseGoogleAPIError(resp.StatusCode, data)
	}

	var f DriveFile
	if err := json.Unmarshal(data, &f); err != nil {
		return DriveFile{}, err
	}
	return f, nil
}

func (m *GoogleDriveManager) BuildBreadcrumbs(username, folderID string) ([]Breadcrumb, string) {
	if folderID == "" || folderID == "root" {
		return nil, ""
	}

	tok, _ := m.loadToken(username)
	rootID := ""
	if tok != nil {
		rootID = tok.RootID
		if rootID == "" {
			if rf, err := m.GetFileMeta(username, "root"); err == nil && rf.ID != "" {
				rootID = rf.ID
				tok.RootID = rootID
				_ = m.saveToken(username, tok)
			}
		}
	}

	if rootID != "" && folderID == rootID {
		return nil, ""
	}

	var chain []Breadcrumb
	parentOfCurrent := ""
	curID := folderID

	for depth := 0; depth < 20 && curID != "" && curID != "root" && curID != rootID; depth++ {
		meta, err := m.GetFileMeta(username, curID)
		if err != nil {
			break
		}
		chain = append(chain, Breadcrumb{
			Name: meta.Name,
			Dir:  meta.ID,
		})
		if depth == 0 && len(meta.Parents) > 0 {
			if meta.Parents[0] != rootID {
				parentOfCurrent = meta.Parents[0]
			}
		}
		if len(meta.Parents) == 0 {
			break
		}
		curID = meta.Parents[0]
	}

	for l, r := 0, len(chain)-1; l < r; l, r = l+1, r-1 {
		chain[l], chain[r] = chain[r], chain[l]
	}
	return chain, parentOfCurrent
}

func googleWorkspaceExportSpec(mimeType, name string) (exportMime, logicalName string, isExport bool) {
	switch mimeType {
	case "application/vnd.google-apps.document":
		if !strings.HasSuffix(strings.ToLower(name), ".docx") {
			name += ".docx"
		}
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document", name, true
	case "application/vnd.google-apps.spreadsheet":
		if !strings.HasSuffix(strings.ToLower(name), ".xlsx") {
			name += ".xlsx"
		}
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", name, true
	case "application/vnd.google-apps.presentation":
		if !strings.HasSuffix(strings.ToLower(name), ".pptx") {
			name += ".pptx"
		}
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation", name, true
	case "application/vnd.google-apps.drawing":
		if !strings.HasSuffix(strings.ToLower(name), ".png") {
			name += ".png"
		}
		return "image/png", name, true
	default:
		return "", name, false
	}
}

func (m *GoogleDriveManager) OpenContent(username string, meta DriveFile, rangeHeader string) (*http.Response, string, string, error) {
	exportMime, logicalName, isExport := googleWorkspaceExportSpec(meta.MimeType, meta.Name)
	var u string
	var headers map[string]string
	if isExport {
		u = googleDriveAPIBase + "/files/" + url.PathEscape(meta.ID) + "/export?mimeType=" + url.QueryEscape(exportMime)
	} else {
		u = googleDriveAPIBase + "/files/" + url.PathEscape(meta.ID) + "?alt=media"
		if rangeHeader != "" {
			headers = map[string]string{"Range": rangeHeader}
		}
	}

	resp, err := m.doAPIRequest(username, http.MethodGet, u, "", nil, headers)
	if err != nil {
		return nil, "", "", err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
		_ = resp.Body.Close()
		return nil, "", "", parseGoogleAPIError(resp.StatusCode, data)
	}

	ct := resp.Header.Get("Content-Type")
	if isExport {
		ct = exportMime
	} else if ct == "" && meta.MimeType != "" {
		ct = meta.MimeType
	}
	return resp, logicalName, ct, nil
}

func (m *GoogleDriveManager) DownloadToTempFile(username string, meta DriveFile, maxBytes int64) (tmpPath, logicalName string, size int64, err error) {
	resp, lName, _, err := m.OpenContent(username, meta, "")
	if err != nil {
		return "", "", 0, err
	}
	defer resp.Body.Close()

	tf, err := os.CreateTemp("", "lc-gdrive-*")
	if err != nil {
		return "", "", 0, err
	}
	tmpPath = tf.Name()

	n, copyErr := io.Copy(tf, io.LimitReader(resp.Body, maxBytes+1))
	closeErr := tf.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return "", "", 0, copyErr
		}
		return "", "", 0, closeErr
	}
	if n > maxBytes {
		_ = os.Remove(tmpPath)
		return "", "", 0, errors.New("файл слишком большой для встроенного предпросмотра или конвертации")
	}
	return tmpPath, lName, n, nil
}

func (m *GoogleDriveManager) CreateFolder(username, parentID, name string) (DriveFile, error) {
	if parentID == "" {
		parentID = "root"
	}
	payload, err := json.Marshal(map[string]any{
		"name":     name,
		"mimeType": googleFolderMime,
		"parents":  []string{parentID},
	})
	if err != nil {
		return DriveFile{}, err
	}

	u := googleDriveAPIBase + "/files?fields=" + url.QueryEscape("id,name,mimeType")
	resp, err := m.doAPIRequest(username, http.MethodPost, u, "application/json; charset=utf-8", payload, nil)
	if err != nil {
		return DriveFile{}, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return DriveFile{}, err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return DriveFile{}, parseGoogleAPIError(resp.StatusCode, data)
	}

	var f DriveFile
	_ = json.Unmarshal(data, &f)
	return f, nil
}

func (m *GoogleDriveManager) TrashFile(username, fileID string) error {
	payload := []byte(`{"trashed":true}`)
	u := googleDriveAPIBase + "/files/" + url.PathEscape(fileID)
	resp, err := m.doAPIRequest(username, http.MethodPatch, u, "application/json; charset=utf-8", payload, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	data, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if resp.StatusCode != http.StatusOK {
		return parseGoogleAPIError(resp.StatusCode, data)
	}
	return nil
}

func (m *GoogleDriveManager) UploadFile(username, parentID, name string, content io.Reader, contentLength int64) (DriveFile, error) {
	if parentID == "" {
		parentID = "root"
	}
	metaBytes, err := json.Marshal(map[string]any{
		"name":    name,
		"parents": []string{parentID},
	})
	if err != nil {
		return DriveFile{}, err
	}

	initURL := googleUploadAPIBase + "/files?uploadType=resumable&fields=" + url.QueryEscape("id,name,size,modifiedTime")
	initResp, err := m.doAPIRequest(username, http.MethodPost, initURL, "application/json; charset=utf-8", metaBytes, map[string]string{
		"X-Upload-Content-Type":   "application/octet-stream",
		"X-Upload-Content-Length": strconv.FormatInt(contentLength, 10),
	})
	if err != nil {
		return DriveFile{}, err
	}
	initData, _ := io.ReadAll(io.LimitReader(initResp.Body, 512*1024))
	_ = initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK && initResp.StatusCode != http.StatusCreated {
		return DriveFile{}, parseGoogleAPIError(initResp.StatusCode, initData)
	}

	sessionURL := initResp.Header.Get("Location")
	if sessionURL == "" {
		return DriveFile{}, errors.New("Google Drive не вернул URL сессии загрузки")
	}

	putReq, err := http.NewRequest(http.MethodPut, sessionURL, content)
	if err != nil {
		return DriveFile{}, err
	}
	putReq.Header.Set("Content-Type", "application/octet-stream")
	putReq.ContentLength = contentLength

	putResp, err := m.httpClient.Do(putReq)
	if err != nil {
		return DriveFile{}, err
	}
	defer putResp.Body.Close()

	putData, err := io.ReadAll(io.LimitReader(putResp.Body, 1024*1024))
	if err != nil {
		return DriveFile{}, err
	}
	if putResp.StatusCode != http.StatusOK && putResp.StatusCode != http.StatusCreated {
		return DriveFile{}, parseGoogleAPIError(putResp.StatusCode, putData)
	}

	var uploaded DriveFile
	_ = json.Unmarshal(putData, &uploaded)
	return uploaded, nil
}

func (m *GoogleDriveManager) UpdateFileText(username, fileID, content string) (DriveFile, error) {
	u := googleUploadAPIBase + "/files/" + url.PathEscape(fileID) + "?uploadType=media&fields=" + url.QueryEscape("id,name,size,modifiedTime")
	resp, err := m.doAPIRequest(username, http.MethodPatch, u, "text/plain; charset=utf-8", []byte(content), nil)
	if err != nil {
		return DriveFile{}, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return DriveFile{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return DriveFile{}, parseGoogleAPIError(resp.StatusCode, data)
	}

	var updated DriveFile
	_ = json.Unmarshal(data, &updated)
	return updated, nil
}

func formatDriveModTime(rfc3339 string) string {
	if rfc3339 == "" {
		return "—"
	}
	t, err := time.Parse(time.RFC3339Nano, rfc3339)
	if err != nil {
		t, err = time.Parse(time.RFC3339, rfc3339)
		if err != nil {
			return rfc3339
		}
	}
	return t.Local().Format("02.01.2006 15:04")
}

func parseDriveSize(sizeStr string) int64 {
	n, err := strconv.ParseInt(sizeStr, 10, 64)
	if err != nil {
		return 0
	}
	return n
}
