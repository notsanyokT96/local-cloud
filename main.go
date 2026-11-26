package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	adminUsername    = "admin"
	adminPassword    = "admin"
	jwtCookieName    = "cloud_jwt"
	jwtTTL           = 7 * 24 * time.Hour
	pbkdf2Iterations = 100000
	pbkdf2KeyLen     = 32
	storedBlobSuffix = ".blob"
)

type AuthSession struct {
	Username string
	Role     string
	IsAdmin  bool
	Token    string
	Claims   JWTClaims
}

type FileEntry struct {
	Name           string
	Badge          string
	IsDir          bool
	SizeHuman      string
	ModTime        string
	RelPath        string
	CanEdit        bool
	CanConvert     bool
	ConvertTargets string
}

type Breadcrumb struct {
	Name string
	Dir  string
}

type PageData struct {
	Title             string
	Source            string
	IsGDrive          bool
	SourceQuery       string
	SearchQuery       string
	CurrentDir        string
	ParentDir         string
	HasParent         bool
	Breadcrumbs       []Breadcrumb
	Entries           []FileEntry
	TotalFiles        int
	TotalDirs         int
	ScopeLabel        string
	Username          string
	Role              string
	IsAdmin           bool
	JWTToken          string
	JWTExpires        string
	JWTID             string
	GDriveConfigured  bool
	GDriveConnected   bool
	GDriveEmail       string
	GDriveRedirectURI string
	GDriveCredsPath   string
	GDriveError       string
}

type ViewerPageData struct {
	Title          string
	Source         string
	IsGDrive       bool
	SourceQuery    string
	FileName       string
	DocFormat      string
	ViewKind       string
	IsWide         bool
	IsCode         bool
	MetaExtra      string
	SizeHuman      string
	ModTime        string
	RelPath        string
	BackDir        string
	BackURL        string
	Username       string
	IsAdmin        bool
	CanEdit        bool
	StartEdit      bool
	RawText        string
	CanConvert     bool
	ConvertTargets string
	DocBlocks      []DocBlock
	SheetsData     *SheetsViewData
	SlidesData     *SlidesViewData
	CodeData       *CodeViewData
	TextData       *TextViewData
	Error          string
}

type AuthPageData struct {
	Title    string
	Error    string
	Username string
	Next     string
	FirstRun bool
}

type UserRecord struct {
	Username  string    `json:"username"`
	Salt      string    `json:"salt"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"created_at"`
}

type UserStore struct {
	mu       sync.RWMutex
	filePath string
	users    map[string]UserRecord
}

func NewUserStore(filePath string) (*UserStore, error) {
	st := &UserStore{
		filePath: filePath,
		users:    make(map[string]UserRecord),
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return st, nil
		}
		return nil, err
	}

	if len(strings.TrimSpace(string(data))) == 0 {
		return st, nil
	}

	var list []UserRecord
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("повреждён файл пользователей %s: %w", filePath, err)
	}
	for _, u := range list {
		key := strings.ToLower(strings.TrimSpace(u.Username))
		if key != "" && key != adminUsername {
			u.Username = key
			st.users[key] = u
		}
	}
	return st, nil
}

func (st *UserStore) Count() int {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return len(st.users)
}

func (st *UserStore) Exists(username string) bool {
	norm := strings.ToLower(strings.TrimSpace(username))
	st.mu.RLock()
	_, ok := st.users[norm]
	st.mu.RUnlock()
	return ok
}

func (st *UserStore) Create(username, password string) (UserRecord, error) {
	norm := strings.ToLower(strings.TrimSpace(username))

	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return UserRecord{}, err
	}
	derived := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, pbkdf2KeyLen)

	rec := UserRecord{
		Username:  norm,
		Salt:      hex.EncodeToString(salt),
		Hash:      hex.EncodeToString(derived),
		CreatedAt: time.Now().UTC(),
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	if _, exists := st.users[norm]; exists {
		return UserRecord{}, errors.New("пользователь с таким логином уже существует")
	}

	st.users[norm] = rec
	if err := st.saveLocked(); err != nil {
		delete(st.users, norm)
		return UserRecord{}, err
	}
	return rec, nil
}

func (st *UserStore) Verify(username, password string) (UserRecord, bool) {
	norm := strings.ToLower(strings.TrimSpace(username))
	st.mu.RLock()
	rec, ok := st.users[norm]
	st.mu.RUnlock()
	if !ok {
		return UserRecord{}, false
	}

	salt, err := hex.DecodeString(rec.Salt)
	if err != nil {
		return UserRecord{}, false
	}
	expected, err := hex.DecodeString(rec.Hash)
	if err != nil {
		return UserRecord{}, false
	}
	actual := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, len(expected))
	if subtle.ConstantTimeCompare(actual, expected) != 1 {
		return UserRecord{}, false
	}
	return rec, true
}

func (st *UserStore) saveLocked() error {
	list := make([]UserRecord, 0, len(st.users))
	for _, u := range st.users {
		list = append(list, u)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Username < list[j].Username
	})

	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}

	dir := filepath.Dir(st.filePath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}

	tmp := st.filePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, st.filePath)
}

func isAdminCredentials(username, password string) bool {
	uHash := sha256.Sum256([]byte(strings.TrimSpace(username)))
	aUHash := sha256.Sum256([]byte(adminUsername))
	pHash := sha256.Sum256([]byte(password))
	aPHash := sha256.Sum256([]byte(adminPassword))

	uMatch := subtle.ConstantTimeCompare(uHash[:], aUHash[:]) == 1
	pMatch := subtle.ConstantTimeCompare(pHash[:], aPHash[:]) == 1
	return uMatch && pMatch
}

type CloudServer struct {
	rootAbs   string
	templates *template.Template
	users     *UserStore
	jwt       *JWTManager
	gdrive    *GoogleDriveManager
}

var inlineMimeTypes = map[string]string{

	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".bmp":  "image/bmp",
	".ico":  "image/x-icon",
	".svg":  "image/svg+xml",

	".pdf": "application/pdf",

	".mp4":  "video/mp4",
	".webm": "video/webm",
	".mov":  "video/quicktime",
	".m4v":  "video/x-m4v",
	".ogv":  "video/ogg",

	".mp3":  "audio/mpeg",
	".wav":  "audio/wav",
	".ogg":  "audio/ogg",
	".m4a":  "audio/mp4",
	".flac": "audio/flac",
	".aac":  "audio/aac",

	".txt":        "text/plain; charset=utf-8",
	".log":        "text/plain; charset=utf-8",
	".json":       "text/plain; charset=utf-8",
	".go":         "text/plain; charset=utf-8",
	".py":         "text/plain; charset=utf-8",
	".js":         "text/plain; charset=utf-8",
	".mjs":        "text/plain; charset=utf-8",
	".ts":         "text/plain; charset=utf-8",
	".tsx":        "text/plain; charset=utf-8",
	".jsx":        "text/plain; charset=utf-8",
	".css":        "text/plain; charset=utf-8",
	".html":       "text/plain; charset=utf-8",
	".htm":        "text/plain; charset=utf-8",
	".xml":        "text/plain; charset=utf-8",
	".yaml":       "text/plain; charset=utf-8",
	".yml":        "text/plain; charset=utf-8",
	".toml":       "text/plain; charset=utf-8",
	".ini":        "text/plain; charset=utf-8",
	".cfg":        "text/plain; charset=utf-8",
	".conf":       "text/plain; charset=utf-8",
	".env":        "text/plain; charset=utf-8",
	".sql":        "text/plain; charset=utf-8",
	".sh":         "text/plain; charset=utf-8",
	".bash":       "text/plain; charset=utf-8",
	".ps1":        "text/plain; charset=utf-8",
	".bat":        "text/plain; charset=utf-8",
	".cmd":        "text/plain; charset=utf-8",
	".c":          "text/plain; charset=utf-8",
	".h":          "text/plain; charset=utf-8",
	".cpp":        "text/plain; charset=utf-8",
	".hpp":        "text/plain; charset=utf-8",
	".rs":         "text/plain; charset=utf-8",
	".kt":         "text/plain; charset=utf-8",
	".java":       "text/plain; charset=utf-8",
	".cs":         "text/plain; charset=utf-8",
	".php":        "text/plain; charset=utf-8",
	".rb":         "text/plain; charset=utf-8",
	".gitignore":  "text/plain; charset=utf-8",
	".dockerfile": "text/plain; charset=utf-8",
}

