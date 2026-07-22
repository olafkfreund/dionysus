package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

// User represents a user in the system
type User struct {
	ID           string    `json:"id"`
	Email        string    `json:"email"`
	Name         string    `json:"name"`
	Provider     string    `json:"provider"`
	ProviderID   string    `json:"provider_id"`
	PasswordHash string    `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
}

// GitSource represents a git repository source for slides
type GitSource struct {
	ID         string    `json:"id"`
	UserID     string    `json:"user_id"`
	RepoURL    string    `json:"repo_url"`
	Branch     string    `json:"branch"`
	FilePath   string    `json:"file_path"` // relative path inside repo to the md file
	AutoSync   bool      `json:"auto_sync"`
	LastSynced time.Time `json:"last_synced"`
	CreatedAt  time.Time `json:"created_at"`
}

// Presentation represents a slide deck
type Presentation struct {
	ID           string    `json:"id"`
	UserID       string    `json:"user_id"`
	Title        string    `json:"title"`
	Content      string    `json:"content"` // Markdown content
	SourceType   string    `json:"source_type"` // "local", "git", "upload"
	GitSourceID  *string   `json:"git_source_id"`
	LocalPath    string    `json:"local_path"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type Client struct {
	db *sql.DB
}

// NewClient initializes the database connection and creates tables if they don't exist
func NewClient(dbPath string) (*Client, error) {
	// Create directory if it doesn't exist
	dir := filepath.Dir(dbPath)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, fmt.Errorf("failed to create db directory: %w", err)
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	// Create tables
	queries := []string{
		`CREATE TABLE IF NOT EXISTS users (
			id TEXT PRIMARY KEY,
			email TEXT UNIQUE NOT NULL,
			name TEXT,
			provider TEXT NOT NULL,
			provider_id TEXT NOT NULL,
			password_hash TEXT DEFAULT '',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);`,
		`CREATE TABLE IF NOT EXISTS git_sources (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			repo_url TEXT NOT NULL,
			branch TEXT NOT NULL,
			file_path TEXT NOT NULL,
			auto_sync INTEGER DEFAULT 1,
			last_synced DATETIME,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS presentations (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			title TEXT NOT NULL,
			content TEXT NOT NULL,
			source_type TEXT NOT NULL,
			git_source_id TEXT,
			local_path TEXT,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE,
			FOREIGN KEY(git_source_id) REFERENCES git_sources(id) ON DELETE SET NULL
		);`,
		`CREATE TABLE IF NOT EXISTS settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);`,
	}

	for _, q := range queries {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			return nil, fmt.Errorf("failed to execute migration query: %w", err)
		}
	}

	// Add password_hash column if missing in legacy database
	_, _ = db.Exec("ALTER TABLE users ADD COLUMN password_hash TEXT DEFAULT ''")

	client := &Client{db: db}

	// Pre-seed default admin user if missing
	adminEmail := "admin@dionysus.local"
	existingAdmin, _ := client.GetUserByEmail(adminEmail)
	if existingAdmin == nil {
		adminUser, err := client.CreateUserWithPassword(adminEmail, "Administrator", "admin123", "local", "admin-local-id")
		if err == nil && adminUser != nil {
			_, _ = client.SeedMultimediaDemo(adminUser.ID)
		}
	} else if existingAdmin.PasswordHash == "" {
		_, _ = db.Exec("UPDATE users SET password_hash = ? WHERE email = ?", HashPassword("admin123"), adminEmail)
	}

	// Update legacy admin@cloud-slides.local user password if present
	_, _ = db.Exec("UPDATE users SET password_hash = ? WHERE email = 'admin@cloud-slides.local'", HashPassword("admin123"))

	// Pre-seed default configuration settings
	if client.GetSetting("mcp_enabled", "") == "" {
		_ = client.SetSetting("mcp_enabled", "true")
	}
	if client.GetSetting("mcp_api_key", "") == "" {
		_ = client.SetSetting("mcp_api_key", "dionysus-mcp-"+uuid.New().String())
	}
	if client.GetSetting("oauth_enabled", "") == "" {
		_ = client.SetSetting("oauth_enabled", "false")
	}
	if client.GetSetting("github_client_id", "") == "" {
		_ = client.SetSetting("github_client_id", "")
	}
	if client.GetSetting("github_client_secret", "") == "" {
		_ = client.SetSetting("github_client_secret", "")
	}
	if client.GetSetting("github_redirect_url", "") == "" {
		_ = client.SetSetting("github_redirect_url", "http://localhost:8080/auth/github/callback")
	}

	return client, nil
}

