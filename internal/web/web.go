package web

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cloud-slides/internal/db"
	"github.com/cloud-slides/internal/git"
	"github.com/cloud-slides/internal/importer"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/github"
)

//go:embed logo.png
var logoBytes []byte

type Server struct {
	addr        string
	db          *db.Client
	syncMgr     *git.SyncManager
	oauthConfig *oauth2.Config
	sessions    map[string]string // token -> userID
	sessionDur  time.Duration
}

func NewServer(addr string, client *db.Client, syncMgr *git.SyncManager, oauthClientID, oauthClientSecret, oauthRedirectURL string) *Server {
	var oauthConfig *oauth2.Config
	if oauthClientID != "" && oauthClientSecret != "" {
		oauthConfig = &oauth2.Config{
			ClientID:     oauthClientID,
			ClientSecret: oauthClientSecret,
			RedirectURL:  oauthRedirectURL,
			Scopes:       []string{"user:email", "read:user"},
			Endpoint:     github.Endpoint,
		}
	}

	return &Server{
		addr:        addr,
		db:          client,
		syncMgr:     syncMgr,
		oauthConfig: oauthConfig,
		sessions:    make(map[string]string),
		sessionDur:  24 * time.Hour,
	}
}

func (s *Server) Start() error {
	mux := http.NewServeMux()

	// Static routes
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/logo.png", s.handleLogo)
	mux.HandleFunc("/login", s.handleLogin)
	mux.HandleFunc("/logout", s.handleLogout)
	mux.HandleFunc("/auth/github", s.handleGitHubLogin)
	mux.HandleFunc("/auth/github/callback", s.handleGitHubCallback)
	mux.HandleFunc("/auth/demo", s.handleDemoLogin)
	mux.HandleFunc("/auth/login-local", s.handleLocalLogin)
	mux.HandleFunc("/auth/register", s.handleRegister)

	// App pages
	mux.HandleFunc("/dashboard", s.requireAuth(s.handleDashboardPage))
	mux.HandleFunc("/p/", s.handlePresentationView) // Public view link: /p/<id>
	mux.HandleFunc("/p/raw/", s.handlePresentationRaw) // Raw md link: /p/raw/<id>

	// API routes
	mux.HandleFunc("/api/presentations", s.requireAuthAPI(s.handleAPIPresentations))
	mux.HandleFunc("/api/presentations/", s.requireAuthAPI(s.handleAPIPresentationByID))
	mux.HandleFunc("/api/git-sources", s.requireAuthAPI(s.handleAPIGitSources))
	mux.HandleFunc("/api/import/google-slides", s.requireAuthAPI(s.handleAPIImportGoogleSlides))
	mux.HandleFunc("/api/import/pptx", s.requireAuthAPI(s.handleAPIImportPPTX))
	mux.HandleFunc("/api/users", s.requireAuthAPI(s.handleAPIUsers))
	mux.HandleFunc("/api/seed-multimedia-demo", s.requireAuthAPI(s.handleAPISeedMultimediaDemo))

	log.Printf("Starting HTTP Web Server on %s", s.addr)
	return http.ListenAndServe(s.addr, mux)
}

func (s *Server) handleLogo(w http.ResponseWriter, r *http.Request) {
	log.Printf("handleLogo served %d bytes", len(logoBytes))
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(logoBytes)
}

// Authentication middleware
func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie("session_token")
		if err != nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}

		userID, ok := s.sessions[cookie.Value]
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}

		// Inject userID into context
		ctx := context.WithValue(r.Context(), "userID", userID)
		next.ServeHTTP(w, r.WithContext(ctx))
	}
}

func (s *Server) requireAuthAPI(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie("session_token")
		if err != nil {
			http.Error(w, `{"error": "unauthorized"}`, http.StatusUnauthorized)
			return
		}

		userID, ok := s.sessions[cookie.Value]
		if !ok {
			http.Error(w, `{"error": "unauthorized"}`, http.StatusUnauthorized)
			return
		}

		ctx := context.WithValue(r.Context(), "userID", userID)
		next.ServeHTTP(w, r.WithContext(ctx))
	}
}

// HTML rendering engine helper
func renderTemplate(w http.ResponseWriter, tmplName string, data interface{}) {
	tmplSrc, ok := templates[tmplName]
	if !ok {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}

	t, err := template.New(tmplName).Parse(tmplSrc)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to parse template: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.Execute(w, data); err != nil {
		log.Printf("template execution failed: %v", err)
	}
}