var windowsReservedNames = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true,
	"com5": true, "com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true,
	"lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

func main() {
	host := flag.String("host", "0.0.0.0", "IP-адрес HTTP-сервера")
	port := flag.Int("port", 8080, "Порт HTTP-сервера")
	dir := flag.String("dir", "./storage", "Корневая папка хранилища")
	usersFile := flag.String("users", "./users.json", "Файл базы пользователей")
	jwtSecretFile := flag.String("jwt-secret", "./.jwt_secret", "Файл секрета для подписи JWT (HS256)")
	googleCreds := flag.String("google-creds", "./credentials.json", "Файл OAuth 2.0 credentials.json от Google Cloud")
	googleTokens := flag.String("google-tokens", "./gdrive_tokens", "Папка для хранения OAuth-токенов пользователей")
	googleRedirect := flag.String("google-redirect", "", "OAuth Redirect URI (по умолчанию http://localhost:<port>/oauth/callback)")
	templatesDir := flag.String("templates", "./templates", "Папка с HTML-шаблонами")
	staticDir := flag.String("static", "./static", "Папка со статикой (CSS/JS)")
	flag.Parse()

	if err := os.MkdirAll(*dir, 0755); err != nil {
		log.Fatalf("Не удалось создать папку хранилища %s: %v", *dir, err)
	}

	rootAbs, err := filepath.Abs(*dir)
	if err != nil {
		log.Fatalf("Не удалось получить абсолютный путь для %s: %v", *dir, err)
	}

	userStore, err := NewUserStore(*usersFile)
	if err != nil {
		log.Fatalf("Ошибка загрузки пользователей: %v", err)
	}

	jwtManager, err := NewJWTManager(*jwtSecretFile, jwtTTL)
	if err != nil {
		log.Fatalf("Ошибка инициализации JWT: %v", err)
	}

	resolvedTemplates := resolveAssetDir(*templatesDir)
	resolvedStatic := resolveAssetDir(*staticDir)

	tmplPattern := filepath.Join(resolvedTemplates, "*.html")
	tmpl, err := template.ParseGlob(tmplPattern)
	if err != nil {
		log.Fatalf("Не удалось загрузить HTML-шаблоны из %s: %v", tmplPattern, err)
	}

	redirURI := strings.TrimSpace(*googleRedirect)
	if redirURI == "" {
		redirURI = fmt.Sprintf("http://localhost:%d/oauth/callback", *port)
	}
	gdriveMgr := NewGoogleDriveManager(*googleCreds, *googleTokens, redirURI)

	srv := &CloudServer{
		rootAbs:   rootAbs,
		templates: tmpl,
		users:     userStore,
		jwt:       jwtManager,
		gdrive:    gdriveMgr,
	}

	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir(resolvedStatic))))
	mux.HandleFunc("/register", srv.handleRegister)
	mux.HandleFunc("/login", srv.handleLogin)
	mux.HandleFunc("/logout", srv.handleLogout)
	mux.HandleFunc("/api/token", srv.handleAPIToken)
	mux.HandleFunc("/oauth/callback", srv.handleGoogleCallback)

	mux.Handle("/", srv.requireAuth(srv.handleIndex))
	mux.Handle("/upload", srv.requireAuth(srv.handleUpload))
	mux.Handle("/download", srv.requireAuth(srv.handleDownload))
	mux.Handle("/preview", srv.requireAuth(srv.handlePreview))
	mux.Handle("/convert", srv.requireAuth(srv.handleConvert))
	mux.Handle("/save", srv.requireAuth(srv.handleSave))
	mux.Handle("/mkdir", srv.requireAuth(srv.handleMkdir))
	mux.Handle("/delete", srv.requireAuth(srv.handleDelete))
	mux.Handle("/token/refresh", srv.requireAuth(srv.handleTokenRefresh))
	mux.Handle("/api/me", srv.requireAuth(srv.handleAPIMe))
	mux.Handle("/google/connect", srv.requireAuth(srv.handleGoogleConnect))
	mux.Handle("/google/disconnect", srv.requireAuth(srv.handleGoogleDisconnect))
	mux.Handle("/api/google/status", srv.requireAuth(srv.handleAPIGoogleStatus))

	listenHost := strings.TrimSpace(*host)
	listenAddr := fmt.Sprintf("%s:%d", listenHost, *port)

	httpServer := &http.Server{
		Addr:              listenAddr,
		Handler:           srv.loggingMiddleware(mux),
		ReadHeaderTimeout: 15 * time.Second,
	}

	printStartupInfo(listenHost, *port, rootAbs, userStore.Count(), gdriveMgr.IsConfigured(), redirURI)

	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("Ошибка запуска сервера: %v", err)
	}
}

func resolveAssetDir(configured string) string {
	if _, err := os.Stat(configured); err == nil {
		return configured
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), configured)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return configured
}

func (s *CloudServer) userRoot(sess AuthSession) (string, error) {
	if sess.IsAdmin {
		return s.rootAbs, nil
	}
	dir := filepath.Join(s.rootAbs, sess.Username)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	return filepath.Abs(dir)
}

func safeJoin(baseRoot, rel string) (string, string, error) {
	cleaned := path.Clean("/" + strings.ReplaceAll(rel, "\\", "/"))
	cleaned = strings.TrimPrefix(cleaned, "/")

	target := filepath.Join(baseRoot, filepath.FromSlash(cleaned))
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", "", err
	}

	relCheck, err := filepath.Rel(baseRoot, absTarget)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("доступ запрещён: выход за пределы каталога")
	}

	return absTarget, cleaned, nil
}

func resolveStoredPath(baseRoot, logicalRel string) (absDiskPath, cleanRel, logicalName string, info os.FileInfo, err error) {
	absTarget, cleaned, err := safeJoin(baseRoot, logicalRel)
	if err != nil {
		return "", "", "", nil, err
	}
	if cleaned == "" {
		fi, statErr := os.Stat(absTarget)
		return absTarget, "", filepath.Base(absTarget), fi, statErr
	}

	blobPath := absTarget + storedBlobSuffix
	if fi, statErr := os.Stat(blobPath); statErr == nil && !fi.IsDir() {
		return blobPath, cleaned, path.Base(cleaned), fi, nil
	}

	fi, statErr := os.Stat(absTarget)
	if statErr != nil {
		return "", "", "", nil, statErr
	}
	return absTarget, cleaned, path.Base(cleaned), fi, nil
}

func (s *CloudServer) authenticateRequest(r *http.Request) (AuthSession, bool) {

	if authHeader := strings.TrimSpace(r.Header.Get("Authorization")); len(authHeader) > 7 && strings.EqualFold(authHeader[:7], "Bearer ") {
		rawToken := strings.TrimSpace(authHeader[7:])
		if sess, ok := s.sessionFromJWT(rawToken); ok {
			return sess, true
		}
	}

	if c, err := r.Cookie(jwtCookieName); err == nil && c.Value != "" {
		if sess, ok := s.sessionFromJWT(c.Value); ok {
			return sess, true
		}
	}

	return AuthSession{}, false
}

func (s *CloudServer) sessionFromJWT(rawToken string) (AuthSession, bool) {
	claims, err := s.jwt.Verify(rawToken)
	if err != nil {
		return AuthSession{}, false
	}

	if claims.IsAdmin {
		if claims.Sub != adminUsername {
			return AuthSession{}, false
		}
	} else {
		if !s.users.Exists(claims.Sub) {
			return AuthSession{}, false
		}
	}

	return AuthSession{
		Username: claims.Sub,
		Role:     claims.Role,
		IsAdmin:  claims.IsAdmin,
		Token:    rawToken,
		Claims:   claims,
	}, true
}

