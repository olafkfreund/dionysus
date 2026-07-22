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
	"sync"
	"time"

	"github.com/cloud-slides/internal/db"
	"github.com/cloud-slides/internal/git"
	"github.com/cloud-slides/internal/importer"
	"github.com/cloud-slides/internal/mcp"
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
	mcpServer   *mcp.Server
	oauthConfig *oauth2.Config
	sessions    map[string]string // token -> userID
	sessionsMu  sync.RWMutex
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
		mcpServer:   mcp.NewServer(client),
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
	mux.HandleFunc("/favicon.ico", s.handleLogo)
	mux.HandleFunc("/login", s.handleLogin)
	mux.HandleFunc("/logout", s.handleLogout)
	mux.HandleFunc("/auth/github", s.handleGitHubLogin)
	mux.HandleFunc("/auth/github/callback", s.handleGitHubCallback)
	mux.HandleFunc("/auth/demo", s.handleDemoLogin)
	mux.HandleFunc("/auth/login-local", s.handleLocalLogin)
	mux.HandleFunc("/auth/register", s.handleRegister)

	// MCP Endpoint
	mux.HandleFunc("/mcp", s.handleMCP)

	// App pages
	mux.HandleFunc("/dashboard", s.requireAuth(s.handleDashboardPage))
	mux.HandleFunc("/settings", s.requireAuth(s.handleSettingsPage))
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
	mux.HandleFunc("/api/settings", s.requireAuthAPI(s.handleAPISettings))
	mux.HandleFunc("/api/mcp/generate-key", s.requireAuthAPI(s.handleAPIGenerateMCPKey))
	mux.HandleFunc("/api/llm/chat", s.requireAuthAPI(s.handleAPILLMChat))

	log.Printf("Starting HTTP Web Server on %s", s.addr)
	return http.ListenAndServe(s.addr, mux)
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	log.Printf("handleMCP request: method=%s, path=%s", r.Method, r.URL.Path)
	// Same-origin portal calls authenticate via the session cookie. If the caller
	// has a valid session and supplied no explicit key, inject the configured MCP
	// key so the downstream auth check passes without exposing it in the browser.
	// External agents still authenticate with their own key as before.
	if r.Header.Get("X-API-Key") == "" && r.URL.Query().Get("api_key") == "" &&
		!strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		if c, err := r.Cookie("session_token"); err == nil {
			s.sessionsMu.RLock()
			_, ok := s.sessions[c.Value]
			s.sessionsMu.RUnlock()
			if ok {
				r.Header.Set("X-API-Key", s.db.GetSetting("mcp_api_key", ""))
			}
		}
	}
	s.mcpServer.HandleHTTP(w, r)
}

func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	settings, err := s.db.GetAllSettings()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	host := r.Host
	if host == "" {
		host = "localhost:8080"
	}
	mcpURL := "http://" + host + "/mcp"

	data := map[string]interface{}{
		"Settings":       settings,
		"MCPEnabled":     settings["mcp_enabled"] == "true",
		"MCPAPIKey":      settings["mcp_api_key"],
		"MCPURL":         mcpURL,
		"OAuthEnabled":   settings["oauth_enabled"] == "true",
		"GitHubClientID": settings["github_client_id"],
		"GitHubSecret":   settings["github_client_secret"],
		"GitHubRedirect": settings["github_redirect_url"],
		"LLMProvider":    firstNonEmpty(settings["llm_provider"], "ollama"),
		"OllamaURL":      firstNonEmpty(settings["llm_ollama_url"], "http://localhost:11434"),
		"OllamaModel":    firstNonEmpty(settings["llm_ollama_model"], "llama3.1"),
		"OpenAIBase":     firstNonEmpty(settings["llm_openai_base"], "https://api.openai.com/v1"),
		"OpenAIKey":      settings["llm_openai_key"],
		"OpenAIModel":    firstNonEmpty(settings["llm_openai_model"], "gpt-4o-mini"),
		"GeminiKey":      settings["llm_gemini_key"],
		"GeminiModel":    firstNonEmpty(settings["llm_gemini_model"], "gemini-2.0-flash"),
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	renderTemplate(w, "settings.html", data)
}

func (s *Server) handleAPISettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method == http.MethodGet {
		settings, err := s.db.GetAllSettings()
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(settings)
		return
	}

	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		var req map[string]string
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "Invalid request body"})
			return
		}

		for k, v := range req {
			_ = s.db.SetSetting(k, v)
		}

		settings, _ := s.db.GetAllSettings()
		_ = json.NewEncoder(w).Encode(settings)
		return
	}

	w.WriteHeader(http.StatusMethodNotAllowed)
}

func (s *Server) handleAPIGenerateMCPKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	newKey := "dionysus-mcp-" + uuid.New().String()
	if err := s.db.SetSetting("mcp_api_key", newKey); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"mcp_api_key": newKey})
}