// --- Route Handlers ---

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/logo.png" {
		s.handleLogo(w, r)
		return
	}
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	renderTemplate(w, "login.html", map[string]interface{}{
		"OAuthEnabled": s.oauthConfig != nil,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie("session_token")
	if err == nil {
		delete(s.sessions, cookie.Value)
	}

	// Expire cookie
	http.SetCookie(w, &http.Cookie{
		Name:     "session_token",
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) handleGitHubLogin(w http.ResponseWriter, r *http.Request) {
	if s.oauthConfig == nil {
		http.Error(w, "GitHub OAuth is not configured on this server", http.StatusBadRequest)
		return
	}
	state := uuid.New().String()
	// Store state or ignore for simple testing
	url := s.oauthConfig.AuthCodeURL(state)
	http.Redirect(w, r, url, http.StatusTemporaryRedirect)
}

func (s *Server) handleGitHubCallback(w http.ResponseWriter, r *http.Request) {
	if s.oauthConfig == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		http.Error(w, "missing code parameter", http.StatusBadRequest)
		return
	}

	token, err := s.oauthConfig.Exchange(r.Context(), code)
	if err != nil {
		http.Error(w, fmt.Sprintf("oauth exchange failed: %v", err), http.StatusInternalServerError)
		return
	}

	// Fetch GitHub user details
	client := s.oauthConfig.Client(r.Context(), token)
	resp, err := client.Get("https://api.github.com/user")
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to get user info: %v", err), http.StatusInternalServerError)
		return
	}
	defer resp.Body.Close()

	var ghUser struct {
		ID    int    `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ghUser); err != nil {
		http.Error(w, "failed to parse github profile", http.StatusInternalServerError)
		return
	}

	if ghUser.Email == "" {
		// Try fallback if email is private
		respEmails, err := client.Get("https://api.github.com/user/emails")
		if err == nil {
			defer respEmails.Body.Close()
			var emails []struct {
				Email    string `json:"email"`
				Primary  bool   `json:"primary"`
				Verified bool   `json:"verified"`
			}
			if err := json.NewDecoder(respEmails.Body).Decode(&emails); err == nil {
				for _, e := range emails {
					if e.Primary && e.Verified {
						ghUser.Email = e.Email
						break
					}
				}
			}
		}
	}

	if ghUser.Email == "" {
		ghUser.Email = fmt.Sprintf("%s@github.com", ghUser.Login)
	}

	// Find or create user
	user, err := s.db.GetUserByEmail(ghUser.Email)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if user == nil {
		name := ghUser.Name
		if name == "" {
			name = ghUser.Login
		}
		user, err = s.db.CreateUser(ghUser.Email, name, "github", fmt.Sprintf("%d", ghUser.ID))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	s.createSession(w, user.ID)
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (s *Server) handleDemoLogin(w http.ResponseWriter, r *http.Request) {
	// Create guest user
	email := "engineer@cloud-slides.local"
	user, err := s.db.GetUserByEmail(email)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if user == nil {
		user, err = s.db.CreateUser(email, "Staff Engineer", "demo", "demo-id")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// Auto seed multimedia presentation for demo user
		_, _ = s.db.SeedMultimediaDemo(user.ID)
	}

	s.createSession(w, user.ID)
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (s *Server) handleLocalLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var email, password string
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		var req struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		email = req.Email
		password = req.Password
	} else {
		email = r.FormValue("email")
		password = r.FormValue("password")
	}

	user, err := s.db.AuthenticateUser(email, password)
	if err != nil || user == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Invalid email or password"})
		return
	}

	s.createSession(w, user.ID)
	if strings.Contains(r.Header.Get("Accept"), "application/json") || strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "redirect": "/dashboard"})
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var email, name, password string
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		var req struct {
			Email    string `json:"email"`
			Name     string `json:"name"`
			Password string `json:"password"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		email = req.Email
		name = req.Name
		password = req.Password
	} else {
		email = r.FormValue("email")
		name = r.FormValue("name")
		password = r.FormValue("password")
	}

	if email == "" || password == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Email and password are required"})
		return
	}

	existing, _ := s.db.GetUserByEmail(email)
	if existing != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "User with this email already exists"})
		return
	}

	if name == "" {
		name = strings.Split(email, "@")[0]
	}

	user, err := s.db.CreateUserWithPassword(email, name, password, "local", "")
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	// Auto-seed multimedia presentation for new user
	_, _ = s.db.SeedMultimediaDemo(user.ID)

	s.createSession(w, user.ID)
	if strings.Contains(r.Header.Get("Accept"), "application/json") || strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "redirect": "/dashboard"})
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (s *Server) handleAPIUsers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		users, err := s.db.GetAllUsers()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(users)

	case http.MethodPost:
		var req struct {
			Email    string `json:"email"`
			Name     string `json:"name"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid payload", http.StatusBadRequest)
			return
		}
		if req.Email == "" {
			http.Error(w, "email is required", http.StatusBadRequest)
			return
		}
		existing, _ := s.db.GetUserByEmail(req.Email)
		if existing != nil {
			http.Error(w, "user with this email already exists", http.StatusConflict)
			return
		}
		if req.Name == "" {
			req.Name = strings.Split(req.Email, "@")[0]
		}
		user, err := s.db.CreateUserWithPassword(req.Email, req.Name, req.Password, "local", "")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// Seed multimedia presentation for new user
		_, _ = s.db.SeedMultimediaDemo(user.ID)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(user)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAPISeedMultimediaDemo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	userID := r.Context().Value("userID").(string)
	p, err := s.db.SeedMultimediaDemo(userID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(p)
}

func (s *Server) createSession(w http.ResponseWriter, userID string) {
	sessionToken := uuid.New().String()
	s.sessions[sessionToken] = userID

	http.SetCookie(w, &http.Cookie{
		Name:     "session_token",
		Value:    sessionToken,
		Path:     "/",
		Expires:  time.Now().Add(s.sessionDur),
		HttpOnly: true,
	})
}

// Render dashboard UI page
func (s *Server) handleDashboardPage(w http.ResponseWriter, r *http.Request) {
	userID := r.Context().Value("userID").(string)

	presentations, err := s.db.GetUserPresentations(userID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Auto seed multimedia presentation if user has no presentations yet
	if len(presentations) == 0 {
		if demo, err := s.db.SeedMultimediaDemo(userID); err == nil && demo != nil {
			presentations = append(presentations, *demo)
		}
	}

	gitSources, err := s.db.GetGitSources(userID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	users, err := s.db.GetAllUsers()
	if err != nil {
		log.Printf("Failed to get users: %v", err)
	}

	hostName := r.Host
	if strings.Contains(hostName, ":") {
		parts := strings.Split(hostName, ":")
		hostName = parts[0]
	}

	renderTemplate(w, "dashboard.html", map[string]interface{}{
		"Presentations": presentations,
		"GitSources":    gitSources,
		"Users":         users,
		"SSHCommand":    fmt.Sprintf("ssh -p 2222 %s", hostName),
	})
}

// Reveal.js based Slides Presentation Viewer
func (s *Server) handlePresentationView(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/p/")
	if id == "" {
		http.NotFound(w, r)
		return
	}

	p, err := s.db.GetPresentation(id)
	if err != nil || p == nil {
		http.NotFound(w, r)
		return
	}

	renderTemplate(w, "presentation.html", map[string]interface{}{
		"Title": p.Title,
		"ID":    p.ID,
	})
}

// Serves the raw markdown slides
func (s *Server) handlePresentationRaw(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/p/raw/")
	if id == "" {
		http.NotFound(w, r)
		return
	}

	p, err := s.db.GetPresentation(id)
	if err != nil || p == nil {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(p.Content))
}

// --- API Endpoints ---

func (s *Server) handleAPIPresentations(w http.ResponseWriter, r *http.Request) {
	userID := r.Context().Value("userID").(string)

	switch r.Method {
	case http.MethodGet:
		list, err := s.db.GetUserPresentations(userID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(list)

	case http.MethodPost:
		var req struct {
			Title   string `json:"title"`
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request payload", http.StatusBadRequest)
			return
		}

		p, err := s.db.CreatePresentation(userID, req.Title, req.Content, "local", nil, "")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(p)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAPIPresentationByID(w http.ResponseWriter, r *http.Request) {
	userID := r.Context().Value("userID").(string)
	id := strings.TrimPrefix(r.URL.Path, "/api/presentations/")

	p, err := s.db.GetPresentation(id)
	if err != nil || p == nil {
		http.NotFound(w, r)
		return
	}

	// Validate ownership
	if p.UserID != userID {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(p)

	case http.MethodPut:
		var req struct {
			Title   string `json:"title"`
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request payload", http.StatusBadRequest)
			return
		}

		err := s.db.UpdatePresentation(id, req.Title, req.Content)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)

	case http.MethodDelete:
		err := s.db.DeletePresentation(id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAPIGitSources(w http.ResponseWriter, r *http.Request) {
	userID := r.Context().Value("userID").(string)

	switch r.Method {
	case http.MethodGet:
		list, err := s.db.GetGitSources(userID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(list)

	case http.MethodPost:
		var req struct {
			RepoURL  string `json:"repo_url"`
			Branch   string `json:"branch"`
			FilePath string `json:"file_path"`
			AutoSync bool   `json:"auto_sync"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request payload", http.StatusBadRequest)
			return
		}

		if req.Branch == "" {
			req.Branch = "main"
		}
		if req.FilePath == "" {
			req.FilePath = "README.md"
		}

		gs, err := s.db.CreateGitSource(userID, req.RepoURL, req.Branch, req.FilePath, req.AutoSync)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		// Trigger immediate sync asynchronously
		go func(g db.GitSource) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := s.syncMgr.SyncSource(ctx, g); err != nil {
				log.Printf("Failed to sync newly added git source: %v", err)
			}
		}(*gs)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(gs)

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, "missing id query param", http.StatusBadRequest)
			return
		}
		err := s.db.DeleteGitSource(id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAPIImportGoogleSlides(w http.ResponseWriter, r *http.Request) {
	userID := r.Context().Value("userID").(string)

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request payload", http.StatusBadRequest)
		return
	}

	slideID, err := importer.ExtractGoogleSlideID(req.URL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Fetch public doc export (no OAuth token required if published, else can pass nil for testing)
	bodyReader, err := importer.FetchGoogleSlidesAsPPTX(r.Context(), slideID, nil)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to download Google Slide: Ensure presentation is public or published: %v", err), http.StatusBadRequest)
		return
	}
	defer bodyReader.Close()

	// Download to temp file to read ZIP structure
	tmpFile, err := os.CreateTemp("", "google-slides-*.pptx")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer os.Remove(tmpFile.Name())
	defer tmpFile.Close()

	size, err := io.Copy(tmpFile, bodyReader)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	mdContent, err := importer.ConvertPPTXToMarkdown(tmpFile, size)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed parsing downloaded file: %v", err), http.StatusInternalServerError)
		return
	}

	p, err := s.db.CreatePresentation(userID, "Google Slides Import", mdContent, "upload", nil, "")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(p)
}