func (s *CloudServer) requireAuth(next func(http.ResponseWriter, *http.Request, AuthSession)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sess, ok := s.authenticateRequest(r); ok {
			next(w, r, sess)
			return
		}

		isAPI := strings.HasPrefix(r.URL.Path, "/api/") ||
			r.Header.Get("X-Requested-With") == "XMLHttpRequest" ||
			strings.HasPrefix(strings.ToLower(r.Header.Get("Authorization")), "bearer ") ||
			r.Method != http.MethodGet

		if isAPI {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"требуется действующий JWT-токен"}`))
			return
		}

		if s.users.Count() == 0 {
			http.Redirect(w, r, "/register", http.StatusSeeOther)
			return
		}

		nextTarget := safeNextURL(r.URL.RequestURI())
		if nextTarget == "/" {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/login?next="+url.QueryEscape(nextTarget), http.StatusSeeOther)
	})
}

func (s *CloudServer) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s (%s) [%v]", r.Method, r.URL.RequestURI(), r.RemoteAddr, time.Since(start).Round(time.Millisecond))
	})
}

func (s *CloudServer) render(w http.ResponseWriter, name string, status int, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	if err := s.templates.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("Ошибка рендера шаблона %s: %v", name, err)
	}
}

func (s *CloudServer) issueJWTCookie(w http.ResponseWriter, username string, isAdmin bool) (string, JWTClaims, error) {
	token, claims, err := s.jwt.Issue(username, isAdmin)
	if err != nil {
		return "", JWTClaims{}, err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     jwtCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(jwtTTL.Seconds()),
	})
	return token, claims, nil
}

func (s *CloudServer) handleRegister(w http.ResponseWriter, r *http.Request) {
	firstRun := s.users.Count() == 0

	switch r.Method {
	case http.MethodGet:
		if _, ok := s.authenticateRequest(r); ok {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.render(w, "register.html", http.StatusOK, AuthPageData{
			Title:    "Создание пользователя — local-cloud",
			FirstRun: firstRun,
		})

	case http.MethodPost:
		username := strings.ToLower(strings.TrimSpace(r.FormValue("username")))
		password := r.FormValue("password")
		confirm := r.FormValue("confirm")

		fail := func(msg string) {
			s.render(w, "register.html", http.StatusBadRequest, AuthPageData{
				Title:    "Создание пользователя — local-cloud",
				Error:    msg,
				Username: username,
				FirstRun: firstRun,
			})
		}

		if err := validateUsername(username); err != nil {
			fail(err.Error())
			return
		}
		if username == adminUsername {
			fail("Логин admin зарезервирован для администратора")
			return
		}
		if len(password) < 4 {
			fail("Пароль должен быть не короче 4 символов")
			return
		}
		if password != confirm {
			fail("Пароли не совпадают")
			return
		}

		rec, err := s.users.Create(username, password)
		if err != nil {
			fail(err.Error())
			return
		}

		if err := os.MkdirAll(filepath.Join(s.rootAbs, rec.Username), 0755); err != nil {
			http.Error(w, "Не удалось создать папку пользователя: "+err.Error(), http.StatusInternalServerError)
			return
		}

		if _, claims, err := s.issueJWTCookie(w, rec.Username, false); err != nil {
			http.Error(w, "Ошибка выпуска JWT-токена", http.StatusInternalServerError)
			return
		} else {
			log.Printf("Создан пользователь: %s (JWT jti=%s)", rec.Username, claims.Jti)
		}

		http.Redirect(w, r, "/", http.StatusSeeOther)

	default:
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
	}
}

func (s *CloudServer) handleLogin(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		nextTarget := safeNextURL(r.URL.Query().Get("next"))
		if _, ok := s.authenticateRequest(r); ok {
			http.Redirect(w, r, nextTarget, http.StatusSeeOther)
			return
		}
		s.render(w, "login.html", http.StatusOK, AuthPageData{
			Title: "Вход — local-cloud",
			Next:  nextTarget,
		})

	case http.MethodPost:
		username := strings.TrimSpace(r.FormValue("username"))
		password := r.FormValue("password")
		nextTarget := safeNextURL(r.FormValue("next"))

		if isAdminCredentials(username, password) {
			if _, claims, err := s.issueJWTCookie(w, adminUsername, true); err != nil {
				http.Error(w, "Ошибка выпуска JWT-токена", http.StatusInternalServerError)
				return
			} else {
				log.Printf("Вход администратора: %s (JWT jti=%s)", adminUsername, claims.Jti)
			}
			http.Redirect(w, r, nextTarget, http.StatusSeeOther)
			return
		}

		if rec, ok := s.users.Verify(username, password); ok {
			if _, claims, err := s.issueJWTCookie(w, rec.Username, false); err != nil {
				http.Error(w, "Ошибка выпуска JWT-токена", http.StatusInternalServerError)
				return
			} else {
				log.Printf("Вход пользователя: %s (JWT jti=%s)", rec.Username, claims.Jti)
			}
			http.Redirect(w, r, nextTarget, http.StatusSeeOther)
			return
		}

		time.Sleep(350 * time.Millisecond)
		s.render(w, "login.html", http.StatusUnauthorized, AuthPageData{
			Title:    "Вход — local-cloud",
			Error:    "Неверный логин или пароль",
			Username: username,
			Next:     nextTarget,
		})

	default:
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
	}
}

func (s *CloudServer) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}

	if sess, ok := s.authenticateRequest(r); ok {
		s.jwt.Revoke(sess.Claims.Jti, sess.Claims.Exp)
	}

	http.SetCookie(w, &http.Cookie{
		Name:     jwtCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})

	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *CloudServer) handleTokenRefresh(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.Method != http.MethodPost {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}

	s.jwt.Revoke(sess.Claims.Jti, sess.Claims.Exp)
	token, claims, err := s.issueJWTCookie(w, sess.Username, sess.IsAdmin)
	if err != nil {
		http.Error(w, "Ошибка обновления токена", http.StatusInternalServerError)
		return
	}

	if r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      token,
			"jti":        claims.Jti,
			"expires_at": time.Unix(claims.Exp, 0).Local().Format("02.01.2006 15:04"),
		})
		return
	}

	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *CloudServer) handleAPIToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}

	var username, password string
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		var body struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"некорректный JSON"}`))
			return
		}
		username = strings.TrimSpace(body.Username)
		password = body.Password
	} else {
		username = strings.TrimSpace(r.FormValue("username"))
		password = r.FormValue("password")
	}

	var sub string
	var isAdmin bool
	if isAdminCredentials(username, password) {
		sub = adminUsername
		isAdmin = true
	} else if rec, ok := s.users.Verify(username, password); ok {
		sub = rec.Username
		isAdmin = false
	} else {
		time.Sleep(350 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"неверный логин или пароль"}`))
		return
	}

	token, claims, err := s.jwt.Issue(sub, isAdmin)
	if err != nil {
		http.Error(w, "Ошибка выпуска токена", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"token":      token,
		"token_type": "Bearer",
		"username":   claims.Sub,
		"role":       claims.Role,
		"is_admin":   claims.IsAdmin,
		"jti":        claims.Jti,
		"iat":        claims.Iat,
		"exp":        claims.Exp,
		"expires_at": time.Unix(claims.Exp, 0).UTC().Format(time.RFC3339),
	})
}

func (s *CloudServer) handleAPIMe(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.Method != http.MethodGet {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"username":   sess.Username,
		"role":       sess.Role,
		"is_admin":   sess.IsAdmin,
		"jti":        sess.Claims.Jti,
		"iat":        sess.Claims.Iat,
		"exp":        sess.Claims.Exp,
		"expires_at": time.Unix(sess.Claims.Exp, 0).UTC().Format(time.RFC3339),
		"token":      sess.Token,
	})
}

func isGDriveSource(raw string) bool {
	return strings.EqualFold(strings.TrimSpace(raw), "gdrive")
}

func requestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "localhost:8080"
	}
	return scheme + "://" + host
}

func driveWorkspaceBadge(mimeType string) string {
	switch mimeType {
	case "application/vnd.google-apps.document":
		return "GDOC"
	case "application/vnd.google-apps.spreadsheet":
		return "GSHEET"
	case "application/vnd.google-apps.presentation":
		return "GSLIDE"
	case "application/vnd.google-apps.drawing":
		return "GDRAW"
	default:
		return ""
	}
}

func (s *CloudServer) handleGoogleConnect(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}
	returnURL := requestOrigin(r) + "/?source=gdrive"
	authURL, err := s.gdrive.StartAuthURL(sess.Username, returnURL)
	if err != nil {
		http.Redirect(w, r, "/?source=gdrive&gerr="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, authURL, http.StatusSeeOther)
}

func (s *CloudServer) handleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}

	if gErr := strings.TrimSpace(r.URL.Query().Get("error")); gErr != "" {
		http.Redirect(w, r, "/?source=gdrive&gerr="+url.QueryEscape("Google OAuth отменён: "+gErr), http.StatusSeeOther)
		return
	}

	state := strings.TrimSpace(r.URL.Query().Get("state"))
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if state == "" || code == "" {
		http.Error(w, "Отсутствуют параметры state или code от Google OAuth", http.StatusBadRequest)
		return
	}

	username, returnURL, err := s.gdrive.CompleteAuth(state, code)
	if err != nil {
		target := "/?source=gdrive&gerr=" + url.QueryEscape(err.Error())
		if returnURL != "" {
			target = returnURL + "&gerr=" + url.QueryEscape(err.Error())
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}

	log.Printf("[%s] Привязан Google-аккаунт для Google Диска", username)
	if returnURL == "" {
		returnURL = "/?source=gdrive"
	}
	http.Redirect(w, r, returnURL, http.StatusSeeOther)
}

func (s *CloudServer) handleGoogleDisconnect(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.Method != http.MethodPost {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}
	_ = s.gdrive.Disconnect(sess.Username)
	log.Printf("[%s] Отвязан Google-аккаунт", sess.Username)
	if r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
		return
	}
	http.Redirect(w, r, "/?source=gdrive", http.StatusSeeOther)
}

func (s *CloudServer) handleAPIGoogleStatus(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.Method != http.MethodGet {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}
	st := s.gdrive.AccountStatus(sess.Username, true)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(st)
}

func (s *CloudServer) handleIndex(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	gStatus := s.gdrive.AccountStatus(sess.Username, false)
	gErr := strings.TrimSpace(r.URL.Query().Get("gerr"))

	if isGDriveSource(r.URL.Query().Get("source")) {
		s.handleIndexGDrive(w, r, sess, gStatus, gErr)
		return
	}

	baseRoot, err := s.userRoot(sess)
	if err != nil {
		http.Error(w, "Ошибка доступа к хранилищу: "+err.Error(), http.StatusInternalServerError)
		return
	}

	reqDir := r.URL.Query().Get("dir")
	absDir, cleanDir, err := safeJoin(baseRoot, reqDir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		http.Error(w, "Папка не найдена", http.StatusNotFound)
		return
	}

	dirEntries, err := os.ReadDir(absDir)
	if err != nil {
		http.Error(w, "Ошибка чтения папки: "+err.Error(), http.StatusInternalServerError)
		return
	}

	entries := make([]FileEntry, 0, len(dirEntries))
	totalFiles, totalDirs := 0, 0

	for _, de := range dirEntries {
		diskName := de.Name()
		if strings.HasSuffix(diskName, ".part") || strings.HasSuffix(diskName, ".tmp") {
			continue
		}

		fi, err := de.Info()
		if err != nil {
			continue
		}

		displayName := diskName
		if !de.IsDir() && strings.HasSuffix(diskName, storedBlobSuffix) {
			displayName = strings.TrimSuffix(diskName, storedBlobSuffix)
		}

		relPath := displayName
		if cleanDir != "" {
			relPath = cleanDir + "/" + displayName
		}

		sizeHuman := "—"
		if de.IsDir() {
			totalDirs++
		} else {
			totalFiles++
			sizeHuman = formatBytes(fi.Size())
		}

		var targets []string
		if !de.IsDir() {
			targets = conversionTargets(displayName)
		}

		canEdit := !de.IsDir() && isEditableTextFile(displayName) && fi.Size() <= maxEditableTextBytes

		entries = append(entries, FileEntry{
			Name:           displayName,
			IsDir:          de.IsDir(),
			SizeHuman:      sizeHuman,
			ModTime:        fi.ModTime().Format("02.01.2006 15:04"),
			RelPath:        relPath,
			CanEdit:        canEdit,
			CanConvert:     len(targets) > 0,
			ConvertTargets: strings.Join(targets, ","),
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	hasParent := cleanDir != ""
	parentDir := ""
	if hasParent {
		parent := path.Dir(cleanDir)
		if parent == "." {
			parent = ""
		}
		parentDir = parent
	}

	title := "local-cloud"
	if cleanDir != "" {
		title = cleanDir + " — local-cloud"
	}

	scopeLabel := "личные файлы"
	if sess.IsAdmin {
		scopeLabel = "все файлы"
	}

	data := PageData{
		Title:             title,
		Source:            "local",
		IsGDrive:          false,
		SourceQuery:       "",
		CurrentDir:        cleanDir,
		ParentDir:         parentDir,
		HasParent:         hasParent,
		Breadcrumbs:       buildBreadcrumbs(cleanDir),
		Entries:           entries,
		TotalFiles:        totalFiles,
		TotalDirs:         totalDirs,
		ScopeLabel:        scopeLabel,
		Username:          sess.Username,
		Role:              sess.Role,
		IsAdmin:           sess.IsAdmin,
		JWTToken:          sess.Token,
		JWTExpires:        time.Unix(sess.Claims.Exp, 0).Local().Format("02.01.2006 15:04"),
		JWTID:             sess.Claims.Jti,
		GDriveConfigured:  gStatus.Configured,
		GDriveConnected:   gStatus.Connected,
		GDriveEmail:       gStatus.Email,
		GDriveRedirectURI: gStatus.RedirectURI,
		GDriveCredsPath:   gStatus.CredsPath,
		GDriveError:       gErr,
	}

	s.render(w, "index.html", http.StatusOK, data)
}

func (s *CloudServer) handleIndexGDrive(w http.ResponseWriter, r *http.Request, sess AuthSession, gStatus GoogleAccountStatus, gErr string) {
	reqDir := strings.TrimSpace(r.URL.Query().Get("dir"))
	searchQuery := strings.TrimSpace(r.URL.Query().Get("q"))

	data := PageData{
		Title:             "Google Диск — local-cloud",
		Source:            "gdrive",
		IsGDrive:          true,
		SourceQuery:       "&source=gdrive",
		SearchQuery:       searchQuery,
		CurrentDir:        reqDir,
		ScopeLabel:        "Google Диск",
		Username:          sess.Username,
		Role:              sess.Role,
		IsAdmin:           sess.IsAdmin,
		JWTToken:          sess.Token,
		JWTExpires:        time.Unix(sess.Claims.Exp, 0).Local().Format("02.01.2006 15:04"),
		JWTID:             sess.Claims.Jti,
		GDriveConfigured:  gStatus.Configured,
		GDriveConnected:   gStatus.Connected,
		GDriveEmail:       gStatus.Email,
		GDriveRedirectURI: gStatus.RedirectURI,
		GDriveCredsPath:   gStatus.CredsPath,
		GDriveError:       gErr,
	}

	if gStatus.Email != "" {
		data.ScopeLabel = gStatus.Email
	}

	if !gStatus.Connected {
		s.render(w, "index.html", http.StatusOK, data)
		return
	}

	files, err := s.gdrive.ListFiles(sess.Username, reqDir, searchQuery)
	if err != nil {
		data.GDriveError = err.Error()
		s.render(w, "index.html", http.StatusOK, data)
		return
	}

	if searchQuery == "" && reqDir != "" && reqDir != "root" {
		crumbs, parentID := s.gdrive.BuildBreadcrumbs(sess.Username, reqDir)
		data.Breadcrumbs = crumbs
		data.ParentDir = parentID
		data.HasParent = len(crumbs) > 0
		if len(crumbs) > 0 {
			data.Title = crumbs[len(crumbs)-1].Name + " — Google Диск"
		}
	}

	entries := make([]FileEntry, 0, len(files))
	totalFiles, totalDirs := 0, 0

	for _, f := range files {
		isDir := f.MimeType == googleFolderMime
		sizeNum := parseDriveSize(f.Size)
		sizeHuman := "—"
		badge := ""
		var targets []string
		canEdit := false

		if isDir {
			totalDirs++
		} else {
			totalFiles++
			_, logicalName, isExport := googleWorkspaceExportSpec(f.MimeType, f.Name)
			badge = driveWorkspaceBadge(f.MimeType)
			if sizeNum > 0 {
				sizeHuman = formatBytes(sizeNum)
			} else if isExport {
				sizeHuman = "Docs"
			}
			targets = conversionTargets(logicalName)
			canEdit = !isExport && isEditableTextFile(f.Name) && sizeNum <= maxEditableTextBytes
		}

		entries = append(entries, FileEntry{
			Name:           f.Name,
			Badge:          badge,
			IsDir:          isDir,
			SizeHuman:      sizeHuman,
			ModTime:        formatDriveModTime(f.ModifiedTime),
			RelPath:        f.ID,
			CanEdit:        canEdit,
			CanConvert:     len(targets) > 0,
			ConvertTargets: strings.Join(targets, ","),
		})
	}

	data.Entries = entries
	data.TotalFiles = totalFiles
	data.TotalDirs = totalDirs

	s.render(w, "index.html", http.StatusOK, data)
}

func (s *CloudServer) handleUpload(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.Method != http.MethodPost {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}

	if isGDriveSource(r.URL.Query().Get("source")) {
		s.handleUploadGDrive(w, r, sess)
		return
	}

	baseRoot, err := s.userRoot(sess)
	if err != nil {
		http.Error(w, "Ошибка хранилища: "+err.Error(), http.StatusInternalServerError)
		return
	}

	reqDir := r.URL.Query().Get("dir")
	autoConvertRule := strings.TrimSpace(r.URL.Query().Get("autoconvert"))
	absDir, cleanDir, err := safeJoin(baseRoot, reqDir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	reader, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "Неверный multipart запрос: "+err.Error(), http.StatusBadRequest)
		return
	}

	uploadedCount := 0

	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			http.Error(w, "Ошибка чтения потока: "+err.Error(), http.StatusInternalServerError)
			return
		}

		rawName := part.FileName()
		if rawName == "" {
			_ = part.Close()
			continue
		}

		safeName := sanitizeUploadFilename(rawName)
		if safeName == "" {
			_ = part.Close()
			continue
		}

		finalPath := uniqueStoredBlobPath(absDir, safeName)
		tmpPath := finalPath + ".part"

		dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			_ = part.Close()
			http.Error(w, "Не удалось создать файл на диске: "+err.Error(), http.StatusInternalServerError)
			return
		}

		_, copyErr := io.Copy(dst, part)
		closeErr := dst.Close()
		_ = part.Close()

		if copyErr != nil || closeErr != nil {
			_ = os.Remove(tmpPath)
			http.Error(w, "Ошибка записи файла (возможно, соединение оборвалось)", http.StatusInternalServerError)
			return
		}

		convertedSaved := false
		if targetExt, ok := matchAutoConvertRule(autoConvertRule, safeName); ok {
			if convBytes, convName, convErr := convertFileToBytes(s.templates, tmpPath, safeName, targetExt); convErr == nil {
				convFinal := uniqueStoredBlobPath(absDir, convName)
				convTmp := convFinal + ".part"
				if wErr := os.WriteFile(convTmp, convBytes, 0600); wErr == nil {
					if rErr := os.Rename(convTmp, convFinal); rErr == nil {
						_ = os.Remove(tmpPath)
						finalPath = convFinal
						convertedSaved = true
					} else {
						_ = os.Remove(convTmp)
					}
				}
			}
		}

		if !convertedSaved {
			if err := os.Rename(tmpPath, finalPath); err != nil {
				_ = os.Remove(tmpPath)
				http.Error(w, "Ошибка сохранения файла: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}

		uploadedCount++
		log.Printf("[%s] Загружен файл: %s", sess.Username, finalPath)
	}

	if r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprintf(w, `{"status":"ok","uploaded":%d}`, uploadedCount)
		return
	}

	redirectToDir(w, r, cleanDir)
}

func (s *CloudServer) handleUploadGDrive(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	parentID := strings.TrimSpace(r.URL.Query().Get("dir"))
	autoConvertRule := strings.TrimSpace(r.URL.Query().Get("autoconvert"))

	reader, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "Неверный multipart запрос: "+err.Error(), http.StatusBadRequest)
		return
	}

	uploadedCount := 0

	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			http.Error(w, "Ошибка чтения потока: "+err.Error(), http.StatusInternalServerError)
			return
		}

		rawName := part.FileName()
		if rawName == "" {
			_ = part.Close()
			continue
		}

		safeName := sanitizeUploadFilename(rawName)
		if safeName == "" {
			_ = part.Close()
			continue
		}

		tf, err := os.CreateTemp("", "lc-gup-*")
		if err != nil {
			_ = part.Close()
			http.Error(w, "Не удалось создать временный файл: "+err.Error(), http.StatusInternalServerError)
			return
		}
		tmpPath := tf.Name()

		written, copyErr := io.Copy(tf, part)
		closeErr := tf.Close()
		_ = part.Close()

		if copyErr != nil || closeErr != nil {
			_ = os.Remove(tmpPath)
			http.Error(w, "Ошибка чтения загружаемого файла", http.StatusInternalServerError)
			return
		}

		uploaded := false
		if targetExt, ok := matchAutoConvertRule(autoConvertRule, safeName); ok {
			if convBytes, convName, convErr := convertFileToBytes(s.templates, tmpPath, safeName, targetExt); convErr == nil {
				if _, upErr := s.gdrive.UploadFile(sess.Username, parentID, convName, bytes.NewReader(convBytes), int64(len(convBytes))); upErr != nil {
					_ = os.Remove(tmpPath)
					http.Error(w, "Ошибка загрузки в Google Диск: "+upErr.Error(), http.StatusBadGateway)
					return
				}
				uploaded = true
			}
		}

		if !uploaded {
			f, oErr := os.Open(tmpPath)
			if oErr != nil {
				_ = os.Remove(tmpPath)
				http.Error(w, "Не удалось открыть временный файл: "+oErr.Error(), http.StatusInternalServerError)
				return
			}
			_, upErr := s.gdrive.UploadFile(sess.Username, parentID, safeName, f, written)
			_ = f.Close()
			if upErr != nil {
				_ = os.Remove(tmpPath)
				http.Error(w, "Ошибка загрузки в Google Диск: "+upErr.Error(), http.StatusBadGateway)
				return
			}
		}

		_ = os.Remove(tmpPath)
		uploadedCount++
		log.Printf("[%s] Загружен файл в Google Диск: %s", sess.Username, safeName)
	}

	if r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprintf(w, `{"status":"ok","uploaded":%d}`, uploadedCount)
		return
	}

	redirectToSourceDir(w, r, "gdrive", parentID)
}

func (s *CloudServer) handlePreview(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.Method != http.MethodGet {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}

	reqPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if reqPath == "" {
		http.Error(w, "Не указан путь к файлу", http.StatusBadRequest)
		return
	}

	if isGDriveSource(r.URL.Query().Get("source")) {
		s.handlePreviewGDrive(w, r, sess, reqPath)
		return
	}

	baseRoot, err := s.userRoot(sess)
	if err != nil {
		http.Error(w, "Ошибка хранилища: "+err.Error(), http.StatusInternalServerError)
		return
	}

	absDiskPath, cleanRel, logicalName, info, err := resolveStoredPath(baseRoot, reqPath)
	if err != nil {
		if os.IsNotExist(err) {
			http.Error(w, "Файл не найден", http.StatusNotFound)
		} else {
			http.Error(w, err.Error(), http.StatusForbidden)
		}
		return
	}
	if info.IsDir() {
		http.Error(w, "Файл не найден", http.StatusNotFound)
		return
	}

	backDir := path.Dir(cleanRel)
	if backDir == "." {
		backDir = ""
	}
	s.serveDocumentPreviewFromFile(w, r, sess, "local", cleanRel, absDiskPath, logicalName, backDir, info.Size(), info.ModTime().Format("02.01.2006 15:04"), true)
}

func (s *CloudServer) handlePreviewGDrive(w http.ResponseWriter, r *http.Request, sess AuthSession, fileID string) {
	meta, err := s.gdrive.GetFileMeta(sess.Username, fileID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if meta.MimeType == googleFolderMime {
		http.Error(w, "Папку нельзя открыть в просмотрщике", http.StatusBadRequest)
		return
	}

	_, logicalName, isExport := googleWorkspaceExportSpec(meta.MimeType, meta.Name)
	tmpPath, lName, size, err := s.gdrive.DownloadToTempFile(sess.Username, meta, maxDocXMLBytes)
	if err != nil {
		http.Error(w, "Не удалось загрузить файл из Google Диска: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer os.Remove(tmpPath)

	if lName != "" {
		logicalName = lName
	}

	backDir := ""
	if len(meta.Parents) > 0 {
		backDir = meta.Parents[0]
	}

	s.serveDocumentPreviewFromFile(w, r, sess, "gdrive", meta.ID, tmpPath, logicalName, backDir, size, formatDriveModTime(meta.ModifiedTime), !isExport)
}

func (s *CloudServer) serveDocumentPreviewFromFile(w http.ResponseWriter, r *http.Request, sess AuthSession, source, itemRef, absDiskPath, logicalName, backDir string, size int64, modTime string, allowEdit bool) {
	res, parseErr := renderDocumentPreview(absDiskPath, logicalName)

	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; img-src 'self' data:; style-src 'self' https://fonts.googleapis.com; font-src 'self' https://fonts.gstatic.com;")

	targets := conversionTargets(logicalName)

	canEdit := false
	rawText := ""
	if allowEdit && parseErr == nil && isEditableTextFile(logicalName) && size <= maxEditableTextBytes {
		if txt, ok, err := readEditableText(absDiskPath); err == nil && ok {
			canEdit = true
			rawText = txt
		}
	}
	startEdit := canEdit && r.URL.Query().Get("edit") == "1"

	isGD := source == "gdrive"
	sourceQuery := ""
	backURL := "/"
	if isGD {
		sourceQuery = "&source=gdrive"
		if backDir != "" && backDir != "root" {
			backURL = "/?source=gdrive&dir=" + url.QueryEscape(backDir)
		} else {
			backURL = "/?source=gdrive"
		}
	} else if backDir != "" {
		backURL = "/?dir=" + url.QueryEscape(backDir)
	}

	data := ViewerPageData{
		Title:          logicalName + " — local-cloud",
		Source:         source,
		IsGDrive:       isGD,
		SourceQuery:    sourceQuery,
		FileName:       logicalName,
		DocFormat:      res.Format,
		ViewKind:       res.ViewKind,
		IsWide:         res.IsWide,
		IsCode:         res.IsCode,
		MetaExtra:      res.MetaExtra,
		SizeHuman:      formatBytes(size),
		ModTime:        modTime,
		RelPath:        itemRef,
		BackDir:        backDir,
		BackURL:        backURL,
		Username:       sess.Username,
		IsAdmin:        sess.IsAdmin,
		CanEdit:        canEdit,
		StartEdit:      startEdit,
		RawText:        rawText,
		CanConvert:     len(targets) > 0,
		ConvertTargets: strings.Join(targets, ","),
		DocBlocks:      res.DocBlocks,
		SheetsData:     res.SheetsData,
		SlidesData:     res.SlidesData,
		CodeData:       res.CodeData,
		TextData:       res.TextData,
	}
	if parseErr != nil {
		data.Error = parseErr.Error()
	}

	s.render(w, "viewer.html", http.StatusOK, data)
}

func (s *CloudServer) handleSave(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.Method != http.MethodPost {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxEditableTextBytes+256*1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Слишком большой размер файла или ошибка запроса", http.StatusRequestEntityTooLarge)
		return
	}

	reqPath := strings.TrimSpace(r.FormValue("path"))
	if reqPath == "" {
		http.Error(w, "Не указан путь к файлу", http.StatusBadRequest)
		return
	}

	content := r.FormValue("content")
	if len(content) > maxEditableTextBytes {
		http.Error(w, "Файл превышает допустимый размер для редактирования (2 МБ)", http.StatusRequestEntityTooLarge)
		return
	}

	if isGDriveSource(r.FormValue("source")) {
		updated, err := s.gdrive.UpdateFileText(sess.Username, reqPath, content)
		if err != nil {
			http.Error(w, "Ошибка сохранения в Google Диск: "+err.Error(), http.StatusBadGateway)
			return
		}
		log.Printf("[%s] Сохранён файл на Google Диске: %s", sess.Username, updated.Name)
		sizeHuman := formatBytes(int64(len(content)))
		if sz := parseDriveSize(updated.Size); sz > 0 {
			sizeHuman = formatBytes(sz)
		}
		modTime := formatDriveModTime(updated.ModifiedTime)
		if r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":   "ok",
				"size":     sizeHuman,
				"mod_time": modTime,
			})
			return
		}
		http.Redirect(w, r, "/preview?source=gdrive&path="+url.QueryEscape(reqPath), http.StatusSeeOther)
		return
	}

	baseRoot, err := s.userRoot(sess)
	if err != nil {
		http.Error(w, "Ошибка хранилища: "+err.Error(), http.StatusInternalServerError)
		return
	}

	absDiskPath, cleanRel, logicalName, info, err := resolveStoredPath(baseRoot, reqPath)
	if err != nil {
		if os.IsNotExist(err) {
			http.Error(w, "Файл не найден", http.StatusNotFound)
		} else {
			http.Error(w, err.Error(), http.StatusForbidden)
		}
		return
	}
	if info.IsDir() {
		http.Error(w, "Папки нельзя редактировать", http.StatusBadRequest)
		return
	}
	if !isEditableTextFile(logicalName) {
		http.Error(w, "Этот тип файла не поддерживает текстовое редактирование", http.StatusBadRequest)
		return
	}

	tmpPath := absDiskPath + ".part"
	if err := os.WriteFile(tmpPath, []byte(content), 0600); err != nil {
		http.Error(w, "Не удалось записать файл: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := os.Rename(tmpPath, absDiskPath); err != nil {
		_ = os.Remove(tmpPath)
		http.Error(w, "Ошибка сохранения файла: "+err.Error(), http.StatusInternalServerError)
		return
	}

	log.Printf("[%s] Сохранён текстовый файл: %s", sess.Username, absDiskPath)

	updatedInfo, statErr := os.Stat(absDiskPath)
	sizeHuman := formatBytes(int64(len(content)))
	modTime := time.Now().Format("02.01.2006 15:04")
	if statErr == nil {
		sizeHuman = formatBytes(updatedInfo.Size())
		modTime = updatedInfo.ModTime().Format("02.01.2006 15:04")
	}

	if r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   "ok",
			"size":     sizeHuman,
			"mod_time": modTime,
		})
		return
	}

	http.Redirect(w, r, "/preview?path="+url.QueryEscape(cleanRel), http.StatusSeeOther)
}

func (s *CloudServer) handleConvert(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.Method != http.MethodPost {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}

	reqPath := strings.TrimSpace(r.FormValue("path"))
	target := strings.TrimSpace(r.FormValue("target"))
	mode := strings.TrimSpace(r.FormValue("mode"))
	currentDir := strings.TrimSpace(r.FormValue("dir"))

	if reqPath == "" || target == "" {
		http.Error(w, "Не указан файл или целевой формат", http.StatusBadRequest)
		return
	}

	if isGDriveSource(r.FormValue("source")) {
		meta, err := s.gdrive.GetFileMeta(sess.Username, reqPath)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if meta.MimeType == googleFolderMime {
			http.Error(w, "Папки нельзя конвертировать", http.StatusBadRequest)
			return
		}

		tmpPath, logicalName, _, err := s.gdrive.DownloadToTempFile(sess.Username, meta, maxDocXMLBytes)
		if err != nil {
			http.Error(w, "Не удалось скачать файл из Google Диска: "+err.Error(), http.StatusBadGateway)
			return
		}
		defer os.Remove(tmpPath)

		convBytes, convName, err := convertFileToBytes(s.templates, tmpPath, logicalName, target)
		if err != nil {
			http.Error(w, "Ошибка конвертации: "+err.Error(), http.StatusBadRequest)
			return
		}

		if mode == "download" {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", url.PathEscape(convName)))
			http.ServeContent(w, r, convName, time.Now(), bytes.NewReader(convBytes))
			return
		}

		parentID := currentDir
		if parentID == "" && len(meta.Parents) > 0 {
			parentID = meta.Parents[0]
		}
		uploaded, err := s.gdrive.UploadFile(sess.Username, parentID, convName, bytes.NewReader(convBytes), int64(len(convBytes)))
		if err != nil {
			http.Error(w, "Не удалось сохранить в Google Диск: "+err.Error(), http.StatusBadGateway)
			return
		}

		log.Printf("[%s] Конвертирован файл в Google Диске %s -> %s", sess.Username, logicalName, uploaded.Name)

		if r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "ok",
				"file":   uploaded.Name,
			})
			return
		}
		redirectToSourceDir(w, r, "gdrive", parentID)
		return
	}

	baseRoot, err := s.userRoot(sess)
	if err != nil {
		http.Error(w, "Ошибка хранилища: "+err.Error(), http.StatusInternalServerError)
		return
	}

	absDiskPath, cleanRel, logicalName, info, err := resolveStoredPath(baseRoot, reqPath)
	if err != nil {
		if os.IsNotExist(err) {
			http.Error(w, "Файл не найден", http.StatusNotFound)
		} else {
			http.Error(w, err.Error(), http.StatusForbidden)
		}
		return
	}
	if info.IsDir() {
		http.Error(w, "Папки нельзя конвертировать", http.StatusBadRequest)
		return
	}

	convBytes, convName, err := convertFileToBytes(s.templates, absDiskPath, logicalName, target)
	if err != nil {
		http.Error(w, "Ошибка конвертации: "+err.Error(), http.StatusBadRequest)
		return
	}

	if mode == "download" {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", url.PathEscape(convName)))
		http.ServeContent(w, r, convName, time.Now(), bytes.NewReader(convBytes))
		return
	}

	dstDirRel := path.Dir(cleanRel)
	if dstDirRel == "." {
		dstDirRel = ""
	}
	absDstDir, cleanDstDir, err := safeJoin(baseRoot, dstDirRel)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	finalPath := uniqueStoredBlobPath(absDstDir, convName)
	tmpPath := finalPath + ".part"
	if err := os.WriteFile(tmpPath, convBytes, 0600); err != nil {
		http.Error(w, "Не удалось записать результат: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		http.Error(w, "Ошибка сохранения результата: "+err.Error(), http.StatusInternalServerError)
		return
	}

	log.Printf("[%s] Конвертирован файл %s -> %s", sess.Username, logicalName, finalPath)

	if r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"file":   strings.TrimSuffix(filepath.Base(finalPath), storedBlobSuffix),
		})
		return
	}

	if currentDir != "" {
		_, cleanCurrent, _ := safeJoin(baseRoot, currentDir)
		redirectToDir(w, r, cleanCurrent)
		return
	}
	redirectToDir(w, r, cleanDstDir)
}

func (s *CloudServer) handleDownload(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}

	reqPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if reqPath == "" {
		http.Error(w, "Не указан путь к файлу", http.StatusBadRequest)
		return
	}

	inline := r.URL.Query().Get("inline") == "1"

	if isGDriveSource(r.URL.Query().Get("source")) {
		meta, err := s.gdrive.GetFileMeta(sess.Username, reqPath)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if meta.MimeType == googleFolderMime {
			http.Error(w, "Файл не найден", http.StatusNotFound)
			return
		}

		_, logicalName, _ := googleWorkspaceExportSpec(meta.MimeType, meta.Name)
		if inline && r.Method == http.MethodGet && isPreviewableDoc(logicalName) {
			s.handlePreviewGDrive(w, r, sess, meta.ID)
			return
		}

		resp, lName, ct, err := s.gdrive.OpenContent(sess.Username, meta, r.Header.Get("Range"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()

		w.Header().Set("X-Content-Type-Options", "nosniff")
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		if cl := resp.Header.Get("Content-Length"); cl != "" {
			w.Header().Set("Content-Length", cl)
		}
		if cr := resp.Header.Get("Content-Range"); cr != "" {
			w.Header().Set("Content-Range", cr)
		}
		if ar := resp.Header.Get("Accept-Ranges"); ar != "" {
			w.Header().Set("Accept-Ranges", ar)
		}

		if inline {
			if strings.HasPrefix(ct, "image/svg+xml") {
				w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
			}
			w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename*=UTF-8''%s", url.PathEscape(lName)))
		} else {
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", url.PathEscape(lName)))
		}

		w.WriteHeader(resp.StatusCode)
		if r.Method != http.MethodHead {
			_, _ = io.Copy(w, resp.Body)
		}
		return
	}

	baseRoot, err := s.userRoot(sess)
	if err != nil {
		http.Error(w, "Ошибка хранилища: "+err.Error(), http.StatusInternalServerError)
		return
	}

	absDiskPath, cleanRel, logicalName, info, err := resolveStoredPath(baseRoot, reqPath)
	if err != nil {
		if os.IsNotExist(err) {
			http.Error(w, "Файл не найден", http.StatusNotFound)
		} else {
			http.Error(w, err.Error(), http.StatusForbidden)
		}
		return
	}
	if info.IsDir() {
		http.Error(w, "Файл не найден", http.StatusNotFound)
		return
	}

	if inline && r.Method == http.MethodGet && isPreviewableDoc(logicalName) {
		backDir := path.Dir(cleanRel)
		if backDir == "." {
			backDir = ""
		}
		s.serveDocumentPreviewFromFile(w, r, sess, "local", cleanRel, absDiskPath, logicalName, backDir, info.Size(), info.ModTime().Format("02.01.2006 15:04"), true)
		return
	}

	f, err := os.Open(absDiskPath)
	if err != nil {
		http.Error(w, "Не удалось открыть файл: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()

	w.Header().Set("X-Content-Type-Options", "nosniff")

	if inline {
		ct := detectContentType(logicalName, f)
		w.Header().Set("Content-Type", ct)
		if strings.HasPrefix(ct, "image/svg+xml") {
			w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename*=UTF-8''%s", url.PathEscape(logicalName)))
	} else {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", url.PathEscape(logicalName)))
	}

	http.ServeContent(w, r, logicalName, info.ModTime(), f)
}

func (s *CloudServer) handleMkdir(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.Method != http.MethodPost {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}

	currentDir := strings.TrimSpace(r.FormValue("dir"))
	folderName := strings.TrimSpace(r.FormValue("name"))

	if folderName == "" || strings.ContainsAny(folderName, `/\:*?"<>|`) || folderName == "." || folderName == ".." {
		http.Error(w, "Некорректное имя папки", http.StatusBadRequest)
		return
	}

	if isGDriveSource(r.FormValue("source")) {
		if _, err := s.gdrive.CreateFolder(sess.Username, currentDir, folderName); err != nil {
			http.Error(w, "Не удалось создать папку в Google Диске: "+err.Error(), http.StatusBadGateway)
			return
		}
		redirectToSourceDir(w, r, "gdrive", currentDir)
		return
	}

	baseRoot, err := s.userRoot(sess)
	if err != nil {
		http.Error(w, "Ошибка хранилища: "+err.Error(), http.StatusInternalServerError)
		return
	}

	targetRel := folderName
	if currentDir != "" {
		targetRel = currentDir + "/" + folderName
	}

	absTarget, _, err := safeJoin(baseRoot, targetRel)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	if _, err := os.Stat(absTarget + storedBlobSuffix); err == nil {
		http.Error(w, "Файл с таким именем уже существует", http.StatusConflict)
		return
	}

	if err := os.MkdirAll(absTarget, 0755); err != nil {
		http.Error(w, "Не удалось создать папку: "+err.Error(), http.StatusInternalServerError)
		return
	}

	_, cleanCurrent, _ := safeJoin(baseRoot, currentDir)
	redirectToDir(w, r, cleanCurrent)
}

