package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloud-slides/internal/db"
	"github.com/cloud-slides/internal/git"
)

func setupTestServer(t *testing.T) (*Server, *db.Client, string) {
	tmpDir, err := os.MkdirTemp("", "cloud-slides-web-test-*")
	if err != nil {
		t.Fatalf("failed creating temp dir: %v", err)
	}

	dbPath := filepath.Join(tmpDir, "test.db")
	client, err := db.NewClient(dbPath)
	if err != nil {
		t.Fatalf("failed initializing db: %v", err)
	}

	syncMgr := git.NewSyncManager(client, tmpDir)
	server := NewServer(":0", client, syncMgr, "", "", "")
	return server, client, tmpDir
}

func TestWebAuthAndUserAPIs(t *testing.T) {
	server, client, tmpDir := setupTestServer(t)
	defer os.RemoveAll(tmpDir)
	defer client.Close()

	// 1. Test Register User via Form/JSON
	regPayload := `{"name":"Bob Builder","email":"bob@example.com","password":"secretpassword"}`
	req := httptest.NewRequest(http.MethodPost, "/auth/register", strings.NewReader(regPayload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()

	server.handleRegister(w, req)
	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected register status 200, got %d", resp.StatusCode)
	}

	cookies := resp.Cookies()
	var sessionCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == "session_token" {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatalf("expected session_token cookie after registration")
	}

	// 2. Test Login via Form Values
	form := url.Values{}
	form.Set("email", "bob@example.com")
	form.Set("password", "secretpassword")
	reqLogin := httptest.NewRequest(http.MethodPost, "/auth/login-local", strings.NewReader(form.Encode()))
	reqLogin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	wLogin := httptest.NewRecorder()

	server.handleLocalLogin(wLogin, reqLogin)
	respLogin := wLogin.Result()
	if respLogin.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected login redirect 303, got %d", respLogin.StatusCode)
	}

	// 3. Test API Get Users
	reqUsers := httptest.NewRequest(http.MethodGet, "/api/users", nil)
	reqUsers.AddCookie(sessionCookie)
	wUsers := httptest.NewRecorder()

	userID := server.sessions[sessionCookie.Value]
	reqUsers = reqUsers.WithContext(context.WithValue(reqUsers.Context(), "userID", userID))

	server.handleAPIUsers(wUsers, reqUsers)
	if wUsers.Code != http.StatusOK {
		t.Fatalf("expected status 200 from GET /api/users, got %d", wUsers.Code)
	}

	var usersList []db.User
	if err := json.Unmarshal(wUsers.Body.Bytes(), &usersList); err != nil {
		t.Fatalf("failed decoding users json: %v", err)
	}
	if len(usersList) == 0 {
		t.Fatalf("expected at least 1 user in users list")
	}

	// 4. Test API Create User
	newUserPayload := `{"name":"Alice User","email":"alice@example.com","password":"alicepassword"}`
	reqCreateUser := httptest.NewRequest(http.MethodPost, "/api/users", strings.NewReader(newUserPayload))
	reqCreateUser.Header.Set("Content-Type", "application/json")
	wCreateUser := httptest.NewRecorder()

	server.handleAPIUsers(wCreateUser, reqCreateUser)
	if wCreateUser.Code != http.StatusCreated {
		t.Fatalf("expected status 201 from POST /api/users, got %d", wCreateUser.Code)
	}

	// 5. Test Seed Multimedia Demo API
	reqSeed := httptest.NewRequest(http.MethodPost, "/api/seed-multimedia-demo", nil)
	reqSeed = reqSeed.WithContext(context.WithValue(reqSeed.Context(), "userID", userID))
	wSeed := httptest.NewRecorder()

	server.handleAPISeedMultimediaDemo(wSeed, reqSeed)
	if wSeed.Code != http.StatusCreated {
		t.Fatalf("expected status 201 from POST /api/seed-multimedia-demo, got %d", wSeed.Code)
	}

	var seededPres db.Presentation
	if err := json.Unmarshal(wSeed.Body.Bytes(), &seededPres); err != nil {
		t.Fatalf("failed decoding seeded presentation: %v", err)
	}
	if !strings.Contains(seededPres.Content, "Mermaid") || !strings.Contains(seededPres.Content, "video") {
		t.Fatalf("expected seeded presentation to contain Mermaid and video content")
	}
}