func (s *Server) getOAuthConfig() *oauth2.Config {
	oauthEnabled := s.db.GetSetting("oauth_enabled", "false") == "true"
	clientID := s.db.GetSetting("github_client_id", "")
	clientSecret := s.db.GetSetting("github_client_secret", "")
	redirectURL := s.db.GetSetting("github_redirect_url", "http://localhost:8080/auth/github/callback")

	if !oauthEnabled || clientID == "" || clientSecret == "" {
		return s.oauthConfig
	}
	return &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURL,
		Scopes:       []string{"user:email", "read:user"},
		Endpoint:     github.Endpoint,
	}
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

		s.sessionsMu.RLock()
		userID, ok := s.sessions[cookie.Value]
		s.sessionsMu.RUnlock()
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

		s.sessionsMu.RLock()
		userID, ok := s.sessions[cookie.Value]
		s.sessionsMu.RUnlock()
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
	s.sessionsMu.Lock()
	s.sessions[sessionToken] = userID
	s.sessionsMu.Unlock()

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

	// Show only this user's own decks. Using GetAllPresentations here leaked every
	// user's decks into the dashboard and made deletes look ineffective.
	presentations, err := s.db.GetUserPresentations(userID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Note: the demo deck is seeded once when a user is created (see the auth
	// handlers). Do NOT re-seed here on an empty list, or deleting your last deck
	// would resurrect it on the next dashboard load.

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
		// Only the user's own decks. No fallback to GetAllPresentations: an empty
		// list must stay empty, otherwise deleting your last deck surfaces every
		// other user's decks and reads as "delete didn't work".
		list, err := s.db.GetUserPresentations(userID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if list == nil {
			list = []db.Presentation{}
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
	id := strings.TrimPrefix(r.URL.Path, "/api/presentations/")

	p, err := s.db.GetPresentation(id)
	if err != nil || p == nil {
		http.NotFound(w, r)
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
    <link rel="icon" type="image/png" href="/logo.png">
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
    <link rel="icon" type="image/png" href="/logo.png">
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

        /* WebMCP Floating Drawer & Button */
        .webmcp-fab {
            position: fixed;
            bottom: 28px;
            right: 28px;
            background: linear-gradient(135deg, var(--accent-orange), var(--accent-yellow));
            color: #282828;
            font-weight: 700;
            padding: 14px 22px;
            border-radius: 30px;
            box-shadow: 0 8px 24px rgba(254, 128, 25, 0.4);
            cursor: pointer;
            border: none;
            display: flex;
            align-items: center;
            gap: 10px;
            z-index: 1000;
            font-size: 0.95rem;
            transition: transform 0.2s, box-shadow 0.2s;
            font-family: inherit;
        }

        .webmcp-fab:hover {
            transform: translateY(-2px);
            box-shadow: 0 12px 30px rgba(254, 128, 25, 0.6);
        }

        .webmcp-drawer {
            position: fixed;
            bottom: 85px;
            right: 28px;
            width: 440px;
            max-width: 90vw;
            height: 520px;
            background: var(--bg-surface);
            border: 1px solid var(--border-color);
            border-radius: 20px;
            box-shadow: 0 16px 40px rgba(0,0,0,0.4);
            display: none;
            flex-direction: column;
            z-index: 999;
            overflow: hidden;
        }

        .webmcp-header {
            padding: 16px 20px;
            background: var(--bg-card);
            border-bottom: 1px solid var(--border-color);
            display: flex;
            justify-content: space-between;
            align-items: center;
        }

        .webmcp-title {
            font-weight: 700;
            color: var(--accent-orange);
            display: flex;
            align-items: center;
            gap: 8px;
            font-size: 1rem;
        }

        .webmcp-body {
            flex: 1;
            padding: 16px;
            overflow-y: auto;
            display: flex;
            flex-direction: column;
            gap: 12px;
            background: var(--bg-base);
        }

        .webmcp-msg {
            padding: 12px 16px;
            border-radius: 14px;
            font-size: 0.88rem;
            line-height: 1.45;
            max-width: 85%;
            word-break: break-word;
        }

        .webmcp-msg-user {
            background: var(--accent-orange);
            color: #282828;
            align-self: flex-end;
            font-weight: 600;
        }

        .webmcp-msg-ai {
            background: var(--bg-card);
            color: var(--text-main);
            align-self: flex-start;
            border: 1px solid var(--border-color);
        }

        .webmcp-footer {
            padding: 12px 16px;
            background: var(--bg-card);
            border-top: 1px solid var(--border-color);
            display: flex;
            gap: 8px;
        }

        .webmcp-input {
            flex: 1;
            padding: 10px 14px;
            border-radius: 10px;
            background: var(--bg-base);
            border: 1px solid var(--border-color);
            color: var(--text-main);
            font-family: inherit;
            font-size: 0.9rem;
        }
    </style>
</head>
<body>
    <div class="navbar">
        <div class="logo">
            <img src="/logo.png" alt="Dionysus Logo" class="logo-img"> Dionysus
        </div>
        <div class="nav-controls">
            <a href="/settings" class="logout-link" style="display: flex; align-items: center; gap: 6px;"><svg class="icon-svg" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1 0 2.83 2 2 0 0 1-2.83 0l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-2 2 2 2 0 0 1-2-2v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83 0 2 2 0 0 1 0-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1-2-2 2 2 0 0 1 2-2h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 0-2.83 2 2 0 0 1 2.83 0l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 2-2 2 2 0 0 1 2 2v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 0 2 2 0 0 1 0 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 2 2 2 2 0 0 1-2 2h-.09a1.65 1.65 0 0 0-1.51 1z"/></svg> Settings</a>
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

    <!-- WEBMCP AGENT TOOL DRAWER -->
    <button class="webmcp-fab" onclick="toggleWebMCPDrawer()">
        <svg class="icon-svg" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/></svg> WebMCP
    </button>

    <div id="webmcp-drawer" class="webmcp-drawer">
        <div class="webmcp-header">
            <div class="webmcp-title">
                <svg class="icon-svg" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2"/></svg>
                WebMCP Agent Tools
            </div>
            <button type="button" id="webmcp-voice-toggle" class="btn-action" onclick="toggleWebMCPVoice()" title="Toggle spoken replies" style="padding: 4px 10px; font-size: 0.8rem;">Voice: On</button>
        </div>
        <div style="padding: 8px 12px; border-bottom: 1px solid var(--border-color, #504945); display: flex; align-items: center; gap: 8px;">
            <label for="webmcp-llm" style="font-size: 0.78rem; color: var(--text-muted, #a89984);">Model</label>
            <select id="webmcp-llm" style="flex: 1; background: var(--bg-base); color: var(--text-main); border: 1px solid var(--border-color, #504945); border-radius: 6px; padding: 4px 8px; font-size: 0.8rem;">
                <option value="command">Command box (no LLM)</option>
                <option value="ollama">Ollama (local)</option>
                <option value="openai">OpenAI-compatible</option>
                <option value="gemini">Gemini</option>
            </select>
        </div>
        <div class="webmcp-body" id="webmcp-chat-log">
            <div class="webmcp-msg webmcp-msg-ai" id="webmcp-status">
                Registering Dionysus tools with your browser AI agent...
            </div>
        </div>
        <form class="webmcp-footer" onsubmit="sendWebMCPPrompt(event)">
            <button type="button" id="webmcp-mic" class="btn-action" onclick="toggleWebMCPMic()" title="Speak a command (voice input)">Mic</button>
            <input type="text" id="webmcp-prompt-input" class="webmcp-input" placeholder="Speak or type: create &lt;title&gt;  /  list decks" required>
            <button type="submit" class="btn-action btn-present">Run</button>
        </form>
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

        // --- WebMCP: expose Dionysus MCP tools to the browser's AI agent ---
        // The portal is same-origin and already authenticated by the session
        // cookie, so /mcp calls carry credentials automatically (no key in the DOM).
        window.WebMCP = {
            tools: [],
            async rpc(method, params) {
                const res = await fetch('/mcp', {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json'},
                    credentials: 'same-origin',
                    body: JSON.stringify({ jsonrpc: '2.0', id: Date.now(), method, params: params || {} })
                });
                const data = await res.json();
                if (data.error) throw new Error(data.error.message);
                return data.result;
            },
            async getTools() {
                const r = await this.rpc('tools/list');
                this.tools = (r && r.tools) || [];
                return this.tools;
            },
            async callTool(name, args) {
                const r = await this.rpc('tools/call', { name, arguments: args || {} });
                return (r && r.content) ? r.content.map(c => c.text).join('\n') : JSON.stringify(r);
            }
        };

        function setWebMCPStatus(msg, isError) {
            const el = document.getElementById('webmcp-status');
            if (el) { el.textContent = msg; el.style.color = isError ? 'var(--accent-red)' : 'var(--text-main)'; }
        }

        // Register the server's tools with the WebMCP agent surface if the browser
        // exposes one (navigator.modelContext), otherwise fall back to the command box.
        async function registerWebMCP() {
            let tools;
            try { tools = await window.WebMCP.getTools(); }
            catch (e) { setWebMCPStatus('WebMCP unavailable: ' + e.message, true); return; }

            // Wrap each server tool as a WebMCP tool descriptor whose execute()
            // bridges back to the /mcp backend over the authenticated session.
            const descriptors = tools.map(t => ({
                name: t.name,
                description: t.description,
                inputSchema: t.inputSchema,
                execute: async (args) => ({ content: [{ type: 'text', text: await window.WebMCP.callTool(t.name, args || {}) }] })
            }));

            const mc = navigator.modelContext;
            if (mc && typeof mc.registerTool === 'function') {
                // Current WebMCP API: one descriptor per registerTool call.
                descriptors.forEach(d => mc.registerTool(d));
                setWebMCPStatus('WebMCP active. Registered ' + descriptors.length + ' Dionysus tools with your browser AI agent: ' + tools.map(t => t.name).join(', '));
            } else if (mc && typeof mc.provideContext === 'function') {
                // Alternate/older WebMCP API: a single batch of tools.
                mc.provideContext({ tools: descriptors });
                setWebMCPStatus('WebMCP active. Exposed ' + descriptors.length + ' Dionysus tools to your browser AI agent: ' + tools.map(t => t.name).join(', '));
            } else {
                setWebMCPStatus('No WebMCP-capable agent detected in this browser. ' + descriptors.length + ' tools are available over the /mcp endpoint; use the command box below, or connect an MCP client.');
            }
        }

        function toggleWebMCPDrawer() {
            const drawer = document.getElementById('webmcp-drawer');
            drawer.style.display = (drawer.style.display === 'flex') ? 'none' : 'flex';
        }

        // Chat handler. With a model selected, talk to the chosen LLM through the
        // server proxy (which runs the MCP tool-calling loop). Otherwise the command
        // box maps a couple of plain commands directly to tool calls.
        let webmcpHistory = [];
        async function sendWebMCPPrompt(e) {
            e.preventDefault();
            const input = document.getElementById('webmcp-prompt-input');
            const cmd = input.value.trim();
            if (!cmd) return;

            const log = document.getElementById('webmcp-chat-log');
            const userMsg = document.createElement('div');
            userMsg.className = 'webmcp-msg webmcp-msg-user';
            userMsg.textContent = cmd;
            log.appendChild(userMsg);
            input.value = '';

            const provider = document.getElementById('webmcp-llm').value;
            const reply = document.createElement('div');
            reply.className = 'webmcp-msg webmcp-msg-ai';
            reply.textContent = provider === 'command' ? 'Running...' : 'Thinking...';
            log.appendChild(reply);
            log.scrollTop = log.scrollHeight;

            try {
                if (provider === 'command') {
                    const lower = cmd.toLowerCase();
                    if (lower.startsWith('create')) {
                        const title = (cmd.replace(/^create( a)?( deck| presentation)?( titled| about| named| called)?/i, '').trim() || 'Untitled Deck').slice(0, 60);
                        reply.textContent = await window.WebMCP.callTool('create_presentation', {
                            title: title,
                            content: '# ' + title + '\n\n---\n\n## Slide 2\n\n- Created via WebMCP'
                        });
                        setTimeout(() => location.reload(), 1200);
                    } else if (lower.includes('list') || lower.includes('show') || lower.includes('decks')) {
                        reply.textContent = await window.WebMCP.callTool('list_presentations', {});
                    } else {
                        reply.textContent = 'Commands: "create <title>" or "list decks". Pick a model above to chat in natural language.';
                    }
                } else {
                    // Talk to the selected LLM; it can call the MCP tools server-side.
                    webmcpHistory.push({ role: 'user', content: cmd });
                    const res = await fetch('/api/llm/chat', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json' },
                        credentials: 'same-origin',
                        body: JSON.stringify({ provider: provider, messages: webmcpHistory })
                    });
                    const data = await res.json();
                    if (!res.ok || data.error) throw new Error(data.error || ('HTTP ' + res.status));
                    reply.textContent = data.reply || '(no reply)';
                    webmcpHistory.push({ role: 'assistant', content: data.reply || '' });
                    // The model may have created/edited decks; refresh the dashboard.
                    if (/creat|updat|delet/i.test(data.reply || '')) setTimeout(() => location.reload(), 1800);
                }
                speakWebMCP(reply.textContent);
            } catch (err) {
                reply.textContent = 'Error: ' + err.message;
                reply.style.color = 'var(--accent-red)';
                speakWebMCP('Sorry, that failed. ' + err.message);
            }
            log.scrollTop = log.scrollHeight;
        }

        // --- Voice: spoken replies (SpeechSynthesis) + dictation (SpeechRecognition) ---
        // Native Web Speech API, no dependencies, no API keys.
        let webmcpVoiceOn = true;
        let webmcpVoice = null;

        function pickVoice() {
            const voices = window.speechSynthesis ? speechSynthesis.getVoices() : [];
            if (!voices.length) return null;
            // Prefer clear, natural-sounding en-US voices.
            const prefer = [/Google US English/i, /Samantha/i, /Microsoft (Aria|Jenny|Guy)/i, /Natural/i, /^en-US/i];
            for (const re of prefer) {
                const v = voices.find(v => re.test(v.name) || re.test(v.voiceURI) || re.test(v.lang));
                if (v) return v;
            }
            return voices.find(v => v.lang && v.lang.startsWith('en')) || voices[0];
        }

        function initWebMCPVoice() {
            if (!window.speechSynthesis) return;
            webmcpVoice = pickVoice();
            speechSynthesis.onvoiceschanged = () => { webmcpVoice = pickVoice(); };
        }

        function speakWebMCP(text) {
            if (!webmcpVoiceOn || !window.speechSynthesis || !text) return;
            // Speak a short human summary, not raw JSON.
            let say = text.trim();
            if (say.startsWith('[') || say.startsWith('{')) {
                try {
                    const data = JSON.parse(say);
                    if (Array.isArray(data)) say = 'Found ' + data.length + ' presentation' + (data.length === 1 ? '' : 's') + '.';
                    else say = data.title || 'Done.';
                } catch (e) { say = 'Done.'; }
            }
            say = say.replace(/\s+/g, ' ').slice(0, 300);
            speechSynthesis.cancel();
            const u = new SpeechSynthesisUtterance(say);
            if (webmcpVoice) { u.voice = webmcpVoice; u.lang = webmcpVoice.lang || 'en-US'; }
            u.rate = 1.0; u.pitch = 1.0;
            speechSynthesis.speak(u);
        }

        function toggleWebMCPVoice() {
            webmcpVoiceOn = !webmcpVoiceOn;
            const b = document.getElementById('webmcp-voice-toggle');
            if (b) b.textContent = 'Voice: ' + (webmcpVoiceOn ? 'On' : 'Off');
            if (!webmcpVoiceOn && window.speechSynthesis) speechSynthesis.cancel();
        }

        let webmcpRecognition = null, webmcpListening = false;
        function toggleWebMCPMic() {
            const SR = window.SpeechRecognition || window.webkitSpeechRecognition;
            const micBtn = document.getElementById('webmcp-mic');
            if (!SR) { setWebMCPStatus('Voice input is not supported in this browser.', true); return; }
            if (webmcpListening) { if (webmcpRecognition) webmcpRecognition.stop(); return; }
            webmcpRecognition = new SR();
            webmcpRecognition.lang = 'en-US';
            webmcpRecognition.interimResults = false;
            webmcpRecognition.maxAlternatives = 1;
            webmcpListening = true;
            if (micBtn) micBtn.textContent = 'Listening';
            webmcpRecognition.onresult = (e) => {
                const transcript = e.results[0][0].transcript;
                document.getElementById('webmcp-prompt-input').value = transcript;
                sendWebMCPPrompt(new Event('submit'));  // run the spoken command
            };
            webmcpRecognition.onerror = () => {};
            webmcpRecognition.onend = () => { webmcpListening = false; if (micBtn) micBtn.textContent = 'Mic'; };
            webmcpRecognition.start();
        }

        initWebMCPVoice();
        registerWebMCP();
        initTheme();
    </script>
</body>
</html>`,

	"presentation.html": `<!DOCTYPE html>
<html data-theme="gruvbox-dark">
<head>
    <title>{{ .Title }}</title>
    <link rel="icon" type="image/png" href="/logo.png">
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
        /* Only slides taller than the viewport get a scrollbar (class toggled in JS). */
        .reveal .slides section.scrollable {
            max-height: 100vh;
            overflow-y: auto;
            overflow-x: hidden;
            scrollbar-width: thin;
            scrollbar-color: rgba(168,153,132,0.45) transparent;
        }
        .reveal .slides section.scrollable::-webkit-scrollbar { width: 6px; }
        .reveal .slides section.scrollable::-webkit-scrollbar-thumb {
            background: rgba(168,153,132,0.4); border-radius: 3px;
        }
        .reveal .slides section.scrollable::-webkit-scrollbar-track { background: transparent; }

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
            align-items: center;
            width: 100%;
            margin: 20px 0;
        }
        /* Scale large diagrams down to the slide width, keep them centered. */
        .mermaid svg {
            max-width: 100%;
            height: auto;
            display: block;
            margin: 0 auto;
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
            // Give a slide a scrollbar only when its content truly exceeds the viewport.
            function updateSlideScroll() {
                const s = Reveal.getCurrentSlide();
                if (!s) return;
                s.classList.remove('scrollable');
                if (s.scrollHeight > window.innerHeight + 8) s.classList.add('scrollable');
            }
            window.updateSlideScroll = updateSlideScroll;
            Reveal.on('slidechanged', updateSlideScroll);
            Reveal.on('resize', updateSlideScroll);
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

                function decodeEntities(html) {
                    const txt = document.createElement('textarea');
                    txt.innerHTML = html;
                    return txt.value;
                }

                async function renderMermaidOnCurrentSlide() {
                    const slide = Reveal.getCurrentSlide();
                    if (!slide) return;

                    const blocks = slide.querySelectorAll('pre code.language-mermaid, pre code.mermaid');
                    for (let i = 0; i < blocks.length; i++) {
                        const block = blocks[i];
                        const pre = block.parentElement;
                        let rawText = block.textContent || block.innerText || '';
                        rawText = decodeEntities(rawText).trim();
                        if (!rawText) continue;

                        const div = document.createElement('div');
                        div.className = 'mermaid';
                        const id = 'mermaid-id-' + Math.random().toString(36).substring(2, 9);
                        try {
                            const { svg } = await mermaid.render(id, rawText);
                            div.innerHTML = svg;
                            pre.replaceWith(div);
                        } catch (e) {
                            console.warn("Mermaid render error:", e);
                            div.textContent = rawText;
                            pre.replaceWith(div);
                        }
                    }
                }

                await renderMermaidOnCurrentSlide();
                updateSlideScroll();
                Reveal.on('slidechanged', async () => { await renderMermaidOnCurrentSlide(); updateSlideScroll(); });
            }
            updateSlideScroll();
        });
    </script>
</body>
</html>`,

	"settings.html": `<!DOCTYPE html>
<html data-theme="gruvbox-dark">
<head>
    <title>Dionysus Settings</title>
    <link rel="icon" type="image/png" href="/logo.png">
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
            --accent-purple: #d3869b;
            --accent-aqua: #8ec07c;
            --accent-red: #fb4934;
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
            --accent-purple: #8f3f71;
            --accent-aqua: #427b58;
            --accent-red: #9d0006;
            --border-color: rgba(60, 56, 54, 0.2);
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

        .nav-link {
            color: var(--text-muted);
            text-decoration: none;
            font-weight: 600;
            transition: color 0.2s;
            display: flex;
            align-items: center;
            gap: 6px;
        }

        .nav-link:hover {
            color: var(--accent-orange);
        }

        .container {
            max-width: 1000px;
            margin: 32px auto;
            padding: 0 20px;
        }

        .page-header {
            margin-bottom: 28px;
        }

        .page-header h1 {
            font-size: 2.2rem;
            color: var(--accent-orange);
            margin: 0 0 6px 0;
            display: flex;
            align-items: center;
            gap: 12px;
        }

        .page-header p {
            color: var(--text-muted);
            margin: 0;
        }

        .card {
            background: var(--bg-surface);
            border: 1px solid var(--border-color);
            border-radius: 20px;
            padding: 28px;
            margin-bottom: 28px;
            box-shadow: 0 10px 30px rgba(0, 0, 0, 0.2);
        }

        .card-title {
            font-size: 1.3rem;
            color: var(--accent-yellow);
            margin: 0 0 16px 0;
            display: flex;
            align-items: center;
            gap: 10px;
        }

        .form-group {
            margin-bottom: 20px;
        }

        .form-group label {
            display: block;
            margin-bottom: 6px;
            font-weight: 600;
            color: var(--text-main);
        }

        .form-group input[type="text"], .form-group input[type="password"] {
            width: 100%;
            padding: 12px 16px;
            border-radius: 10px;
            background: var(--bg-base);
            border: 1px solid var(--border-color);
            color: var(--text-main);
            font-family: inherit;
            box-sizing: border-box;
            font-size: 0.95rem;
        }

        .form-group input:focus {
            border-color: var(--accent-orange);
            outline: none;
        }

        .toggle-row {
            display: flex;
            justify-content: space-between;
            align-items: center;
            padding: 16px;
            background: var(--bg-card);
            border-radius: 12px;
            margin-bottom: 20px;
            border: 1px solid var(--border-color);
        }

        .toggle-info h4 {
            margin: 0 0 4px 0;
            color: var(--text-main);
            font-size: 1.05rem;
        }

        .toggle-info p {
            margin: 0;
            color: var(--text-muted);
            font-size: 0.88rem;
        }

        .switch {
            position: relative;
            display: inline-block;
            width: 52px;
            height: 28px;
        }

        .switch input {
            opacity: 0;
            width: 0;
            height: 0;
        }

        .slider {
            position: absolute;
            cursor: pointer;
            top: 0; left: 0; right: 0; bottom: 0;
            background-color: var(--bg-base);
            border: 1px solid var(--border-color);
            transition: .3s;
            border-radius: 34px;
        }

        .slider:before {
            position: absolute;
            content: "";
            height: 20px;
            width: 20px;
            left: 3px;
            bottom: 3px;
            background-color: var(--text-muted);
            transition: .3s;
            border-radius: 50%;
        }

        input:checked + .slider {
            background-color: var(--accent-green);
        }

        input:checked + .slider:before {
            transform: translateX(24px);
            background-color: #282828;
        }

        .btn {
            padding: 12px 22px;
            border-radius: 10px;
            font-weight: 700;
            font-size: 0.95rem;
            cursor: pointer;
            border: none;
            display: inline-flex;
            align-items: center;
            gap: 8px;
            transition: all 0.2s;
            font-family: inherit;
        }

        .btn-primary {
            background: var(--accent-orange);
            color: #282828;
        }

        .btn-primary:hover {
            background: var(--accent-yellow);
        }

        .btn-secondary {
            background: var(--bg-card);
            color: var(--text-main);
            border: 1px solid var(--border-color);
        }

        .btn-secondary:hover {
            border-color: var(--accent-blue);
        }

        .code-box {
            background: var(--bg-base);
            border: 1px solid var(--border-color);
            border-radius: 12px;
            padding: 16px;
            font-family: monospace;
            font-size: 0.9rem;
            color: var(--accent-green);
            white-space: pre-wrap;
            word-break: break-all;
            overflow-x: auto;
            position: relative;
        }

        .alert-box {
            padding: 12px 18px;
            border-radius: 10px;
            margin-bottom: 20px;
            display: none;
            font-weight: 600;
        }

        .alert-success {
            background: rgba(184, 187, 38, 0.15);
            border: 1px solid var(--accent-green);
            color: var(--accent-green);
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
            <a href="/dashboard" class="nav-link">
                <svg class="icon-svg" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><line x1="19" y1="12" x2="5" y2="12"/><polyline points="12 19 5 12 12 5"/></svg> Dashboard
            </a>
            <button class="theme-toggle-btn" onclick="toggleTheme()">
                <span id="theme-icon-container"></span> <span id="theme-text">Gruvbox Dark</span>
            </button>
            <a href="/logout" class="nav-link">Sign Out</a>
        </div>
    </div>

    <div class="container">
        <div class="page-header">
            <h1><svg class="icon-svg" width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1 0 2.83 2 2 0 0 1-2.83 0l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-2 2 2 2 0 0 1-2-2v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83 0 2 2 0 0 1 0-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1-2-2 2 2 0 0 1 2-2h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 0-2.83 2 2 0 0 1 2.83 0l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 2-2 2 2 0 0 1 2 2v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 0 2 2 0 0 1 0 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 2 2 2 2 0 0 1-2 2h-.09a1.65 1.65 0 0 0-1.51 1z"/></svg> System Settings</h1>
            <p>Configure Model Context Protocol (MCP) AI integrations, API Keys, and SSO/OAuth options</p>
        </div>

        <div id="status-alert" class="alert-box alert-success">Settings saved successfully!</div>

        <!-- MCP AI Server Configuration -->
        <div class="card">
            <div class="card-title">
                <svg class="icon-svg" width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="3" width="20" height="14" rx="2" ry="2"/><line x1="8" y1="21" x2="16" y2="21"/><line x1="12" y1="17" x2="12" y2="21"/></svg>
                Model Context Protocol (MCP) Server
            </div>

            <div class="toggle-row">
                <div class="toggle-info">
                    <h4>Enable Built-in MCP Server</h4>
                    <p>Allows AI agents (Antigravity, Claude, Cursor) to list, create, edit, and manage slide decks via JSON-RPC</p>
                </div>
                <label class="switch">
                    <input type="checkbox" id="mcp_enabled" {{ if .MCPEnabled }}checked{{ end }} onchange="saveMCPSettings()">
                    <span class="slider"></span>
                </label>
            </div>

            <div class="form-group">
                <label>MCP Server Endpoint URL</label>
                <input type="text" id="mcp_url" value="{{ .MCPURL }}" readonly>
            </div>

            <div class="form-group">
                <label>MCP Access API Key</label>
                <div style="display: flex; gap: 10px;">
                    <input type="text" id="mcp_api_key" value="{{ .MCPAPIKey }}" readonly style="flex: 1;">
                    <button type="button" class="btn btn-secondary" onclick="copyAPIKey()">Copy Key</button>
                    <button type="button" class="btn btn-secondary" onclick="regenerateKey()">Regenerate</button>
                </div>
            </div>

            <div class="form-group" style="margin-top: 24px;">
                <label>AI Agent Client Configuration Snippet (Cursor / Antigravity / Claude)</label>
                <div class="code-box" id="mcp_config_json">
{
  "mcpServers": {
    "dionysus": {
      "url": "{{ .MCPURL }}",
      "headers": {
        "Authorization": "Bearer {{ .MCPAPIKey }}"
      }
    }
  }
}</div>
                <button type="button" class="btn btn-secondary" style="margin-top: 10px;" onclick="copyConfigSnippet()">Copy Config JSON</button>
            </div>
        </div>

        <!-- SSO & OAuth Configuration -->
        <div class="card">
            <div class="card-title">
                <svg class="icon-svg" width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M15 7h3a5 5 0 0 1 5 5 5 5 0 0 1-5 5h-3m-6 0H6a5 5 0 0 1-5-5 5 5 0 0 1 5-5h3"/><line x1="8" y1="12" x2="16" y2="12"/></svg>
                SSO & OAuth2 Configuration (GitHub)
            </div>

            <div class="toggle-row">
                <div class="toggle-info">
                    <h4>Enable GitHub OAuth SSO Login</h4>
                    <p>Allows users to sign in using their GitHub developer account</p>
                </div>
                <label class="switch">
                    <input type="checkbox" id="oauth_enabled" {{ if .OAuthEnabled }}checked{{ end }}>
                    <span class="slider"></span>
                </label>
            </div>

            <form onsubmit="saveOAuthSettings(event)">
                <div class="form-group">
                    <label>GitHub OAuth Client ID</label>
                    <input type="text" id="github_client_id" value="{{ .GitHubClientID }}" placeholder="Iv1.1234567890abcdef">
                </div>

                <div class="form-group">
                    <label>GitHub OAuth Client Secret</label>
                    <input type="password" id="github_client_secret" value="{{ .GitHubSecret }}" placeholder="••••••••••••••••••••••••••••••••">
                </div>

                <div class="form-group">
                    <label>OAuth Redirect Callback URL</label>
                    <input type="text" id="github_redirect_url" value="{{ .GitHubRedirect }}" placeholder="http://localhost:8080/auth/github/callback">
                </div>

                <button type="submit" class="btn btn-primary">Save OAuth Configuration</button>
            </form>
        </div>

        <div class="card">
            <div class="card-title">
                <svg class="icon-svg" width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2a2 2 0 0 1 2 2v1a7 7 0 0 1 5 6.7V17a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2v-5.3A7 7 0 0 1 10 5V4a2 2 0 0 1 2-2z"/><line x1="9" y1="22" x2="15" y2="22"/></svg>
                AI Chat (LLM) Providers
            </div>
            <p style="color: var(--text-muted); margin-top: -6px; margin-bottom: 16px;">
                Choose the model the dashboard chat uses. Keys are stored on the server and never sent to the browser.
                The selected model can read, create, edit, and delete decks through the MCP tools.
            </p>

            <form onsubmit="saveLLMSettings(event)">
                <div class="form-group">
                    <label>Active Provider</label>
                    <select id="llm_provider">
                        <option value="ollama" {{ if eq .LLMProvider "ollama" }}selected{{ end }}>Ollama (local)</option>
                        <option value="openai" {{ if eq .LLMProvider "openai" }}selected{{ end }}>OpenAI-compatible</option>
                        <option value="gemini" {{ if eq .LLMProvider "gemini" }}selected{{ end }}>Gemini</option>
                    </select>
                </div>

                <h4 style="color: var(--accent-orange); margin: 18px 0 8px;">Ollama (local, no key)</h4>
                <div class="form-group">
                    <label>Ollama Base URL</label>
                    <input type="text" id="llm_ollama_url" value="{{ .OllamaURL }}" placeholder="http://localhost:11434">
                </div>
                <div class="form-group">
                    <label>Ollama Model</label>
                    <input type="text" id="llm_ollama_model" value="{{ .OllamaModel }}" placeholder="llama3.1">
                </div>

                <h4 style="color: var(--accent-orange); margin: 18px 0 8px;">OpenAI-compatible (OpenAI, LM Studio, vLLM, ...)</h4>
                <div class="form-group">
                    <label>Base URL</label>
                    <input type="text" id="llm_openai_base" value="{{ .OpenAIBase }}" placeholder="https://api.openai.com/v1">
                </div>
                <div class="form-group">
                    <label>API Key</label>
                    <input type="password" id="llm_openai_key" value="{{ .OpenAIKey }}" placeholder="sk-...">
                </div>
                <div class="form-group">
                    <label>Model</label>
                    <input type="text" id="llm_openai_model" value="{{ .OpenAIModel }}" placeholder="gpt-4o-mini">
                </div>

                <h4 style="color: var(--accent-orange); margin: 18px 0 8px;">Gemini (Google)</h4>
                <div class="form-group">
                    <label>Gemini API Key</label>
                    <input type="password" id="llm_gemini_key" value="{{ .GeminiKey }}" placeholder="AIza...">
                </div>
                <div class="form-group">
                    <label>Gemini Model</label>
                    <input type="text" id="llm_gemini_model" value="{{ .GeminiModel }}" placeholder="gemini-2.0-flash">
                </div>

                <button type="submit" class="btn btn-primary">Save AI Provider Settings</button>
            </form>
        </div>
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
        initTheme();

        function showAlert(msg) {
            const alert = document.getElementById('status-alert');
            alert.innerText = msg;
            alert.style.display = 'block';
            setTimeout(() => { alert.style.display = 'none'; }, 3000);
        }

        async function saveMCPSettings() {
            const mcpEnabled = document.getElementById('mcp_enabled').checked ? 'true' : 'false';
            await fetch('/api/settings', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({ mcp_enabled: mcpEnabled })
            });
            showAlert('MCP Server status updated!');
        }

        async function saveOAuthSettings(e) {
            e.preventDefault();
            const payload = {
                oauth_enabled: document.getElementById('oauth_enabled').checked ? 'true' : 'false',
                github_client_id: document.getElementById('github_client_id').value,
                github_client_secret: document.getElementById('github_client_secret').value,
                github_redirect_url: document.getElementById('github_redirect_url').value
            };
            await fetch('/api/settings', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify(payload)
            });
            showAlert('OAuth SSO settings saved!');
        }

        async function saveLLMSettings(e) {
            e.preventDefault();
            const payload = {
                llm_provider: document.getElementById('llm_provider').value,
                llm_ollama_url: document.getElementById('llm_ollama_url').value,
                llm_ollama_model: document.getElementById('llm_ollama_model').value,
                llm_openai_base: document.getElementById('llm_openai_base').value,
                llm_openai_key: document.getElementById('llm_openai_key').value,
                llm_openai_model: document.getElementById('llm_openai_model').value,
                llm_gemini_key: document.getElementById('llm_gemini_key').value,
                llm_gemini_model: document.getElementById('llm_gemini_model').value
            };
            await fetch('/api/settings', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify(payload)
            });
            showAlert('AI provider settings saved!');
        }

        async function regenerateKey() {
            if (!confirm('Are you sure you want to regenerate the MCP API Key?')) return;
            const res = await fetch('/api/mcp/generate-key', { method: 'POST' });
            if (res.ok) {
                const data = await res.json();
                document.getElementById('mcp_api_key').value = data.mcp_api_key;
                updateConfigSnippet(data.mcp_api_key);
                showAlert('New MCP API Key generated!');
            }
        }

        function updateConfigSnippet(key) {
            const mcpURL = document.getElementById('mcp_url').value;
            const configObj = {
                mcpServers: {
                    dionysus: {
                        url: mcpURL,
                        headers: { Authorization: "Bearer " + key }
                    }
                }
            };
            document.getElementById('mcp_config_json').innerText = JSON.stringify(configObj, null, 2);
        }

        function copyAPIKey() {
            const key = document.getElementById('mcp_api_key').value;
            navigator.clipboard.writeText(key);
            showAlert('MCP API Key copied to clipboard!');
        }

        function copyConfigSnippet() {
            const txt = document.getElementById('mcp_config_json').innerText;
            navigator.clipboard.writeText(txt);
            showAlert('MCP Configuration JSON copied to clipboard!');
        }
    </script>
</body>
</html>`,
}