func (s *CloudServer) handleDelete(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	if r.Method != http.MethodPost {
		http.Error(w, "Метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}

	targetPath := strings.TrimSpace(r.FormValue("path"))
	currentDir := strings.TrimSpace(r.FormValue("dir"))

	if isGDriveSource(r.FormValue("source")) {
		if targetPath == "" || targetPath == "root" {
			http.Error(w, "Нельзя удалить корневую папку", http.StatusForbidden)
			return
		}
		if err := s.gdrive.TrashFile(sess.Username, targetPath); err != nil {
			http.Error(w, "Ошибка удаления в Google Диске: "+err.Error(), http.StatusBadGateway)
			return
		}
		redirectToSourceDir(w, r, "gdrive", currentDir)
		return
	}

	baseRoot, err := s.userRoot(sess)
	if err != nil {
		http.Error(w, "Ошибка хранилища: "+err.Error(), http.StatusInternalServerError)
		return
	}

	absDiskPath, _, _, _, err := resolveStoredPath(baseRoot, targetPath)
	if err != nil {
		if os.IsNotExist(err) {
			http.Error(w, "Объект не найден", http.StatusNotFound)
		} else {
			http.Error(w, err.Error(), http.StatusForbidden)
		}
		return
	}

	if absDiskPath == baseRoot {
		http.Error(w, "Нельзя удалить корневую папку", http.StatusForbidden)
		return
	}

	if err := os.RemoveAll(absDiskPath); err != nil {
		http.Error(w, "Ошибка удаления: "+err.Error(), http.StatusInternalServerError)
		return
	}

	_, cleanCurrent, _ := safeJoin(baseRoot, currentDir)
	redirectToDir(w, r, cleanCurrent)
}

func redirectToSourceDir(w http.ResponseWriter, r *http.Request, source, dir string) {
	if source == "gdrive" {
		if dir == "" || dir == "root" {
			http.Redirect(w, r, "/?source=gdrive", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/?source=gdrive&dir="+url.QueryEscape(dir), http.StatusSeeOther)
		return
	}
	redirectToDir(w, r, dir)
}

func detectContentType(filename string, f *os.File) string {
	ext := strings.ToLower(filepath.Ext(filename))
	if ct, ok := inlineMimeTypes[ext]; ok {
		return ct
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		if strings.HasPrefix(ct, "text/") && !strings.Contains(ct, "charset=") {
			ct += "; charset=utf-8"
		}
		return ct
	}

	var buf [512]byte
	n, err := f.Read(buf[:])
	_, _ = f.Seek(0, io.SeekStart)
	if (err == nil || err == io.EOF) && n > 0 {
		ct := http.DetectContentType(buf[:n])
		if strings.HasPrefix(ct, "text/") && !strings.Contains(ct, "charset=") {
			ct += "; charset=utf-8"
		}
		return ct
	}

	return "application/octet-stream"
}

func validateUsername(u string) error {
	runeLen := utf8.RuneCountInString(u)
	if runeLen < 3 || runeLen > 32 {
		return errors.New("логин должен быть длиной от 3 до 32 символов")
	}
	for _, r := range u {
		isLatin := r >= 'a' && r <= 'z'
		isCyrillic := (r >= 'а' && r <= 'я') || r == 'ё'
		isDigit := r >= '0' && r <= '9'
		if !isLatin && !isCyrillic && !isDigit && r != '_' && r != '-' {
			return errors.New("логин может содержать только латиницу, кириллицу, цифры, _ и -")
		}
	}
	if windowsReservedNames[u] {
		return errors.New("недопустимое имя пользователя")
	}
	return nil
}

func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	hashLen := sha256.Size
	numBlocks := (keyLen + hashLen - 1) / hashLen
	dk := make([]byte, 0, numBlocks*hashLen)

	var blockBuf [4]byte
	u := make([]byte, hashLen)
	t := make([]byte, hashLen)

	for block := 1; block <= numBlocks; block++ {
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		binary.BigEndian.PutUint32(blockBuf[:], uint32(block))
		mac.Write(blockBuf[:])
		u = mac.Sum(u[:0])
		copy(t, u)

		for i := 1; i < iter; i++ {
			mac.Reset()
			mac.Write(u)
			u = mac.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t...)
	}

	return dk[:keyLen]
}

func safeNextURL(raw string) string {
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, "/\\") {
		return "/"
	}
	if strings.HasPrefix(raw, "/login") || strings.HasPrefix(raw, "/logout") || strings.HasPrefix(raw, "/register") {
		return "/"
	}
	return raw
}

func sanitizeUploadFilename(rawName string) string {
	name := filepath.Base(strings.ReplaceAll(rawName, "\\", "/"))
	var sb strings.Builder
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`\/:*?"<>|`, r) {
			continue
		}
		sb.WriteRune(r)
	}
	name = strings.TrimSpace(sb.String())
	name = strings.TrimRight(name, ". ")
	if name == "" || name == "." || name == ".." {
		return ""
	}
	stem := strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
	if windowsReservedNames[stem] {
		name = "_" + name
	}
	return name
}