func (s *Server) handleAPIImportPPTX(w http.ResponseWriter, r *http.Request) {
	userID := r.Context().Value("userID").(string)

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Limit upload size to 20MB
	if err := r.ParseMultipartForm(20 << 20); err != nil {
		http.Error(w, "file too large", http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "missing file parameter", http.StatusBadRequest)
		return
	}
	defer file.Close()

	// Create local temp copy to parse zip
	tmpFile, err := os.CreateTemp("", "upload-*.pptx")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer os.Remove(tmpFile.Name())
	defer tmpFile.Close()

	size, err := io.Copy(tmpFile, file)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	mdContent, err := importer.ConvertPPTXToMarkdown(tmpFile, size)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed parsing PPTX: %v", err), http.StatusInternalServerError)
		return
	}

	title := strings.TrimSuffix(header.Filename, filepath.Ext(header.Filename))
	p, err := s.db.CreatePresentation(userID, title, mdContent, "upload", nil, "")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(p)
}

var templates = map[string]string{
	"login.html": `<!DOCTYPE html>
<html data-theme="gruvbox-dark">
<head>
    <title>Dionysus Login</title>
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <link href="https://fonts.googleapis.com/css2?family=Outfit:wght@300;400;600;700&display=swap" rel="stylesheet">
    <style>
        :root, [data-theme="gruvbox-dark"] {
            --bg-base: #282828;
            --bg-surface: #3c3836;
            --bg-card: #504945;
            --text-main: #ebdbb2;
            --text-muted: #a89984;
            --accent-orange: #fe8019;
            --accent-yellow: #fabd2f;
            --accent-green: #b8bb26;
            --accent-blue: #83a598;
            --border-color: rgba(235, 219, 178, 0.15);
        }

        [data-theme="gruvbox-light"] {
            --bg-base: #fbf1c7;
            --bg-surface: #ebdbb2;
            --bg-card: #d5c4a1;
            --text-main: #3c3836;
            --text-muted: #665c54;
            --accent-orange: #af3a03;
            --accent-yellow: #b57614;
            --accent-green: #79740e;
            --accent-blue: #076678;
            --border-color: rgba(60, 56, 54, 0.2);
        }

        body {
            margin: 0;
            padding: 0;
            background: var(--bg-base);
            color: var(--text-main);
            font-family: 'Outfit', sans-serif;
            display: flex;
            justify-content: center;
            align-items: center;
            min-height: 100vh;
            transition: background 0.3s, color 0.3s;
        }

        .theme-toggle-btn {
            position: absolute;
            top: 24px;
            right: 24px;
            background: var(--bg-surface);
            color: var(--text-main);
            border: 1px solid var(--border-color);
            padding: 10px 18px;
            border-radius: 20px;
            cursor: pointer;
            font-weight: 600;
            display: flex;
            align-items: center;
            gap: 8px;
            transition: all 0.2s ease;
        }

        .theme-toggle-btn:hover {
            border-color: var(--accent-orange);
            transform: translateY(-2px);
        }

        .login-card {
            background: var(--bg-surface);
            border: 1px solid var(--border-color);
            border-radius: 24px;
            padding: 40px;
            width: 100%;
            max-width: 420px;
            box-shadow: 0 20px 40px rgba(0, 0, 0, 0.3);
            text-align: center;
        }

        .brand-logo-img {
            height: 64px;
            width: 64px;
            border-radius: 12px;
            margin-bottom: 12px;
            border: 1px solid var(--border-color);
        }

        h1 {
            font-size: 2.5rem;
            margin: 0 0 6px 0;
            color: var(--accent-orange);
            font-weight: 700;
            letter-spacing: -0.5px;
        }

        .subtitle {
            font-weight: 400;
            color: var(--text-muted);
            margin-bottom: 28px;
            font-size: 1rem;
        }

        .auth-tabs {
            display: flex;
            gap: 8px;
            margin-bottom: 24px;
            background: var(--bg-card);
            padding: 4px;
            border-radius: 12px;
        }

        .auth-tab {
            flex: 1;
            padding: 10px;
            background: transparent;
            color: var(--text-muted);
            border: none;
            border-radius: 8px;
            cursor: pointer;
            font-weight: 600;
            font-family: inherit;
        }

        .auth-tab.active {
            background: var(--accent-orange);
            color: #282828;
        }

        .form-group {
            margin-bottom: 16px;
            text-align: left;
        }

        .form-group label {
            display: block;
            margin-bottom: 6px;
            font-size: 0.9rem;
            font-weight: 600;
            color: var(--text-main);
        }

        .form-group input {
            width: 100%;
            padding: 12px;
            border-radius: 8px;
            background: var(--bg-base);
            border: 1px solid var(--border-color);
            color: var(--text-main);
            box-sizing: border-box;
            font-family: inherit;
        }

        .form-group input:focus {
            border-color: var(--accent-yellow);
            outline: none;
        }

        .btn {
            display: flex;
            align-items: center;
            justify-content: center;
            width: 100%;
            padding: 14px;
            margin-bottom: 12px;
            border-radius: 10px;
            font-size: 1rem;
            font-weight: 600;
            cursor: pointer;
            transition: all 0.2s ease;
            box-sizing: border-box;
            text-decoration: none;
            border: none;
        }

        .btn-primary {
            background: var(--accent-orange);
            color: #282828;
        }

        .btn-primary:hover {
            background: var(--accent-yellow);
        }

        .btn-github {
            background: var(--text-main);
            color: var(--bg-base);
        }

        .btn-github:hover {
            opacity: 0.9;
        }

        .btn-demo {
            background: var(--bg-card);
            color: var(--text-main);
            border: 1px solid var(--border-color);
        }

        .btn-demo:hover {
            border-color: var(--accent-blue);
        }

        .error-msg {
            color: var(--accent-orange);
            font-size: 0.9rem;
            margin-bottom: 16px;
            display: none;
        }

        .icon-svg {
            display: inline-block;
            vertical-align: middle;
        }
    </style>
</head>
<body>
    <button class="theme-toggle-btn" onclick="toggleTheme()">
        <span id="theme-icon-container"></span> <span id="theme-text">Gruvbox Dark</span>
    </button>

    <div class="login-card">
        <img src="/logo.png" alt="Dionysus Logo" class="brand-logo-img">
        <h1>Dionysus</h1>
        <div class="subtitle">Markdown presentation platform</div>

        <div class="auth-tabs">
            <button class="auth-tab active" id="tab-login" onclick="switchAuthTab('login')">Sign In</button>
            <button class="auth-tab" id="tab-register" onclick="switchAuthTab('register')">Create Account</button>
        </div>

        <div id="error-box" class="error-msg"></div>

        <!-- Login Form -->
        <form id="form-login" onsubmit="submitAuth(event, '/auth/login-local')">
            <div class="form-group">
                <label>Email Address</label>
                <input type="email" id="login-email" required placeholder="user@example.com">
            </div>
            <div class="form-group">
                <label>Password</label>
                <input type="password" id="login-password" required placeholder="••••••••">
            </div>
            <button type="submit" class="btn btn-primary">Sign In</button>
        </form>

        <!-- Register Form -->
        <form id="form-register" style="display: none;" onsubmit="submitAuth(event, '/auth/register')">
            <div class="form-group">
                <label>Full Name</label>
                <input type="text" id="reg-name" required placeholder="John Doe">
            </div>
            <div class="form-group">
                <label>Email Address</label>
                <input type="email" id="reg-email" required placeholder="user@example.com">
            </div>
            <div class="form-group">
                <label>Password</label>
                <input type="password" id="reg-password" required placeholder="••••••••">
            </div>
            <button type="submit" class="btn btn-primary">Create Account</button>
        </form>

        <hr style="border: 0; border-top: 1px solid var(--border-color); margin: 20px 0;">

        {{ if .OAuthEnabled }}
        <a href="/auth/github" class="btn btn-github">
            Sign in with GitHub
        </a>
        {{ end }}
        <a href="/auth/demo" class="btn btn-demo">
            Staff Demo Sign-in
        </a>
    </div>

    <script>
        const sunSVG = '<svg class="icon-svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="5"/><line x1="12" y1="1" x2="12" y2="3"/><line x1="12" y1="21" x2="12" y2="23"/><line x1="4.22" y1="4.22" x2="5.64" y2="5.64"/><line x1="18.36" y1="18.36" x2="19.78" y2="19.78"/><line x1="1" y1="12" x2="3" y2="12"/><line x1="21" y1="12" x2="23" y2="12"/><line x1="4.22" y1="19.78" x2="5.64" y2="18.36"/><line x1="18.36" y1="5.64" x2="19.78" y2="4.22"/></svg>';
        const moonSVG = '<svg class="icon-svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"/></svg>';

        function initTheme() {
            const saved = localStorage.getItem('cloud_slides_theme') || 'gruvbox-dark';
            document.documentElement.setAttribute('data-theme', saved);
            updateThemeUI(saved);
        }
        function toggleTheme() {
            const current = document.documentElement.getAttribute('data-theme') === 'gruvbox-light' ? 'gruvbox-dark' : 'gruvbox-light';
            document.documentElement.setAttribute('data-theme', current);
            localStorage.setItem('cloud_slides_theme', current);
            updateThemeUI(current);
        }
        function updateThemeUI(theme) {
            document.getElementById('theme-icon-container').innerHTML = theme === 'gruvbox-light' ? sunSVG : moonSVG;
            document.getElementById('theme-text').textContent = theme === 'gruvbox-light' ? 'Gruvbox Light' : 'Gruvbox Dark';
        }
        function switchAuthTab(tab) {
            document.getElementById('error-box').style.display = 'none';
            if (tab === 'login') {
                document.getElementById('tab-login').classList.add('active');
                document.getElementById('tab-register').classList.remove('active');
                document.getElementById('form-login').style.display = 'block';
                document.getElementById('form-register').style.display = 'none';
            } else {
                document.getElementById('tab-register').classList.add('active');
                document.getElementById('tab-login').classList.remove('active');
                document.getElementById('form-register').style.display = 'block';
                document.getElementById('form-login').style.display = 'none';
            }
        }
        async function submitAuth(e, endpoint) {
            e.preventDefault();
            const errBox = document.getElementById('error-box');
            errBox.style.display = 'none';
            
            const payload = {};
            if (endpoint === '/auth/login-local') {
                payload.email = document.getElementById('login-email').value;
                payload.password = document.getElementById('login-password').value;
            } else {
                payload.name = document.getElementById('reg-name').value;
                payload.email = document.getElementById('reg-email').value;
                payload.password = document.getElementById('reg-password').value;
            }

            const res = await fetch(endpoint, {
                method: 'POST',
                headers: {'Content-Type': 'application/json', 'Accept': 'application/json'},
                body: JSON.stringify(payload)
            });

            if (res.ok) {
                window.location.href = '/dashboard';
            } else {
                const data = await res.json().catch(() => ({error: 'Authentication failed'}));
                errBox.innerText = data.error || 'Authentication failed';
                errBox.style.display = 'block';
            }
        }
        initTheme();
    </script>
</body>
</html>`,

	"dashboard.html": `<!DOCTYPE html>
<html data-theme="gruvbox-dark">
<head>
    <title>Dionysus Dashboard</title>
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <link href="https://fonts.googleapis.com/css2?family=Outfit:wght@300;400;600;700&display=swap" rel="stylesheet">
    <!-- Monaco Editor AMD Loader -->
    <script src="https://cdnjs.cloudflare.com/ajax/libs/monaco-editor/0.43.0/min/vs/loader.min.js"></script>
    <style>
        :root, [data-theme="gruvbox-dark"] {
            --bg-base: #282828;
            --bg-surface: #3c3836;
            --bg-card: #504945;
            --text-main: #ebdbb2;
            --text-muted: #a89984;
            --accent-orange: #fe8019;
            --accent-yellow: #fabd2f;
            --accent-green: #b8bb26;
            --accent-blue: #83a598;
            --accent-purple: #d3869b;
            --accent-aqua: #8ec07c;
            --accent-red: #fb4934;
            --border-color: rgba(235, 219, 178, 0.15);
            --monaco-theme: vs-dark;
        }

        [data-theme="gruvbox-light"] {
            --bg-base: #fbf1c7;
            --bg-surface: #ebdbb2;
            --bg-card: #d5c4a1;
            --text-main: #3c3836;
            --text-muted: #665c54;
            --accent-orange: #af3a03;
            --accent-yellow: #b57614;
            --accent-green: #79740e;
            --accent-blue: #076678;
            --accent-purple: #8f3f71;
            --accent-aqua: #427b58;
            --accent-red: #9d0006;
            --border-color: rgba(60, 56, 54, 0.2);
            --monaco-theme: vs;
        }

        body {
            margin: 0;
            padding: 0;
            background: var(--bg-base);
            color: var(--text-main);
            font-family: 'Outfit', sans-serif;
            transition: background 0.3s, color 0.3s;
        }

        .navbar {
            background: var(--bg-surface);
            border-bottom: 1px solid var(--border-color);
            padding: 16px 40px;
            display: flex;
            justify-content: space-between;
            align-items: center;
            position: sticky;
            top: 0;
            z-index: 100;
        }

        .logo {
            font-size: 1.6rem;
            font-weight: 700;
            color: var(--accent-orange);
            display: flex;
            align-items: center;
            gap: 10px;
            letter-spacing: -0.5px;
        }

        .logo-img {
            height: 32px;
            width: 32px;
            border-radius: 6px;
            border: 1px solid var(--border-color);
        }

        .nav-controls {
            display: flex;
            align-items: center;
            gap: 16px;
        }

        .theme-toggle-btn {
            background: var(--bg-card);
            color: var(--text-main);
            border: 1px solid var(--border-color);
            padding: 8px 16px;
            border-radius: 16px;
            cursor: pointer;
            font-weight: 600;
            display: flex;
            align-items: center;
            gap: 6px;
        }

        .logout-link {
            color: var(--text-muted);
            text-decoration: none;
            font-weight: 600;
            transition: color 0.2s;
        }

        .logout-link:hover {
            color: var(--accent-orange);
        }

        .container {
            max-width: 1280px;
            margin: 32px auto;
            padding: 0 20px;
        }

        .terminal-banner {
            background: var(--bg-surface);
            border: 1px solid var(--border-color);
            border-radius: 16px;
            padding: 20px 24px;
            margin-bottom: 32px;
            display: flex;
            align-items: center;
            justify-content: space-between;
            flex-wrap: wrap;
            gap: 16px;
        }

        .terminal-banner-info h3 {
            margin: 0 0 6px 0;
            color: var(--accent-yellow);
            display: flex;
            align-items: center;
            gap: 8px;
        }

        .terminal-banner-info p {
            margin: 0;
            color: var(--text-muted);
        }

        code.terminal-cmd {
            background: var(--bg-base);
            border: 1px solid var(--accent-orange);
            color: var(--accent-green);
            padding: 10px 16px;
            border-radius: 8px;
            font-size: 1rem;
            font-family: monospace;
            cursor: pointer;
        }

        .top-action-bar {
            display: flex;
            justify-content: space-between;
            align-items: center;
            margin-bottom: 24px;
        }

        .main-tabs {
            display: flex;
            gap: 12px;
        }

        .main-tab-btn {
            background: var(--bg-surface);
            color: var(--text-muted);
            border: 1px solid var(--border-color);
            padding: 12px 24px;
            border-radius: 12px;
            cursor: pointer;
            font-weight: 600;
            font-size: 1rem;
            font-family: inherit;
        }

        .main-tab-btn.active {
            background: var(--accent-orange);
            color: #282828;
            border-color: var(--accent-orange);
        }

        .btn-seed-demo {
            background: var(--accent-green);
            color: #282828;
            border: none;
            padding: 12px 20px;
            border-radius: 12px;
            font-weight: 700;
            cursor: pointer;
            display: flex;
            align-items: center;
            gap: 8px;
            transition: transform 0.2s;
        }

        .btn-seed-demo:hover {
            transform: scale(1.03);
        }

        .panel {
            background: var(--bg-surface);
            border: 1px solid var(--border-color);
            border-radius: 20px;
            padding: 28px;
            margin-bottom: 30px;
        }

        h2 {
            font-size: 1.5rem;
            margin-top: 0;
            margin-bottom: 20px;
            color: var(--accent-orange);
            display: flex;
            justify-content: space-between;
            align-items: center;
        }

        .presentation-grid {
            display: grid;
            grid-template-columns: repeat(auto-fill, minmax(350px, 1fr));
            gap: 20px;
        }

        .pres-card {
            background: var(--bg-card);
            border: 1px solid var(--border-color);
            border-radius: 16px;
            padding: 20px;
            display: flex;
            flex-direction: column;
            justify-content: space-between;
            transition: border-color 0.2s, transform 0.2s;
        }

        .pres-card:hover {
            border-color: var(--accent-orange);
            transform: translateY(-2px);
        }

        .pres-info h4 {
            margin: 0 0 8px 0;
            font-size: 1.2rem;
            color: var(--text-main);
        }

        .pres-info p {
            margin: 0 0 16px 0;
            font-size: 0.85rem;
            color: var(--text-muted);
        }

        .pres-actions {
            display: flex;
            gap: 8px;
            flex-wrap: wrap;
        }

        .btn-action {
            padding: 8px 14px;
            border-radius: 8px;
            font-weight: 600;
            font-size: 0.9rem;
            text-decoration: none;
            cursor: pointer;
            border: none;
            transition: opacity 0.2s;
            display: inline-flex;
            align-items: center;
            gap: 6px;
        }

        .btn-present {
            background: var(--accent-orange);
            color: #282828;
        }

        .btn-edit-monaco {
            background: var(--accent-blue);
            color: #282828;
        }

        .btn-delete {
            background: transparent;
            color: var(--accent-red);
            border: 1px solid var(--accent-red);
        }

        .btn-delete:hover {
            background: rgba(251, 73, 52, 0.1);
        }

        /* Monaco Editor Modal Workspace */
        .monaco-modal {
            position: fixed;
            top: 0;
            left: 0;
            width: 100vw;
            height: 100vh;
            background: rgba(0, 0, 0, 0.85);
            backdrop-filter: blur(8px);
            z-index: 1000;
            display: none;
            justify-content: center;
            align-items: center;
        }

        .monaco-modal-content {
            background: var(--bg-surface);
            border: 1px solid var(--border-color);
            border-radius: 20px;
            width: 92vw;
            height: 90vh;
            display: flex;
            flex-direction: column;
            overflow: hidden;
            box-shadow: 0 25px 50px rgba(0, 0, 0, 0.5);
        }

        .monaco-header {
            padding: 16px 24px;
            background: var(--bg-card);
            border-bottom: 1px solid var(--border-color);
            display: flex;
            justify-content: space-between;
            align-items: center;
        }

        .monaco-header-left {
            display: flex;
            align-items: center;
            gap: 16px;
            flex: 1;
        }

        .monaco-title-input {
            background: var(--bg-base);
            border: 1px solid var(--border-color);
            color: var(--text-main);
            padding: 10px 16px;
            border-radius: 8px;
            font-size: 1.1rem;
            font-weight: 600;
            width: 50%;
            font-family: inherit;
        }

        .monaco-body {
            flex: 1;
            width: 100%;
            position: relative;
        }

        #monaco-container {
            width: 100%;
            height: 100%;
        }

        /* User table */
        .user-table {
            width: 100%;
            border-collapse: collapse;
            margin-top: 16px;
        }

        .user-table th, .user-table td {
            padding: 12px 16px;
            text-align: left;
            border-bottom: 1px solid var(--border-color);
        }

        .user-table th {
            color: var(--accent-yellow);
            font-weight: 600;
        }

        .sub-tabs {
            display: flex;
            gap: 8px;
            margin-bottom: 20px;
        }

        .sub-tab-btn {
            background: var(--bg-card);
            color: var(--text-muted);
            border: 1px solid var(--border-color);
            padding: 8px 16px;
            border-radius: 8px;
            cursor: pointer;
            font-weight: 600;
            font-family: inherit;
        }

        .sub-tab-btn.active {
            background: var(--accent-yellow);
            color: #282828;
            border-color: var(--accent-yellow);
        }

        .form-group {
            margin-bottom: 16px;
        }

        .form-group label {
            display: block;
            margin-bottom: 6px;
            font-weight: 600;
        }

        .form-group input, .form-group textarea {
            width: 100%;
            padding: 12px;
            border-radius: 8px;
            background: var(--bg-base);
            border: 1px solid var(--border-color);
            color: var(--text-main);
            box-sizing: border-box;
            font-family: inherit;
        }

        .form-group input:focus, .form-group textarea:focus {
            border-color: var(--accent-orange);
            outline: none;
        }

        .btn-full {
            width: 100%;
            padding: 14px;
            background: var(--accent-orange);
            color: #282828;
            border: none;
            border-radius: 8px;
            font-size: 1rem;
            font-weight: 700;
            cursor: pointer;
            transition: background 0.2s;
            display: flex;
            align-items: center;
            justify-content: center;
            gap: 8px;
        }

        .btn-full:hover {
            background: var(--accent-yellow);
        }

        .icon-svg {
            display: inline-block;
            vertical-align: middle;
        }
    </style>
</head>
<body>
    <div class="navbar">
        <div class="logo">
            <img src="/logo.png" alt="Dionysus Logo" class="logo-img"> Dionysus
        </div>
        <div class="nav-controls">
            <button class="theme-toggle-btn" onclick="toggleTheme()">
                <span id="theme-icon-container"></span> <span id="theme-text">Gruvbox Dark</span>
            </button>
            <a href="/logout" class="logout-link">Sign Out</a>
        </div>
    </div>

    <div class="container">
        <div class="terminal-banner">
            <div class="terminal-banner-info">
                <h3><svg class="icon-svg" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="4 17 10 11 4 5"/><line x1="12" y1="19" x2="20" y2="19"/></svg> Terminal Presenter (SSH)</h3>
                <p>Launch interactive slide deck viewer directly in your terminal</p>
            </div>
            <code class="terminal-cmd" onclick="navigator.clipboard.writeText(this.innerText); alert('Copied to clipboard!')">{{ .SSHCommand }}</code>
        </div>

        <div class="top-action-bar">
            <div class="main-tabs">
                <button class="main-tab-btn active" id="tab-btn-decks" onclick="switchMainTab('decks')">Presentations</button>
                <button class="main-tab-btn" id="tab-btn-create" onclick="switchMainTab('create')">Add / Import Deck</button>
                <button class="main-tab-btn" id="tab-btn-users" onclick="switchMainTab('users')">Users Management</button>
            </div>

            <button class="btn-seed-demo" onclick="seedMultimediaDemo()">
                <svg class="icon-svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/></svg> Create Multimedia Demo
            </button>
        </div>

        <!-- TAB 1: PRESENTATIONS LIST -->
        <div id="tab-decks" class="panel">
            <h2>Your Slide Decks</h2>
            <div class="presentation-grid">
                {{ range .Presentations }}
                <div class="pres-card" id="pres-{{.ID}}">
                    <div class="pres-info">
                        <h4>{{ .Title }}</h4>
                        <p>Source: <span style="text-transform: capitalize; color: var(--accent-yellow);">{{ .SourceType }}</span> | Updated: {{ .UpdatedAt.Format "2006-01-02 15:04" }}</p>
                    </div>
                    <div class="pres-actions">
                        <a href="/p/{{ .ID }}" target="_blank" class="btn-action btn-present">Present (Web)</a>
                        <button onclick="openMonacoEditor('{{.ID}}')" class="btn-action btn-edit-monaco">Edit (Monaco)</button>
                        <button onclick="deletePresentation('{{.ID}}')" class="btn-action btn-delete">Delete</button>
                    </div>
                </div>
                {{ else }}
                <p style="color: var(--text-muted);">No presentations found. Click <strong>Create Multimedia Demo</strong> above to generate a sample deck!</p>
                {{ end }}
            </div>
        </div>

        <!-- TAB 2: CREATE / IMPORT -->
        <div id="tab-create" class="panel" style="display: none;">
            <h2>Add New Presentation</h2>
            <div class="sub-tabs">
                <button class="sub-tab-btn active" onclick="switchSubTab('monaco-new')">Monaco Markdown</button>
                <button class="sub-tab-btn" onclick="switchSubTab('git')">Git Repository Sync</button>
                <button class="sub-tab-btn" onclick="switchSubTab('import')">Import Google Slides / PPTX</button>
            </div>

            <div id="sub-monaco-new">
                <p style="color: var(--text-muted); margin-bottom: 16px;">Create a new deck using the full Monaco Editor workspace.</p>
                <button class="btn-full" onclick="openMonacoEditor(null)">Open Monaco Editor Workspace</button>
            </div>

            <div id="sub-git" style="display: none;">
                <form onsubmit="addGitSync(event)">
                    <div class="form-group">
                        <label>Repository URL</label>
                        <input type="url" id="git-url" required placeholder="https://github.com/org/repo.git">
                    </div>
                    <div class="form-group">
                        <label>Branch</label>
                        <input type="text" id="git-branch" value="main" placeholder="main">
                    </div>
                    <div class="form-group">
                        <label>Slide File Path (relative to repo)</label>
                        <input type="text" id="git-path" value="README.md" placeholder="slides.md">
                    </div>
                    <button type="submit" class="btn-full">Configure Git Sync</button>
                </form>
            </div>

            <div id="sub-import" style="display: none;">
                <form onsubmit="importGoogleSlides(event)" style="margin-bottom: 24px;">
                    <div class="form-group">
                        <label>Google Slides URL (must be public or published to web)</label>
                        <input type="url" id="google-url" required placeholder="https://docs.google.com/presentation/d/.../edit">
                    </div>
                    <button type="submit" class="btn-full" id="google-btn">Import Google Slides</button>
                </form>

                <form onsubmit="importPPTX(event)" enctype="multipart/form-data">
                    <div class="form-group">
                        <label>Upload PowerPoint (.pptx) File</label>
                        <input type="file" id="pptx-file" accept=".pptx" required>
                    </div>
                    <button type="submit" class="btn-full" id="pptx-btn">Upload & Convert PPTX</button>
                </form>
            </div>
        </div>

        <!-- TAB 3: USER MANAGEMENT -->
        <div id="tab-users" class="panel" style="display: none;">
            <h2>User Accounts & Permissions</h2>
            <div style="display: grid; grid-template-columns: 2fr 1fr; gap: 32px;">
                <div>
                    <h3 style="color: var(--accent-yellow); margin-top: 0;">Registered Users</h3>
                    <table class="user-table">
                        <thead>
                            <tr>
                                <th>Name</th>
                                <th>Email</th>
                                <th>Provider</th>
                                <th>Joined</th>
                            </tr>
                        </thead>
                        <tbody>
                            {{ range .Users }}
                            <tr>
                                <td><strong>{{ .Name }}</strong></td>
                                <td>{{ .Email }}</td>
                                <td><span style="text-transform: capitalize; color: var(--accent-orange);">{{ .Provider }}</span></td>
                                <td>{{ .CreatedAt.Format "2006-01-02" }}</td>
                            </tr>
                            {{ end }}
                        </tbody>
                    </table>
                </div>

                <div style="background: var(--bg-card); padding: 24px; border-radius: 16px; border: 1px solid var(--border-color);">
                    <h3 style="color: var(--accent-yellow); margin-top: 0;">Create New User</h3>
                    <form onsubmit="createNewUser(event)">
                        <div class="form-group">
                            <label>Full Name</label>
                            <input type="text" id="newuser-name" required placeholder="Jane Smith">
                        </div>
                        <div class="form-group">
                            <label>Email Address</label>
                            <input type="email" id="newuser-email" required placeholder="jane@example.com">
                        </div>
                        <div class="form-group">
                            <label>Password</label>
                            <input type="password" id="newuser-password" required placeholder="••••••••">
                        </div>
                        <button type="submit" class="btn-full">Create Portal User</button>
                    </form>
                </div>
            </div>
        </div>
    </div>

    <!-- MONACO EDITOR MODAL WORKSPACE -->
    <div id="monaco-modal" class="monaco-modal">
        <div class="monaco-modal-content">
            <div class="monaco-header">
                <div class="monaco-header-left">
                    <span style="font-size: 1.1rem; font-weight: 700; color: var(--accent-orange);">Monaco Deck Editor</span>
                    <input type="text" id="monaco-pres-title" class="monaco-title-input" placeholder="Presentation Title...">
                </div>
                <div style="display: flex; gap: 12px;">
                    <button class="btn-action btn-present" onclick="saveMonacoDeck()">Save Presentation</button>
                    <button class="btn-action btn-delete" onclick="closeMonacoEditor()">Close</button>
                </div>
            </div>
            <div class="monaco-body">
                <div id="monaco-container"></div>
            </div>
        </div>
    </div>

    <script>
        const sunSVG = '<svg class="icon-svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="5"/><line x1="12" y1="1" x2="12" y2="3"/><line x1="12" y1="21" x2="12" y2="23"/><line x1="4.22" y1="4.22" x2="5.64" y2="5.64"/><line x1="18.36" y1="18.36" x2="19.78" y2="19.78"/><line x1="1" y1="12" x2="3" y2="12"/><line x1="21" y1="12" x2="23" y2="12"/><line x1="4.22" y1="19.78" x2="5.64" y2="18.36"/><line x1="18.36" y1="5.64" x2="19.78" y2="4.22"/></svg>';
        const moonSVG = '<svg class="icon-svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"/></svg>';

        let monacoInstance = null;
        let activePresentationID = null;

        function initTheme() {
            const saved = localStorage.getItem('cloud_slides_theme') || 'gruvbox-dark';
            document.documentElement.setAttribute('data-theme', saved);
            updateThemeUI(saved);
        }

        function toggleTheme() {
            const current = document.documentElement.getAttribute('data-theme') === 'gruvbox-light' ? 'gruvbox-dark' : 'gruvbox-light';
            document.documentElement.setAttribute('data-theme', current);
            localStorage.setItem('cloud_slides_theme', current);
            updateThemeUI(current);
            if (monacoInstance) {
                monaco.editor.setTheme(current === 'gruvbox-light' ? 'vs' : 'vs-dark');
            }
        }

        function updateThemeUI(theme) {
            document.getElementById('theme-icon-container').innerHTML = theme === 'gruvbox-light' ? sunSVG : moonSVG;
            document.getElementById('theme-text').textContent = theme === 'gruvbox-light' ? 'Gruvbox Light' : 'Gruvbox Dark';
        }

        function switchMainTab(tab) {
            document.querySelectorAll('.main-tab-btn').forEach(btn => btn.classList.remove('active'));
            document.getElementById('tab-btn-' + tab).classList.add('active');

            document.getElementById('tab-decks').style.display = 'none';
            document.getElementById('tab-create').style.display = 'none';
            document.getElementById('tab-users').style.display = 'none';

            document.getElementById('tab-' + tab).style.display = 'block';
        }

        function switchSubTab(sub) {
            document.querySelectorAll('.sub-tab-btn').forEach(btn => btn.classList.remove('active'));
            event.target.classList.add('active');

            document.getElementById('sub-monaco-new').style.display = 'none';
            document.getElementById('sub-git').style.display = 'none';
            document.getElementById('sub-import').style.display = 'none';

            document.getElementById('sub-' + sub).style.display = 'block';
        }

        // Initialize Monaco Editor
        require.config({ paths: { 'vs': 'https://cdnjs.cloudflare.com/ajax/libs/monaco-editor/0.43.0/min/vs' }});
        
        function ensureMonaco(initialContent, callback) {
            if (monacoInstance) {
                monacoInstance.setValue(initialContent || '');
                if (callback) callback();
                return;
            }
            require(['vs/editor/editor.main'], function() {
                const currentTheme = document.documentElement.getAttribute('data-theme') === 'gruvbox-light' ? 'vs' : 'vs-dark';
                monacoInstance = monaco.editor.create(document.getElementById('monaco-container'), {
                    value: initialContent || '# New Presentation\n\n---\n\n## Slide 2\n- Item 1\n- Item 2',
                    language: 'markdown',
                    theme: currentTheme,
                    automaticLayout: true,
                    fontSize: 15,
                    wordWrap: 'on',
                    minimap: { enabled: true }
                });
                if (callback) callback();
            });
        }

        async function openMonacoEditor(id) {
            activePresentationID = id;
            const modal = document.getElementById('monaco-modal');
            const titleInput = document.getElementById('monaco-pres-title');

            if (id) {
                const res = await fetch('/api/presentations/' + id);
                if (res.ok) {
                    const pres = await res.json();
                    titleInput.value = pres.title;
                    ensureMonaco(pres.content, () => {
                        modal.style.display = 'flex';
                    });
                } else {
                    alert('Failed to load presentation content');
                }
            } else {
                titleInput.value = 'New Presentation Deck';
                ensureMonaco('# New Presentation Title\n\n---\n\n## Slide 2\n- Bullet point 1\n- Bullet point 2', () => {
                    modal.style.display = 'flex';
                });
            }
        }

        function closeMonacoEditor() {
            document.getElementById('monaco-modal').style.display = 'none';
        }

        async function saveMonacoDeck() {
            const title = document.getElementById('monaco-pres-title').value.trim();
            const content = monacoInstance ? monacoInstance.getValue() : '';

            if (!title) {
                alert('Please enter a presentation title.');
                return;
            }

            if (activePresentationID) {
                // Update
                const res = await fetch('/api/presentations/' + activePresentationID, {
                    method: 'PUT',
                    headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({title, content})
                });
                if (res.ok) {
                    closeMonacoEditor();
                    location.reload();
                } else {
                    alert('Failed to update presentation');
                }
            } else {
                // Create new
                const res = await fetch('/api/presentations', {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({title, content})
                });
                if (res.ok) {
                    closeMonacoEditor();
                    location.reload();
                } else {
                    alert('Failed to create presentation');
                }
            }
        }

        async function seedMultimediaDemo() {
            const res = await fetch('/api/seed-multimedia-demo', { method: 'POST' });
            if (res.ok) {
                location.reload();
            } else {
                alert('Failed to generate multimedia demo');
            }
        }

        async function createNewUser(e) {
            e.preventDefault();
            const name = document.getElementById('newuser-name').value;
            const email = document.getElementById('newuser-email').value;
            const password = document.getElementById('newuser-password').value;

            const res = await fetch('/api/users', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({name, email, password})
            });

            if (res.ok) {
                location.reload();
            } else {
                const err = await res.text();
                alert('Failed to create user: ' + err);
            }
        }

        async function addGitSync(e) {
            e.preventDefault();
            const repo_url = document.getElementById('git-url').value;
            const branch = document.getElementById('git-branch').value;
            const file_path = document.getElementById('git-path').value;

            const res = await fetch('/api/git-sources', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({repo_url, branch, file_path, auto_sync: true})
            });

            if (res.ok) {
                location.reload();
            } else {
                alert('Failed to configure git sync');
            }
        }

        async function importGoogleSlides(e) {
            e.preventDefault();
            const url = document.getElementById('google-url').value;
            const btn = document.getElementById('google-btn');
            btn.innerText = 'Importing...';
            btn.disabled = true;

            const res = await fetch('/api/import/google-slides', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({url})
            });

            btn.innerText = 'Import Google Slides';
            btn.disabled = false;

            if (res.ok) {
                location.reload();
            } else {
                const err = await res.text();
                alert('Import failed: ' + err);
            }
        }

        async function importPPTX(e) {
            e.preventDefault();
            const fileInput = document.getElementById('pptx-file');
            if (fileInput.files.length === 0) return;

            const btn = document.getElementById('pptx-btn');
            btn.innerText = 'Uploading & Converting...';
            btn.disabled = true;

            const formData = new FormData();
            formData.append('file', fileInput.files[0]);

            const res = await fetch('/api/import/pptx', {
                method: 'POST',
                body: formData
            });

            btn.innerText = 'Upload & Convert PPTX';
            btn.disabled = false;

            if (res.ok) {
                location.reload();
            } else {
                const err = await res.text();
                alert('Import failed: ' + err);
            }
        }

        async function deletePresentation(id) {
            if (!confirm('Are you sure you want to delete this presentation?')) return;
            const res = await fetch('/api/presentations/' + id, {
                method: 'DELETE'
            });
            if (res.ok) {
                document.getElementById('pres-' + id).remove();
            } else {
                alert('Failed to delete');
            }
        }

        initTheme();
    </script>
</body>
</html>`,

	"presentation.html": `<!DOCTYPE html>
<html data-theme="gruvbox-dark">
<head>
    <title>{{ .Title }}</title>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0, maximum-scale=1.0, user-scalable=no">
    <!-- Reveal.js styles from CDN -->
    <link rel="stylesheet" href="https://cdnjs.cloudflare.com/ajax/libs/reveal.js/4.5.0/reset.min.css">
    <link rel="stylesheet" href="https://cdnjs.cloudflare.com/ajax/libs/reveal.js/4.5.0/reveal.min.css">
    <!-- Highlight theme -->
    <link rel="stylesheet" href="https://cdnjs.cloudflare.com/ajax/libs/reveal.js/4.5.0/plugin/highlight/monokai.min.css">
    <link href="https://fonts.googleapis.com/css2?family=Outfit:wght@300;400;600;700&display=swap" rel="stylesheet">
    <style>
        :root, [data-theme="gruvbox-dark"] {
            --bg-base: #282828;
            --text-main: #ebdbb2;
            --accent-heading: #fe8019;
            --quote-bg: rgba(251, 128, 25, 0.1);
            --quote-border: #fe8019;
        }

        [data-theme="gruvbox-light"] {
            --bg-base: #fbf1c7;
            --text-main: #3c3836;
            --accent-heading: #af3a03;
            --quote-bg: rgba(175, 58, 3, 0.1);
            --quote-border: #af3a03;
        }

        body, .reveal-viewport {
            background-color: var(--bg-base) !important;
            color: var(--text-main) !important;
            font-family: 'Outfit', sans-serif !important;
            transition: background 0.3s, color 0.3s;
        }

        .reveal .slides section {
            font-family: 'Outfit', sans-serif;
            text-align: left;
            color: var(--text-main);
        }

        .reveal h1, .reveal h2, .reveal h3, .reveal h4 {
            color: var(--accent-heading);
            font-weight: 700;
            text-transform: none;
        }

        .reveal blockquote {
            background: var(--quote-bg);
            border-left: 4px solid var(--quote-border);
            padding: 12px 24px;
            color: var(--text-main);
            box-shadow: none;
            width: 90%;
        }

        .reveal img {
            border-radius: 12px;
            max-height: 480px;
            box-shadow: 0 10px 25px rgba(0,0,0,0.3);
        }

        .floating-theme-toggle {
            position: fixed;
            top: 16px;
            right: 16px;
            z-index: 9999;
            background: rgba(0, 0, 0, 0.4);
            backdrop-filter: blur(8px);
            border: 1px solid rgba(255, 255, 255, 0.2);
            color: #ffffff;
            padding: 8px 14px;
            border-radius: 20px;
            cursor: pointer;
            font-family: 'Outfit', sans-serif;
            font-size: 0.85rem;
            font-weight: 600;
            display: flex;
            align-items: center;
            gap: 6px;
            transition: all 0.2s ease;
        }

        .floating-theme-toggle:hover {
            border-color: var(--accent-orange);
        }

        .floating-exit-btn {
            position: fixed;
            top: 16px;
            left: 16px;
            z-index: 9999;
            background: rgba(0, 0, 0, 0.4);
            backdrop-filter: blur(8px);
            border: 1px solid rgba(255, 255, 255, 0.2);
            color: #ffffff;
            padding: 8px 16px;
            border-radius: 20px;
            cursor: pointer;
            font-family: 'Outfit', sans-serif;
            font-size: 0.85rem;
            font-weight: 600;
            display: flex;
            align-items: center;
            gap: 6px;
            text-decoration: none;
            transition: all 0.2s ease;
        }

        .floating-exit-btn:hover {
            background: rgba(254, 128, 25, 0.8);
            color: #282828;
            border-color: var(--accent-orange);
            transform: translateY(-1px);
        }

        .mermaid {
            display: flex;
            justify-content: center;
            margin: 20px 0;
        }

        .reveal video, .reveal iframe, .reveal audio {
            pointer-events: auto !important;
            z-index: 1000 !important;
            position: relative;
        }

        .icon-svg {
            display: inline-block;
            vertical-align: middle;
        }
    </style>
</head>
<body>
    <a href="/dashboard" class="floating-exit-btn" title="Exit Presentation (Esc)">
        <svg class="icon-svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><line x1="19" y1="12" x2="5" y2="12"/><polyline points="12 19 5 12 12 5"/></svg> Exit Deck
    </a>

    <button class="floating-theme-toggle" onclick="toggleTheme()">
        <span id="theme-icon-container"></span> <span id="theme-text">Gruvbox Dark</span>
    </button>

    <div class="reveal">
        <div class="slides">
            <section data-markdown="/p/raw/{{ .ID }}"
                     data-separator="^\r?\n---\r?\n"
                     data-separator-vertical="^\r?\n--\r?\n">
            </section>
        </div>
    </div>

    <!-- Reveal.js scripts -->
    <script src="https://cdnjs.cloudflare.com/ajax/libs/reveal.js/4.5.0/reveal.js"></script>
    <script src="https://cdnjs.cloudflare.com/ajax/libs/reveal.js/4.5.0/plugin/markdown/markdown.min.js"></script>
    <script src="https://cdnjs.cloudflare.com/ajax/libs/reveal.js/4.5.0/plugin/highlight/highlight.min.js"></script>
    <script src="https://cdnjs.cloudflare.com/ajax/libs/reveal.js/4.5.0/plugin/notes/notes.min.js"></script>
    
    <!-- Mermaid script to support diagrams -->
    <script src="https://cdn.jsdelivr.net/npm/mermaid/dist/mermaid.min.js"></script>

    <script>
        const sunSVG = '<svg class="icon-svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="5"/><line x1="12" y1="1" x2="12" y2="3"/><line x1="12" y1="21" x2="12" y2="23"/><line x1="4.22" y1="4.22" x2="5.64" y2="5.64"/><line x1="18.36" y1="18.36" x2="19.78" y2="19.78"/><line x1="1" y1="12" x2="3" y2="12"/><line x1="21" y1="12" x2="23" y2="12"/><line x1="4.22" y1="19.78" x2="5.64" y2="18.36"/><line x1="18.36" y1="5.64" x2="19.78" y2="4.22"/></svg>';
        const moonSVG = '<svg class="icon-svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"/></svg>';

        function initTheme() {
            const saved = localStorage.getItem('cloud_slides_theme') || 'gruvbox-dark';
            document.documentElement.setAttribute('data-theme', saved);
            updateThemeUI(saved);
        }

        function toggleTheme() {
            const current = document.documentElement.getAttribute('data-theme') === 'gruvbox-light' ? 'gruvbox-dark' : 'gruvbox-light';
            document.documentElement.setAttribute('data-theme', current);
            localStorage.setItem('cloud_slides_theme', current);
            updateThemeUI(current);
            if (window.mermaid) {
                mermaid.initialize({ startOnLoad: false, theme: current === 'gruvbox-light' ? 'default' : 'dark' });
            }
        }

        function updateThemeUI(theme) {
            document.getElementById('theme-icon-container').innerHTML = theme === 'gruvbox-light' ? sunSVG : moonSVG;
            document.getElementById('theme-text').textContent = theme === 'gruvbox-light' ? 'Gruvbox Light' : 'Gruvbox Dark';
        }

        initTheme();

        // Initialize Reveal.js
        Reveal.initialize({
            hash: true,
            slideNumber: 'c/t',
            keyboard: true,
            plugins: [ RevealMarkdown, RevealHighlight, RevealNotes ]
        }).then(async () => {
            // Window-level Keyboard shortcuts (Space = Next, Shift+Space = Prev, Arrows, Esc = Exit)
            window.addEventListener('keydown', (e) => {
                if (['INPUT', 'TEXTAREA', 'SELECT'].includes(document.activeElement.tagName) || document.activeElement.isContentEditable) {
                    return;
                }
                if (e.code === 'Escape') {
                    e.preventDefault();
                    window.location.href = '/dashboard';
                } else if (e.code === 'Space' || e.key === ' ' || e.code === 'ArrowRight' || e.code === 'PageDown') {
                    e.preventDefault();
                    if (e.shiftKey) {
                        Reveal.prev();
                    } else {
                        Reveal.next();
                    }
                } else if (e.code === 'ArrowLeft' || e.code === 'PageUp') {
                    e.preventDefault();
                    Reveal.prev();
                }
            });

            // Ensure video controls and pointer events work smoothly inside Reveal slides
            document.querySelectorAll('video').forEach((v) => {
                v.setAttribute('controls', 'true');
                v.setAttribute('playsinline', 'true');
                v.setAttribute('preload', 'auto');
                v.style.pointerEvents = 'auto';
            });

            const currentTheme = document.documentElement.getAttribute('data-theme') === 'gruvbox-light' ? 'default' : 'dark';
            if (window.mermaid) {
                mermaid.initialize({
                    startOnLoad: false,
                    theme: currentTheme,
                    securityLevel: 'loose'
                });
                
                // Convert any pre code tags with class mermaid to mermaid diagrams
                document.querySelectorAll('pre code.language-mermaid').forEach((block) => {
                    const pre = block.parentElement;
                    const div = document.createElement('div');
                    div.className = 'mermaid';
                    let text = block.textContent || block.innerText || '';
                    div.textContent = text.trim();
                    pre.replaceWith(div);
                });
                
                try {
                    await mermaid.run();
                } catch (e) {
                    console.warn("Mermaid render warning:", e);
                }
            }
        });
    </script>
</body>
</html>`,
}
