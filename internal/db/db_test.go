package db

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDBOperations(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "cloud-slides-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	dbPath := filepath.Join(tmpDir, "test.db")
	client, err := NewClient(dbPath)
	if err != nil {
		t.Fatalf("failed to create db client: %v", err)
	}
	defer client.Close()

	// 1. Test User Creation
	user, err := client.CreateUser("test@example.com", "Test User", "github", "12345")
	if err != nil {
		t.Fatalf("failed to create user: %v", err)
	}
	if user.Email != "test@example.com" {
		t.Errorf("expected email test@example.com, got %s", user.Email)
	}

	// 2. Test Get User
	foundUser, err := client.GetUserByEmail("test@example.com")
	if err != nil {
		t.Fatalf("failed to get user: %v", err)
	}
	if foundUser == nil || foundUser.ID != user.ID {
		t.Errorf("failed to retrieve correct user")
	}

	// 3. Test Presentation Creation
	content := "# Slide 1\n---\n## Slide 2"
	pres, err := client.CreatePresentation(user.ID, "My Slide Deck", content, "local", nil, "")
	if err != nil {
		t.Fatalf("failed to create presentation: %v", err)
	}
	if pres.Title != "My Slide Deck" {
		t.Errorf("expected title 'My Slide Deck', got '%s'", pres.Title)
	}

	// 4. Test Get Presentation
	foundPres, err := client.GetPresentation(pres.ID)
	if err != nil {
		t.Fatalf("failed to get presentation: %v", err)
	}
	if foundPres == nil || foundPres.Content != content {
		t.Errorf("failed to retrieve correct presentation content")
	}

	// 5. Test Update Presentation
	newContent := "# Updated Slide 1\n---\n## Slide 2"
	err = client.UpdatePresentation(pres.ID, "Updated Slide Deck", newContent)
	if err != nil {
		t.Fatalf("failed to update presentation: %v", err)
	}

	updatedPres, err := client.GetPresentation(pres.ID)
	if err != nil {
		t.Fatalf("failed to get updated presentation: %v", err)
	}
	if updatedPres.Title != "Updated Slide Deck" || updatedPres.Content != newContent {
		t.Errorf("presentation update not applied correctly")
	}

	// 6. Test User Presentations list
	list, err := client.GetUserPresentations(user.ID)
	if err != nil {
		t.Fatalf("failed to get user presentations: %v", err)
	}
	if len(list) != 1 {
		t.Errorf("expected list length 1, got %d", len(list))
	}

	// 7. Test Delete
	err = client.DeletePresentation(pres.ID)
	if err != nil {
		t.Fatalf("failed to delete presentation: %v", err)
	}

	deletedPres, err := client.GetPresentation(pres.ID)
	if err != nil {
		t.Fatalf("failed checking deleted presentation: %v", err)
	}
	if deletedPres != nil {
		t.Errorf("presentation was not deleted")
	}

	// 8. Test Password Auth & User Creation
	pwdUser, err := client.CreateUserWithPassword("alice@example.com", "Alice Smith", "secret123", "local", "")
	if err != nil {
		t.Fatalf("failed creating user with password: %v", err)
	}
	authUser, err := client.AuthenticateUser("alice@example.com", "secret123")
	if err != nil || authUser.ID != pwdUser.ID {
		t.Fatalf("failed authenticating user with valid password: %v", err)
	}
	_, err = client.AuthenticateUser("alice@example.com", "wrongpass")
	if err == nil {
		t.Fatalf("expected authentication error with wrong password, got nil")
	}

	// 9. Test GetAllUsers
	allUsers, err := client.GetAllUsers()
	if err != nil || len(allUsers) < 2 {
		t.Fatalf("expected at least 2 users from GetAllUsers, got %d", len(allUsers))
	}

	// 10. Test SeedMultimediaDemo
	demoPres, err := client.SeedMultimediaDemo(pwdUser.ID)
	if err != nil || demoPres == nil {
		t.Fatalf("failed seeding multimedia demo: %v", err)
	}
}
