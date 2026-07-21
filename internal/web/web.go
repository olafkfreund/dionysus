package web

import (
	"context"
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
	mux.HandleFunc("/login", s.handleLogin)
	mux.HandleFunc("/logout", s.handleLogout)
	mux.HandleFunc("/auth/github", s.handleGitHubLogin)
	mux.HandleFunc("/auth/github/callback", s.handleGitHubCallback)
	mux.HandleFunc("/auth/demo", s.handleDemoLogin)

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

	log.Printf("Starting HTTP Web Server on %s", s.addr)
	return http.ListenAndServe(s.addr, mux)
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
	}

	s.createSession(w, user.ID)
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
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

	gitSources, err := s.db.GetGitSources(userID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	hostName := r.Host
	if strings.Contains(hostName, ":") {
		parts := strings.Split(hostName, ":")
		hostName = parts[0]
	}

	renderTemplate(w, "dashboard.html", map[string]interface{}{
		"Presentations": presentations,
		"GitSources":    gitSources,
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
<html>
<head>
    <title>Cloud-Slides Login</title>
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <link href="https://fonts.googleapis.com/css2?family=Outfit:wght@300;400;600;700&display=swap" rel="stylesheet">
    <style>
        body {
            margin: 0;
            padding: 0;
            background: linear-gradient(135deg, #120e2e, #1a1645, #0a0720);
            color: #ffffff;
            font-family: 'Outfit', sans-serif;
            display: flex;
            justify-content: center;
            align-items: center;
            height: 100vh;
            overflow: hidden;
        }

        .login-card {
            background: rgba(255, 255, 255, 0.05);
            backdrop-filter: blur(16px);
            border: 1px solid rgba(255, 255, 255, 0.1);
            border-radius: 24px;
            padding: 48px;
            width: 100%;
            max-width: 400px;
            box-shadow: 0 20px 40px rgba(0, 0, 0, 0.4);
            text-align: center;
        }

        h1 {
            font-size: 2.5rem;
            margin-bottom: 8px;
            background: linear-gradient(90deg, #7D56F4, #00ffd2);
            -webkit-background-clip: text;
            -webkit-text-fill-color: transparent;
            font-weight: 700;
        }

        .subtitle {
            font-weight: 300;
            color: #b0aebf;
            margin-bottom: 40px;
            font-size: 1.1rem;
        }

        .btn {
            display: flex;
            align-items: center;
            justify-content: center;
            width: 100%;
            padding: 16px;
            margin-bottom: 16px;
            border-radius: 12px;
            font-size: 1.1rem;
            font-weight: 600;
            cursor: pointer;
            transition: all 0.3s ease;
            box-sizing: border-box;
            text-decoration: none;
        }

        .btn-github {
            background: #ffffff;
            color: #120e2e;
            border: none;
        }

        .btn-github:hover {
            transform: translateY(-2px);
            box-shadow: 0 10px 20px rgba(255, 255, 255, 0.1);
        }

        .btn-demo {
            background: rgba(255, 255, 255, 0.05);
            color: #ffffff;
            border: 1px solid rgba(255, 255, 255, 0.15);
        }

        .btn-demo:hover {
            background: rgba(255, 255, 255, 0.1);
            transform: translateY(-2px);
        }
    </style>
</head>
<body>
    <div class="login-card">
        <h1>Cloud-Slides</h1>
        <div class="subtitle">Markdown presentation engine</div>
        {{ if .OAuthEnabled }}
        <a href="/auth/github" class="btn btn-github">
            Sign in with GitHub
        </a>
        {{ end }}
        <a href="/auth/demo" class="btn btn-demo">
            Staff Demo Sign-in
        </a>
    </div>
</body>
</html>`,

	"dashboard.html": `<!DOCTYPE html>
<html>
<head>
    <title>Cloud-Slides Dashboard</title>
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <link href="https://fonts.googleapis.com/css2?family=Outfit:wght@300;400;600;700&display=swap" rel="stylesheet">
    <style>
        body {
            margin: 0;
            padding: 0;
            background: #0d0b21;
            color: #e0e0ea;
            font-family: 'Outfit', sans-serif;
        }

        .navbar {
            background: rgba(13, 11, 33, 0.7);
            backdrop-filter: blur(12px);
            border-bottom: 1px solid rgba(255, 255, 255, 0.05);
            padding: 20px 40px;
            display: flex;
            justify-content: space-between;
            align-items: center;
            position: sticky;
            top: 0;
            z-index: 100;
        }

        .logo {
            font-size: 1.8rem;
            font-weight: 700;
            background: linear-gradient(90deg, #7D56F4, #00ffd2);
            -webkit-background-clip: text;
            -webkit-text-fill-color: transparent;
        }

        .logout-link {
            color: #b0aebf;
            text-decoration: none;
            font-weight: 600;
            transition: color 0.2s;
        }

        .logout-link:hover {
            color: #00ffd2;
        }

        .container {
            max-width: 1200px;
            margin: 40px auto;
            padding: 0 20px;
        }

        .terminal-banner {
            background: rgba(255, 255, 255, 0.03);
            border: 1px solid rgba(255, 255, 255, 0.08);
            border-radius: 16px;
            padding: 24px;
            margin-bottom: 40px;
            display: flex;
            align-items: center;
            justify-content: space-between;
            flex-wrap: wrap;
            gap: 16px;
        }

        .terminal-banner-info h3 {
            margin: 0 0 8px 0;
            color: #ffffff;
        }

        .terminal-banner-info p {
            margin: 0;
            color: #b0aebf;
        }

        code.terminal-cmd {
            background: #1a1645;
            border: 1px solid #7D56F4;
            color: #00ffd2;
            padding: 12px 18px;
            border-radius: 8px;
            font-size: 1.1rem;
            font-family: monospace;
            cursor: pointer;
        }

        .grid {
            display: grid;
            grid-template-columns: 2fr 1fr;
            gap: 40px;
        }

        @media (max-width: 900px) {
            .grid {
                grid-template-columns: 1fr;
            }
        }

        .panel {
            background: rgba(255, 255, 255, 0.02);
            border: 1px solid rgba(255, 255, 255, 0.05);
            border-radius: 20px;
            padding: 32px;
            margin-bottom: 30px;
        }

        h2 {
            font-size: 1.6rem;
            margin-top: 0;
            margin-bottom: 24px;
            color: #ffffff;
            display: flex;
            justify-content: space-between;
            align-items: center;
        }

        .btn-small {
            background: #7D56F4;
            color: #ffffff;
            border: none;
            padding: 8px 16px;
            border-radius: 8px;
            font-size: 0.9rem;
            font-weight: 600;
            cursor: pointer;
            transition: opacity 0.2s;
        }

        .btn-small:hover {
            opacity: 0.9;
        }

        .presentation-list {
            display: flex;
            flex-direction: column;
            gap: 16px;
        }

        .pres-card {
            background: rgba(255, 255, 255, 0.03);
            border: 1px solid rgba(255, 255, 255, 0.05);
            border-radius: 12px;
            padding: 20px;
            display: flex;
            justify-content: space-between;
            align-items: center;
            transition: border-color 0.2s;
        }

        .pres-card:hover {
            border-color: rgba(255, 255, 255, 0.15);
        }

        .pres-info h4 {
            margin: 0 0 6px 0;
            font-size: 1.2rem;
            color: #ffffff;
        }

        .pres-info p {
            margin: 0;
            font-size: 0.9rem;
            color: #b0aebf;
        }

        .pres-actions {
            display: flex;
            gap: 12px;
        }

        .link-present {
            background: #00ffd2;
            color: #0d0b21;
            padding: 10px 20px;
            border-radius: 8px;
            text-decoration: none;
            font-weight: 600;
            transition: transform 0.2s;
        }

        .link-present:hover {
            transform: scale(1.05);
        }

        .link-delete {
            background: transparent;
            color: #ff5e7e;
            border: 1px solid #ff5e7e;
            padding: 10px 14px;
            border-radius: 8px;
            cursor: pointer;
            font-weight: 600;
        }

        .link-delete:hover {
            background: rgba(255, 94, 126, 0.1);
        }

        .form-group {
            margin-bottom: 20px;
        }

        .form-group label {
            display: block;
            margin-bottom: 8px;
            font-weight: 600;
            color: #ffffff;
        }

        .form-group input, .form-group textarea {
            width: 100%;
            padding: 12px;
            border-radius: 8px;
            background: rgba(0, 0, 0, 0.2);
            border: 1px solid rgba(255, 255, 255, 0.1);
            color: #ffffff;
            box-sizing: border-box;
            font-family: inherit;
        }

        .form-group input:focus, .form-group textarea:focus {
            border-color: #00ffd2;
            outline: none;
        }

        .btn-full {
            width: 100%;
            padding: 14px;
            background: #7D56F4;
            color: #ffffff;
            border: none;
            border-radius: 8px;
            font-size: 1rem;
            font-weight: 600;
            cursor: pointer;
            transition: background 0.2s;
        }

        .btn-full:hover {
            background: #623fd8;
        }

        .tab-buttons {
            display: flex;
            gap: 12px;
            margin-bottom: 24px;
        }

        .tab-btn {
            background: transparent;
            color: #b0aebf;
            border: 1px solid rgba(255, 255, 255, 0.1);
            padding: 10px 20px;
            border-radius: 8px;
            cursor: pointer;
            font-weight: 600;
        }

        .tab-btn.active {
            background: rgba(0, 255, 210, 0.1);
            color: #00ffd2;
            border-color: #00ffd2;
        }
    </style>
</head>
<body>
    <div class="navbar">
        <div class="logo">Cloud-Slides</div>
        <a href="/logout" class="logout-link">Sign Out</a>
    </div>

    <div class="container">
        <div class="terminal-banner">
            <div class="terminal-banner-info">
                <h3>💻 Present from your Terminal</h3>
                <p>Launch the interactive terminal-based slide navigator with SSH</p>
            </div>
            <code class="terminal-cmd" onclick="navigator.clipboard.writeText(this.innerText); alert('Copied to clipboard!')">{{ .SSHCommand }}</code>
        </div>

        <div class="grid">
            <div class="panel">
                <h2>Presentations</h2>
                <div class="presentation-list">
                    {{ range .Presentations }}
                    <div class="pres-card" id="pres-{{.ID}}">
                        <div class="pres-info">
                            <h4>{{ .Title }}</h4>
                            <p>Source: <span style="text-transform: capitalize; color: #00ffd2;">{{ .SourceType }}</span> | Updated: {{ .UpdatedAt.Format "2006-01-02 15:04" }}</p>
                        </div>
                        <div class="pres-actions">
                            <a href="/p/{{ .ID }}" target="_blank" class="link-present">Present (Web)</a>
                            <button onclick="deletePresentation('{{.ID}}')" class="link-delete">Delete</button>
                        </div>
                    </div>
                    {{ else }}
                    <p style="color: #b0aebf;">No presentations created yet. Configure a Git source or create a presentation below.</p>
                    {{ end }}
                </div>
            </div>

            <div class="panel">
                <h2>Add Presentation</h2>
                <div class="tab-buttons">
                    <button class="tab-btn active" onclick="switchTab('local')">Local Markdown</button>
                    <button class="tab-btn" onclick="switchTab('git')">Git Sync</button>
                    <button class="tab-btn" onclick="switchTab('import')">Import Deck</button>
                </div>

                <!-- Create Local -->
                <form id="form-local" onsubmit="createLocalPresentation(event)">
                    <div class="form-group">
                        <label>Presentation Title</label>
                        <input type="text" id="local-title" required placeholder="e.g. System Architecture Design">
                    </div>
                    <div class="form-group">
                        <label>Markdown Content (use --- for slides)</label>
                        <textarea id="local-content" rows="10" required placeholder="# Title Slide&#10;---&#10;## Slide 2&#10;- Point 1&#10;- Point 2"></textarea>
                    </div>
                    <button type="submit" class="btn-full">Create Presentation</button>
                </form>

                <!-- Git Sync -->
                <form id="form-git" style="display: none;" onsubmit="addGitSync(event)">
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

                <!-- Import PPTX/Google -->
                <div id="form-import" style="display: none;">
                    <form onsubmit="importGoogleSlides(event)" style="margin-bottom: 24px;">
                        <div class="form-group">
                            <label>Google Slides URL (must be public/published)</label>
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
        </div>
    </div>

    <script>
        function switchTab(tab) {
            document.querySelectorAll('.tab-btn').forEach(btn => btn.classList.remove('active'));
            event.target.classList.add('active');

            document.getElementById('form-local').style.display = 'none';
            document.getElementById('form-git').style.display = 'none';
            document.getElementById('form-import').style.display = 'none';

            document.getElementById('form-' + tab).style.display = 'block';
        }

        async function createLocalPresentation(e) {
            e.preventDefault();
            const title = document.getElementById('local-title').value;
            const content = document.getElementById('local-content').value;

            const res = await fetch('/api/presentations', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({title, content})
            });

            if (res.ok) {
                location.reload();
            } else {
                alert('Failed to create presentation');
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
    </script>
</body>
</html>`,

	"presentation.html": `<!DOCTYPE html>
<html>
<head>
    <title>{{ .Title }}</title>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0, maximum-scale=1.0, user-scalable=no">
    <!-- Reveal.js styles from CDN -->
    <link rel="stylesheet" href="https://cdnjs.cloudflare.com/ajax/libs/reveal.js/4.5.0/reset.min.css">
    <link rel="stylesheet" href="https://cdnjs.cloudflare.com/ajax/libs/reveal.js/4.5.0/reveal.min.css">
    <!-- Theme -->
    <link rel="stylesheet" href="https://cdnjs.cloudflare.com/ajax/libs/reveal.js/4.5.0/theme/dracula.min.css">
    <!-- Code Highlight theme -->
    <link rel="stylesheet" href="https://cdnjs.cloudflare.com/ajax/libs/reveal.js/4.5.0/plugin/highlight/monokai.min.css">
    <style>
        .reveal .slides section {
            font-family: 'Outfit', sans-serif;
            text-align: left;
        }
        .reveal h1, .reveal h2, .reveal h3 {
            color: #00ffd2;
            font-weight: 700;
        }
        .reveal blockquote {
            background: rgba(255, 255, 255, 0.05);
            border-left: 4px solid #7D56F4;
            padding: 10px 20px;
        }
    </style>
</head>
<body>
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
        // Initialize Reveal.js
        Reveal.initialize({
            hash: true,
            slideNumber: 'c/t',
            plugins: [ RevealMarkdown, RevealHighlight, RevealNotes ]
        }).then(() => {
            // Initialize Mermaid diagrams after slides are loaded
            mermaid.initialize({ startOnLoad: false, theme: 'dark' });
            
            // Convert any pre code tags with class mermaid to mermaid diagrams
            document.querySelectorAll('pre code.language-mermaid').forEach((block) => {
                const pre = block.parentElement;
                const div = document.createElement('div');
                div.className = 'mermaid';
                div.textContent = block.textContent;
                pre.replaceWith(div);
            });
            
            mermaid.run();
        });
    </script>
</body>
</html>`,
}