func TestAPIPresentationCRUD(t *testing.T) {
	server, client, tmpDir := setupTestServer(t)
	defer os.RemoveAll(tmpDir)
	defer client.Close()

	user, err := client.CreateUser("creator@example.com", "Creator", "local", "")
	if err != nil {
		t.Fatalf("failed creating user: %v", err)
	}

	// 1. Create Presentation
	createBody := `{"title":"Monaco Created Deck","content":"# Monaco Slide 1\n---\n## Slide 2"}`
	reqPost := httptest.NewRequest(http.MethodPost, "/api/presentations", bytes.NewBufferString(createBody))
	reqPost.Header.Set("Content-Type", "application/json")
	reqPost = reqPost.WithContext(context.WithValue(reqPost.Context(), "userID", user.ID))
	wPost := httptest.NewRecorder()

	server.handleAPIPresentations(wPost, reqPost)
	if wPost.Code != http.StatusCreated {
		t.Fatalf("expected 201 created from POST /api/presentations, got %d", wPost.Code)
	}

	var createdPres db.Presentation
	_ = json.Unmarshal(wPost.Body.Bytes(), &createdPres)

	// 2. Get Presentation by ID
	reqGet := httptest.NewRequest(http.MethodGet, "/api/presentations/"+createdPres.ID, nil)
	reqGet = reqGet.WithContext(context.WithValue(reqGet.Context(), "userID", user.ID))
	wGet := httptest.NewRecorder()

	server.handleAPIPresentationByID(wGet, reqGet)
	if wGet.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from GET /api/presentations/:id, got %d", wGet.Code)
	}

	// 3. Update Presentation (Monaco Save)
	updateBody := `{"title":"Updated Monaco Deck","content":"# Updated Slide 1\n---\n## Updated Slide 2"}`
	reqPut := httptest.NewRequest(http.MethodPut, "/api/presentations/"+createdPres.ID, bytes.NewBufferString(updateBody))
	reqPut.Header.Set("Content-Type", "application/json")
	reqPut = reqPut.WithContext(context.WithValue(reqPut.Context(), "userID", user.ID))
	wPut := httptest.NewRecorder()

	server.handleAPIPresentationByID(wPut, reqPut)
	if wPut.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from PUT /api/presentations/:id, got %d", wPut.Code)
	}

	// Verify update
	updated, _ := client.GetPresentation(createdPres.ID)
	if updated.Title != "Updated Monaco Deck" || !strings.Contains(updated.Content, "Updated Slide 1") {
		t.Fatalf("presentation was not updated correctly by Monaco save")
	}

	// 4. Delete Presentation
	reqDelete := httptest.NewRequest(http.MethodDelete, "/api/presentations/"+createdPres.ID, nil)
	reqDelete = reqDelete.WithContext(context.WithValue(reqDelete.Context(), "userID", user.ID))
	wDelete := httptest.NewRecorder()

	server.handleAPIPresentationByID(wDelete, reqDelete)
	if wDelete.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from DELETE /api/presentations/:id, got %d", wDelete.Code)
	}
}

func TestSettingsPageAndAPI(t *testing.T) {
	server, client, tmpDir := setupTestServer(t)
	defer os.RemoveAll(tmpDir)
	defer client.Close()

	// 1. Test GET /settings page
	reqSettings := httptest.NewRequest(http.MethodGet, "/settings", nil)
	wSettings := httptest.NewRecorder()
	server.handleSettingsPage(wSettings, reqSettings)

	if wSettings.Code != http.StatusOK {
		t.Fatalf("expected status 200 from GET /settings, got %d", wSettings.Code)
	}
	body := wSettings.Body.String()
	if !strings.Contains(body, "Model Context Protocol (MCP) Server") || !strings.Contains(body, "OAuth2 Configuration") {
		t.Fatalf("settings page missing required title sections")
	}

	// 2. Test GET /api/settings
	reqAPIGet := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	wAPIGet := httptest.NewRecorder()
	server.handleAPISettings(wAPIGet, reqAPIGet)

	if wAPIGet.Code != http.StatusOK {
		t.Fatalf("expected status 200 from GET /api/settings, got %d", wAPIGet.Code)
	}

	var settings map[string]string
	if err := json.Unmarshal(wAPIGet.Body.Bytes(), &settings); err != nil {
		t.Fatalf("failed decoding settings json: %v", err)
	}
	if settings["mcp_enabled"] != "true" {
		t.Fatalf("expected mcp_enabled default to be true")
	}

	// 3. Test POST /api/settings (Update OAuth and MCP settings)
	updatePayload := `{"oauth_enabled":"true","github_client_id":"test-client-id","github_client_secret":"test-secret","github_redirect_url":"http://localhost:8080/auth/github/callback"}`
	reqAPIPost := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(updatePayload))
	wAPIPost := httptest.NewRecorder()
	server.handleAPISettings(wAPIPost, reqAPIPost)

	if wAPIPost.Code != http.StatusOK {
		t.Fatalf("expected status 200 from POST /api/settings, got %d", wAPIPost.Code)
	}

	if client.GetSetting("github_client_id", "") != "test-client-id" || client.GetSetting("oauth_enabled", "") != "true" {
		t.Fatalf("settings were not updated in database")
	}

	// 4. Test POST /api/mcp/generate-key
	reqGenKey := httptest.NewRequest(http.MethodPost, "/api/mcp/generate-key", nil)
	wGenKey := httptest.NewRecorder()
	server.handleAPIGenerateMCPKey(wGenKey, reqGenKey)

	if wGenKey.Code != http.StatusOK {
		t.Fatalf("expected status 200 from POST /api/mcp/generate-key, got %d", wGenKey.Code)
	}

	var genResp map[string]string
	_ = json.Unmarshal(wGenKey.Body.Bytes(), &genResp)
	if !strings.HasPrefix(genResp["mcp_api_key"], "dionysus-mcp-") {
		t.Fatalf("generated mcp api key has invalid prefix: %s", genResp["mcp_api_key"])
	}
}