func uniqueStoredBlobPath(dir, logicalName string) string {
	pathTaken := func(name string) bool {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			return true
		}
		if _, err := os.Stat(filepath.Join(dir, name+storedBlobSuffix)); !os.IsNotExist(err) {
			return true
		}
		return false
	}

	if !pathTaken(logicalName) {
		return filepath.Join(dir, logicalName+storedBlobSuffix)
	}

	ext := filepath.Ext(logicalName)
	base := strings.TrimSuffix(logicalName, ext)
	for i := 1; ; i++ {
		candidate := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if !pathTaken(candidate) {
			return filepath.Join(dir, candidate+storedBlobSuffix)
		}
	}
}

func buildBreadcrumbs(cleanDir string) []Breadcrumb {
	if cleanDir == "" {
		return nil
	}
	parts := strings.Split(cleanDir, "/")
	crumbs := make([]Breadcrumb, 0, len(parts))
	acc := ""
	for _, p := range parts {
		if acc == "" {
			acc = p
		} else {
			acc += "/" + p
		}
		crumbs = append(crumbs, Breadcrumb{
			Name: p,
			Dir:  acc,
		})
	}
	return crumbs
}

func redirectToDir(w http.ResponseWriter, r *http.Request, cleanDir string) {
	if cleanDir == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/?dir="+url.QueryEscape(cleanDir), http.StatusSeeOther)
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func printStartupInfo(host string, port int, rootAbs string, userCount int, gdriveConfigured bool, redirURI string) {
	gdState := "не настроен (положи credentials.json рядом с main.go)"
	if gdriveConfigured {
		gdState = "готов к привязке аккаунта (OAuth 2.0)"
	}
	fmt.Println("----------------------------------------------------")
	fmt.Println("  local-cloud запущен")
	fmt.Printf("  Хранилище:     %s\n", rootAbs)
	fmt.Printf("  Пользователей: %d\n", userCount)
	fmt.Printf("  Google Диск:   %s\n", gdState)
	fmt.Printf("  OAuth Callback:%s\n", redirURI)
	fmt.Println("  Авторизация:   JWT HS256 (Cookie + Bearer)")
	fmt.Println("  Редактор:      TXT, MD, CSV, TSV, JSON, Go, C#, JS, конфиги и код")
	fmt.Println("  Документы:     DOCX, ODT, RTF, MD, XLSX, ODS, CSV, TSV, PPTX, ODP, PDF")
	fmt.Println("  Конвертация:   DOCX/ODT/RTF/MD/TXT, XLSX/ODS/CSV/TSV/JSON, PPTX/ODP, PNG/JPG/GIF")
	fmt.Println("  Админ-вход:    admin / admin (доступ ко всем файлам)")
	if userCount == 0 {
		fmt.Println("  Старт:         при открытии предложит создать пользователя (или /login для админа)")
	}
	if host == "" || host == "0.0.0.0" {
		fmt.Printf("  Локально:      http://localhost:%d\n", port)
		fmt.Printf("  По сети:       http://10.0.1.111:%d\n", port)
	} else {
		fmt.Printf("  URL:           http://%s:%d\n", host, port)
	}
	fmt.Println("----------------------------------------------------")
}