// Close closes the database connection
func (c *Client) Close() error {
	return c.db.Close()
}

// HashPassword produces a SHA256 hashed password string
func HashPassword(password string) string {
	h := sha256.New()
	h.Write([]byte("cloud-slides-salt:" + password))
	return hex.EncodeToString(h.Sum(nil))
}

// GetUserByEmail finds a user by email
func (c *Client) GetUserByEmail(email string) (*User, error) {
	row := c.db.QueryRow("SELECT id, email, name, provider, provider_id, COALESCE(password_hash, ''), created_at FROM users WHERE email = ?", email)
	var u User
	var createdAt string
	err := row.Scan(&u.ID, &u.Email, &u.Name, &u.Provider, &u.ProviderID, &u.PasswordHash, &createdAt)
	if err == sql.ErrNoRows {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	u.CreatedAt, _ = time.Parse(time.RFC3339, createdAt)
	if u.CreatedAt.IsZero() {
		// Try parsing sqlite datetime format
		u.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", createdAt)
	}
	return &u, nil
}

// CreateUser creates a new user
func (c *Client) CreateUser(email, name, provider, providerID string) (*User, error) {
	return c.CreateUserWithPassword(email, name, "", provider, providerID)
}

// CreateUserWithPassword creates a new user with password hash
func (c *Client) CreateUserWithPassword(email, name, password, provider, providerID string) (*User, error) {
	id := uuid.New().String()
	hash := ""
	if password != "" {
		hash = HashPassword(password)
	}
	if provider == "" {
		provider = "local"
	}
	if providerID == "" {
		providerID = id
	}
	_, err := c.db.Exec("INSERT INTO users (id, email, name, provider, provider_id, password_hash) VALUES (?, ?, ?, ?, ?, ?)",
		id, email, name, provider, providerID, hash)
	if err != nil {
		return nil, err
	}
	return &User{
		ID:           id,
		Email:        email,
		Name:         name,
		Provider:     provider,
		ProviderID:   providerID,
		PasswordHash: hash,
		CreatedAt:    time.Now(),
	}, nil
}

// AuthenticateUser verifies email & password
func (c *Client) AuthenticateUser(email, password string) (*User, error) {
	user, err := c.GetUserByEmail(email)
	if err != nil || user == nil {
		return nil, fmt.Errorf("user not found")
	}
	if user.PasswordHash == "" || user.PasswordHash != HashPassword(password) {
		return nil, fmt.Errorf("invalid password")
	}
	return user, nil
}

// GetAllUsers returns all registered users
func (c *Client) GetAllUsers() ([]User, error) {
	rows, err := c.db.Query("SELECT id, email, name, provider, provider_id, created_at FROM users ORDER BY created_at DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []User
	for rows.Next() {
		var u User
		var createdAt string
		err := rows.Scan(&u.ID, &u.Email, &u.Name, &u.Provider, &u.ProviderID, &createdAt)
		if err != nil {
			return nil, err
		}
		u.CreatedAt, _ = time.Parse(time.RFC3339, createdAt)
		if u.CreatedAt.IsZero() {
			u.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", createdAt)
		}
		users = append(users, u)
	}
	return users, nil
}

// SeedMultimediaDemo creates a rich multimedia presentation with Mermaid, images, video and code
func (c *Client) SeedMultimediaDemo(userID string) (*Presentation, error) {
	title := "Multimedia & Diagram Demo"
	content := `# Dionysus Multimedia Demo
### Dynamic Markdown Presentation Platform

---

## Gruvbox Theme & Features
- **Gruvbox Dark & Light Themes**: Dynamic palette switching.
- **Monaco Code Editor**: Live Markdown editing directly in browser.
- **Terminal Presenter**: Seamless SSH TUI presentation support.
- **Full Multimedia Support**: Diagrams, high-res images, and video embedding.

---

## Interactive Mermaid Diagrams

### Architecture Flowchart
` + "```mermaid" + `
graph TD
    A["Markdown Source"] --> B["Dionysus Engine"]
    B --> C{"Output Channel"}
    C -->|Web Browser| D["Reveal.js + Monaco Editor"]
    C -->|SSH Terminal| E["Charm CLI Wish + Bubble Tea"]
` + "```" + `

---

## Sequence Diagram

` + "```mermaid" + `
sequenceDiagram
    autonumber
    actor Presenter
    participant WebPortal as "Web Portal (Monaco)"
    participant Database as "SQLite Database"
    participant SSH as "Terminal SSH Server"

    Presenter->>WebPortal: Edit & Save Presentation
    WebPortal->>Database: Store Markdown & Media Links
    Presenter->>SSH: Connect via SSH (ssh -p 2222 host)
    SSH->>Database: Fetch Presentation
    SSH->>Presenter: Display Interactive TUI Presentation
` + "```" + `

---

## High-Resolution Multimedia Images

![Cloud Infrastructure & Network](https://images.unsplash.com/photo-1451187580459-43490279c0fa?auto=format&fit=crop&w=1200&q=80)

*Responsive rendering with custom borders & rounded glassmorphism styles.*

---

## Embedded HTML5 Video

<video controls playsinline preload="auto" style="width: 100%; max-height: 440px; border-radius: 16px; box-shadow: 0 10px 30px rgba(0,0,0,0.5); pointer-events: auto;">
    <source src="https://commondatastorage.googleapis.com/gtv-videos-bucket/sample/ForBiggerBlazes.mp4" type="video/mp4">
    <source src="https://www.w3schools.com/html/mov_bbb.mp4" type="video/mp4">
    Your browser does not support HTML5 video tags.
</video>

---

## Live Code Block Demonstration

` + "```go" + `
package main

import (
	"fmt"
	"github.com/cloud-slides/internal/web"
)

func main() {
	fmt.Println("Cloud-Slides Multimedia & Monaco Demo Ready!")
}
` + "```" + `

---

## Summary & Next Steps
1. Switch between **Gruvbox Dark** and **Gruvbox Light** using the navbar toggle.
2. Edit this presentation using the **Monaco Editor** in your dashboard.
3. Present directly via **Web** or in your **Terminal** via SSH!
`
	return c.CreatePresentation(userID, title, content, "local", nil, "")
}

// CreateGitSource creates a new Git repo source configuration
func (c *Client) CreateGitSource(userID, repoURL, branch, filePath string, autoSync bool) (*GitSource, error) {
	id := uuid.New().String()
	syncVal := 0
	if autoSync {
		syncVal = 1
	}
	_, err := c.db.Exec("INSERT INTO git_sources (id, user_id, repo_url, branch, file_path, auto_sync) VALUES (?, ?, ?, ?, ?, ?)",
		id, userID, repoURL, branch, filePath, syncVal)
	if err != nil {
		return nil, err
	}
	return &GitSource{
		ID:        id,
		UserID:    userID,
		RepoURL:   repoURL,
		Branch:    branch,
		FilePath:  filePath,
		AutoSync:  autoSync,
		CreatedAt: time.Now(),
	}, nil
}

// GetGitSources returns all Git sources for a user
func (c *Client) GetGitSources(userID string) ([]GitSource, error) {
	rows, err := c.db.Query("SELECT id, user_id, repo_url, branch, file_path, auto_sync, last_synced, created_at FROM git_sources WHERE user_id = ?", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sources []GitSource
	for rows.Next() {
		var s GitSource
		var lastSynced sql.NullString
		var createdAt string
		err := rows.Scan(&s.ID, &s.UserID, &s.RepoURL, &s.Branch, &s.FilePath, &s.AutoSync, &lastSynced, &createdAt)
		if err != nil {
			return nil, err
		}
		if lastSynced.Valid {
			s.LastSynced, _ = time.Parse(time.RFC3339, lastSynced.String)
			if s.LastSynced.IsZero() {
				s.LastSynced, _ = time.Parse("2006-01-02 15:04:05", lastSynced.String)
			}
		}
		s.CreatedAt, _ = time.Parse(time.RFC3339, createdAt)
		if s.CreatedAt.IsZero() {
			s.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", createdAt)
		}
		sources = append(sources, s)
	}
	return sources, nil
}

// GetAllGitSources returns all Git sources across all users (for background sync)
func (c *Client) GetAllGitSources() ([]GitSource, error) {
	rows, err := c.db.Query("SELECT id, user_id, repo_url, branch, file_path, auto_sync, last_synced, created_at FROM git_sources")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sources []GitSource
	for rows.Next() {
		var s GitSource
		var lastSynced sql.NullString
		var createdAt string
		err := rows.Scan(&s.ID, &s.UserID, &s.RepoURL, &s.Branch, &s.FilePath, &s.AutoSync, &lastSynced, &createdAt)
		if err != nil {
			return nil, err
		}
		if lastSynced.Valid {
			s.LastSynced, _ = time.Parse(time.RFC3339, lastSynced.String)
			if s.LastSynced.IsZero() {
				s.LastSynced, _ = time.Parse("2006-01-02 15:04:05", lastSynced.String)
			}
		}
		s.CreatedAt, _ = time.Parse(time.RFC3339, createdAt)
		if s.CreatedAt.IsZero() {
			s.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", createdAt)
		}
		sources = append(sources, s)
	}
	return sources, nil
}

// UpdateGitSourceLastSynced updates the last synced timestamp for a git source
func (c *Client) UpdateGitSourceLastSynced(id string) error {
	_, err := c.db.Exec("UPDATE git_sources SET last_synced = ? WHERE id = ?", time.Now().Format(time.RFC3339), id)
	return err
}

// DeleteGitSource removes a git source and deletes associated git presentations
func (c *Client) DeleteGitSource(id string) error {
	_, err := c.db.Exec("DELETE FROM git_sources WHERE id = ?", id)
	return err
}

// CreatePresentation inserts a new presentation
func (c *Client) CreatePresentation(userID, title, content, sourceType string, gitSourceID *string, localPath string) (*Presentation, error) {
	id := uuid.New().String()
	_, err := c.db.Exec("INSERT INTO presentations (id, user_id, title, content, source_type, git_source_id, local_path) VALUES (?, ?, ?, ?, ?, ?, ?)",
		id, userID, title, content, sourceType, gitSourceID, localPath)
	if err != nil {
		return nil, err
	}
	return &Presentation{
		ID:          id,
		UserID:      userID,
		Title:       title,
		Content:     content,
		SourceType:  sourceType,
		GitSourceID: gitSourceID,
		LocalPath:   localPath,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}, nil
}

// GetPresentation finds a presentation by ID
func (c *Client) GetPresentation(id string) (*Presentation, error) {
	row := c.db.QueryRow("SELECT id, user_id, title, content, source_type, git_source_id, local_path, created_at, updated_at FROM presentations WHERE id = ?", id)
	var p Presentation
	var gitSourceID sql.NullString
	var localPath sql.NullString
	var createdAt, updatedAt string
	err := row.Scan(&p.ID, &p.UserID, &p.Title, &p.Content, &p.SourceType, &gitSourceID, &localPath, &createdAt, &updatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if gitSourceID.Valid {
		val := gitSourceID.String
		p.GitSourceID = &val
	}
	if localPath.Valid {
		p.LocalPath = localPath.String
	}
	p.CreatedAt, _ = time.Parse(time.RFC3339, createdAt)
	if p.CreatedAt.IsZero() {
		p.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", createdAt)
	}
	p.UpdatedAt, _ = time.Parse(time.RFC3339, updatedAt)
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt, _ = time.Parse("2006-01-02 15:04:05", updatedAt)
	}
	return &p, nil
}

// UpdatePresentation updates the content/title of an existing presentation
func (c *Client) UpdatePresentation(id, title, content string) error {
	_, err := c.db.Exec("UPDATE presentations SET title = ?, content = ?, updated_at = ? WHERE id = ?",
		title, content, time.Now().Format(time.RFC3339), id)
	return err
}

// UpdatePresentationFromGit updates or creates a presentation pulled from git
func (c *Client) UpdatePresentationFromGit(userID, title, content string, gitSourceID string) error {
	var id string
	row := c.db.QueryRow("SELECT id FROM presentations WHERE git_source_id = ?", gitSourceID)
	err := row.Scan(&id)
	if err == sql.ErrNoRows {
		_, err = c.CreatePresentation(userID, title, content, "git", &gitSourceID, "")
		return err
	} else if err != nil {
		return err
	}
	_, err = c.db.Exec("UPDATE presentations SET title = ?, content = ?, updated_at = ? WHERE id = ?",
		title, content, time.Now().Format(time.RFC3339), id)
	return err
}

// GetUserPresentations gets all presentations for a user
func (c *Client) GetUserPresentations(userID string) ([]Presentation, error) {
	rows, err := c.db.Query("SELECT id, user_id, title, content, source_type, git_source_id, local_path, created_at, updated_at FROM presentations WHERE user_id = ? ORDER BY updated_at DESC", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var presentations []Presentation
	for rows.Next() {
		var p Presentation
		var gitSourceID sql.NullString
		var localPath sql.NullString
		var createdAt, updatedAt string
		err := rows.Scan(&p.ID, &p.UserID, &p.Title, &p.Content, &p.SourceType, &gitSourceID, &localPath, &createdAt, &updatedAt)
		if err != nil {
			return nil, err
		}
		if gitSourceID.Valid {
			val := gitSourceID.String
			p.GitSourceID = &val
		}
		if localPath.Valid {
			p.LocalPath = localPath.String
		}
		p.CreatedAt, _ = time.Parse(time.RFC3339, createdAt)
		if p.CreatedAt.IsZero() {
			p.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", createdAt)
		}
		p.UpdatedAt, _ = time.Parse(time.RFC3339, updatedAt)
		if p.UpdatedAt.IsZero() {
			p.UpdatedAt, _ = time.Parse("2006-01-02 15:04:05", updatedAt)
		}
		presentations = append(presentations, p)
	}
	return presentations, nil
}

// GetAllPresentations gets all presentations (for public view listing or similar)
func (c *Client) GetAllPresentations() ([]Presentation, error) {
	rows, err := c.db.Query("SELECT id, user_id, title, content, source_type, git_source_id, local_path, created_at, updated_at FROM presentations ORDER BY updated_at DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var presentations []Presentation
	for rows.Next() {
		var p Presentation
		var gitSourceID sql.NullString
		var localPath sql.NullString
		var createdAt, updatedAt string
		err := rows.Scan(&p.ID, &p.UserID, &p.Title, &p.Content, &p.SourceType, &gitSourceID, &localPath, &createdAt, &updatedAt)
		if err != nil {
			return nil, err
		}
		if gitSourceID.Valid {
			val := gitSourceID.String
			p.GitSourceID = &val
		}
		if localPath.Valid {
			p.LocalPath = localPath.String
		}
		p.CreatedAt, _ = time.Parse(time.RFC3339, createdAt)
		if p.CreatedAt.IsZero() {
			p.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", createdAt)
		}
		p.UpdatedAt, _ = time.Parse(time.RFC3339, updatedAt)
		if p.UpdatedAt.IsZero() {
			p.UpdatedAt, _ = time.Parse("2006-01-02 15:04:05", updatedAt)
		}
		presentations = append(presentations, p)
	}
	return presentations, nil
}

// DeletePresentation deletes a presentation
func (c *Client) DeletePresentation(id string) error {
	_, err := c.db.Exec("DELETE FROM presentations WHERE id = ?", id)
	return err
}

// GetSetting returns a setting value by key or defaultValue
func (c *Client) GetSetting(key, defaultValue string) string {
	var val string
	err := c.db.QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&val)
	if err != nil || val == "" {
		return defaultValue
	}
	return val
}

// SetSetting sets a setting key-value pair
func (c *Client) SetSetting(key, value string) error {
	_, err := c.db.Exec("INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, value)
	return err
}

// GetAllSettings returns all settings as a map
func (c *Client) GetAllSettings() (map[string]string, error) {
	rows, err := c.db.Query("SELECT key, value FROM settings")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err == nil {
			res[k] = v
		}
	}
	return res, nil
}
